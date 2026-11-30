// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: testpackage
package e2e

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/certificate"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
	authorizationv1 "k8s.io/api/authorization/v1"
	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// hostRBACOperator is an email-like user that the ByoHost webhook lets create and delete ByoHosts.
	// It only sets up objects. Every request that a spec judges is sent with a host certificate.
	hostRBACOperator = "host-rbac-e2e@example.com"
	// hostRBACManager is the user the ByoHost webhook trusts as the manager.
	hostRBACManager = "system:serviceaccount:byoh-system:byoh-controller-manager"
	// byoHostWebhookName is the validating webhook that checks the requests of hosts.
	byoHostWebhookName = "vbyohost.kb.io"
)

// secretReference names one of the three Secret references of a ByoHost and reaches it in a spec.
type secretReference struct {
	path  string
	field func(spec *infrastructurev1beta1.ByoHostSpec) **corev1.ObjectReference
}

var secretReferences = []secretReference{
	{
		path:  "spec.bootstrapSecret",
		field: func(spec *infrastructurev1beta1.ByoHostSpec) **corev1.ObjectReference { return &spec.BootstrapSecret },
	},
	{
		path:  "spec.installationSecret",
		field: func(spec *infrastructurev1beta1.ByoHostSpec) **corev1.ObjectReference { return &spec.InstallationSecret },
	},
	{
		path:  "spec.uninstallationSecret",
		field: func(spec *infrastructurev1beta1.ByoHostSpec) **corev1.ObjectReference { return &spec.UninstallationSecret },
	},
}

// hostDenyRowsBlockedReason says why a check that a host is denied access outside its own objects
// cannot pass yet.
const hostDenyRowsBlockedReason = "blocked until the cluster-wide byoh:hosts bindings are removed: follow-up Remove cluster-wide host access"

// hostDenyRowsBlocked is true while the cluster-wide byoh:hosts bindings give every host access outside
// its own objects. A spec that also has allow rows skips only its deny checks.
const hostDenyRowsBlocked = true

// skipUntilHostBindingsRemoved skips a spec that cannot pass while the cluster-wide byoh:hosts bindings
// give every host access outside its own objects.
func skipUntilHostBindingsRemoved() {
	if hostDenyRowsBlocked {
		Skip(hostDenyRowsBlockedReason)
	}
}

// rbacDenials sends each request and returns a description of every request that the API server did not
// refuse with an RBAC denial. A denial by the ByoHost webhook is not an RBAC denial, so a host that only
// the webhook stops is reported.
func rbacDenials(requests map[string]func() error) []string {
	var notDenied []string
	for what, request := range requests {
		err := request()
		switch {
		case err == nil:
			notDenied = append(notDenied, what+": allowed")
		case !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), "is forbidden"):
			notDenied = append(notDenied, fmt.Sprintf("%s: %v", what, err))
		}
	}
	sort.Strings(notDenied)

	return notDenied
}

// onboardedHost is a host whose request the approver approved.
type onboardedHost struct {
	identity identity.HostIdentity
	issued   *infrastructurev1beta1.BootstrapKubeconfig
	// csrName is the request the approver approved. The signer issues the host certificate on it.
	csrName string
	// keyPEM is the private key of the host certificate.
	keyPEM []byte
}

var _ = Describe("When the approver creates the RBAC of a host [HostRBAC]", func() {
	var (
		ctx           context.Context
		specName      = "host-rbac"
		namespace     *corev1.Namespace
		cancelWatches context.CancelFunc
		adminClient   client.Client
		kube          kubernetes.Interface
		operator      client.Client
		onboarded     []*onboardedHost
		csrNames      []string
		byoHosts      []*infrastructurev1beta1.ByoHost
		intervals     []interface{}

		// otherNamespace is a second tenant, created by the specs that need one.
		otherNamespace     *corev1.Namespace
		otherCancelWatches context.CancelFunc
	)

	// onboardHostIn issues a token for a new host of the tenant and approves one request of that token.
	// The request holds a key that the spec keeps, so actAs can build clients from the issued certificate.
	onboardHostIn := func(tenant string) *onboardedHost {
		hostName := fmt.Sprintf("rbac-host-%s", util.RandomString(6))
		issued, kubeconfig := createBootstrapKubeconfig(ctx, bootstrapClusterProxy, clusterConName, tenant, hostName)

		restConfig, err := clientcmd.RESTConfigFromKubeConfig([]byte(kubeconfig))
		Expect(err).NotTo(HaveOccurred())
		credentialClient, err := kubernetes.NewForConfig(restConfig)
		Expect(err).NotTo(HaveOccurred())

		host := &onboardedHost{
			identity: identity.HostIdentity{
				TenantNamespace:    tenant,
				NormalizedHostName: issued.Spec.HostName,
				Suffix:             util.RandomString(identity.SuffixLength),
			},
			issued: issued,
		}
		onboarded = append(onboarded, host)

		host.csrName = fmt.Sprintf("byoh-csr-%s-%s", tenant, util.RandomString(8))
		csr, keyPEM, err := newHostCSR(host.csrName, host.identity.String(), identity.Organization(tenant), certificate.DefaultLifetimeSeconds)
		Expect(err).NotTo(HaveOccurred())
		host.keyPEM = keyPEM
		_, err = credentialClient.CertificatesV1().CertificateSigningRequests().Create(ctx, csr, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
		csrNames = append(csrNames, host.csrName)

		Eventually(func() []certv1.RequestConditionType {
			got := &certv1.CertificateSigningRequest{}
			if getErr := adminClient.Get(ctx, client.ObjectKey{Name: host.csrName}, got); getErr != nil {
				return nil
			}
			var types []certv1.RequestConditionType
			for _, condition := range got.Status.Conditions {
				types = append(types, condition.Type)
			}
			return types
		}, intervals...).Should(ContainElement(certv1.CertificateApproved))

		return host
	}

	onboardHost := func() *onboardedHost {
		return onboardHostIn(namespace.Name)
	}

	// actAs returns the clients of host. They authenticate with the certificate the signer issued, so
	// the API server sees the user and groups of a real host.
	actAs := func(host *onboardedHost) *hostClients {
		var certPEM []byte
		Eventually(func() (err error) {
			certPEM, err = signedCertificate(ctx, adminClient, host.csrName)
			return err
		}, intervals...).Should(Succeed())

		clients, err := newHostClients(bootstrapClusterProxy.GetRESTConfig(), certPEM, host.keyPEM, client.Options{Scheme: bootstrapClusterProxy.GetScheme()})
		Expect(err).NotTo(HaveOccurred())

		return clients
	}

	// createByoHost registers the ByoHost of host as the operator. The ByoHost holds no identity, because
	// only a host certificate gets stamped, so specs that act as the host use createByoHostAs.
	createByoHost := func(host *onboardedHost) *infrastructurev1beta1.ByoHost {
		byoHost := &infrastructurev1beta1.ByoHost{
			ObjectMeta: metav1.ObjectMeta{Namespace: host.identity.TenantNamespace, Name: host.identity.ByoHostName()},
		}
		err := operator.Create(ctx, byoHost)
		Expect(err).NotTo(HaveOccurred())
		byoHosts = append(byoHosts, byoHost)

		return byoHost
	}

	// createByoHostAs registers the ByoHost of host with the certificate of host, the way the agent does.
	createByoHostAs := func(host *onboardedHost, clients *hostClients) *infrastructurev1beta1.ByoHost {
		byoHost := &infrastructurev1beta1.ByoHost{
			ObjectMeta: metav1.ObjectMeta{Namespace: host.identity.TenantNamespace, Name: host.identity.ByoHostName()},
		}
		err := clients.Client.Create(ctx, byoHost)
		Expect(err).NotTo(HaveOccurred())
		byoHosts = append(byoHosts, byoHost)

		return byoHost
	}

	secondTenant := func() *corev1.Namespace {
		otherNamespace, otherCancelWatches = setupSpecNamespace(ctx, specName+"-other", bootstrapClusterProxy, artifactFolder)

		return otherNamespace
	}

	rbacOwners := func(byoHostName string) func() ([]metav1.OwnerReference, error) {
		return func() ([]metav1.OwnerReference, error) {
			role, err := kube.RbacV1().Roles(namespace.Name).Get(ctx, "byoh-host-"+byoHostName, metav1.GetOptions{})
			if err != nil {
				return nil, err
			}
			binding, err := kube.RbacV1().RoleBindings(namespace.Name).Get(ctx, "byoh-host-"+byoHostName, metav1.GetOptions{})
			if err != nil {
				return nil, err
			}

			return append(role.OwnerReferences, binding.OwnerReferences...), nil
		}
	}

	rbacExists := func(byoHostName string) error {
		_, err := kube.RbacV1().Roles(namespace.Name).Get(ctx, "byoh-host-"+byoHostName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		_, err = kube.RbacV1().RoleBindings(namespace.Name).Get(ctx, "byoh-host-"+byoHostName, metav1.GetOptions{})

		return err
	}

	rbacGone := func(byoHostName string) bool {
		_, roleErr := kube.RbacV1().Roles(namespace.Name).Get(ctx, "byoh-host-"+byoHostName, metav1.GetOptions{})
		_, bindingErr := kube.RbacV1().RoleBindings(namespace.Name).Get(ctx, "byoh-host-"+byoHostName, metav1.GetOptions{})

		return apierrors.IsNotFound(roleErr) && apierrors.IsNotFound(bindingErr)
	}

	BeforeEach(func() {
		ctx = suiteCtx

		Expect(bootstrapClusterProxy).NotTo(BeNil(), "Invalid argument. bootstrapClusterProxy can't be nil when calling %s spec", specName)
		Expect(os.MkdirAll(artifactFolder, 0755)).To(Succeed())

		namespace, cancelWatches = setupSpecNamespace(ctx, specName, bootstrapClusterProxy, artifactFolder)
		adminClient = bootstrapClusterProxy.GetClient()
		kube = bootstrapClusterProxy.GetClientSet()
		intervals = e2eConfig.GetIntervals("", "wait-controllers")
		onboarded, csrNames, byoHosts = nil, nil, nil
		otherNamespace, otherCancelWatches = nil, nil

		operatorConfig := rest.CopyConfig(bootstrapClusterProxy.GetRESTConfig())
		operatorConfig.Impersonate = rest.ImpersonationConfig{UserName: hostRBACOperator, Groups: []string{"system:masters"}}
		var err error
		operator, err = client.New(operatorConfig, client.Options{Scheme: bootstrapClusterProxy.GetScheme()})
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		for _, byoHost := range byoHosts {
			err := adminClient.Delete(ctx, &infrastructurev1beta1.ByoHost{ObjectMeta: metav1.ObjectMeta{Namespace: byoHost.Namespace, Name: byoHost.Name}})
			if err != nil && !apierrors.IsNotFound(err) {
				Showf("error deleting ByoHost %s/%s: %v", byoHost.Namespace, byoHost.Name, err)
			}
		}

		for _, csrName := range csrNames {
			err := adminClient.Delete(ctx, &certv1.CertificateSigningRequest{ObjectMeta: metav1.ObjectMeta{Name: csrName}})
			if err != nil && !apierrors.IsNotFound(err) {
				Showf("error deleting CSR %s: %v", csrName, err)
			}
		}

		for _, host := range onboarded {
			tokenSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Namespace: metav1.NamespaceSystem,
				Name:      "bootstrap-token-" + host.issued.Status.TokenID,
			}}
			err := adminClient.Delete(ctx, tokenSecret)
			if err != nil && !apierrors.IsNotFound(err) {
				Showf("error deleting token Secret %s: %v", tokenSecret.Name, err)
			}
		}

		if otherNamespace != nil {
			dumpSpecResourcesAndCleanup(ctx, specName+"-other", bootstrapClusterProxy, artifactFolder, otherNamespace, otherCancelWatches, nil, e2eConfig.GetIntervals, skipCleanup)
		}
		dumpSpecResourcesAndCleanup(ctx, specName, bootstrapClusterProxy, artifactFolder, namespace, cancelWatches, nil, e2eConfig.GetIntervals, skipCleanup)
	})

	It("Should create the host Role and RoleBinding at approval, owned by the ByoHost after it registers", func() {
		host := onboardHost()
		byoHostName := host.identity.ByoHostName()

		for _, labeled := range []metav1.Object{
			func() metav1.Object {
				role, err := kube.RbacV1().Roles(namespace.Name).Get(ctx, "byoh-host-"+byoHostName, metav1.GetOptions{})
				Expect(err).NotTo(HaveOccurred())
				return role
			}(),
			func() metav1.Object {
				binding, err := kube.RbacV1().RoleBindings(namespace.Name).Get(ctx, "byoh-host-"+byoHostName, metav1.GetOptions{})
				Expect(err).NotTo(HaveOccurred())
				return binding
			}(),
		} {
			Expect(labeled.GetLabels()).To(HaveKeyWithValue("byoh.platform9.io/tenant", namespace.Name))
		}

		byoHost := createByoHost(host)

		Eventually(rbacOwners(byoHostName), intervals...).Should(SatisfyAll(
			HaveLen(2),
			HaveEach(SatisfyAll(
				HaveField("Kind", "ByoHost"),
				HaveField("UID", byoHost.UID),
			)),
		))
	})

	It("Should keep the host Role when the BootstrapKubeconfig is deleted while the host is registered", func() {
		host := onboardHost()
		byoHostName := host.identity.ByoHostName()
		byoHost := createByoHost(host)
		Eventually(rbacOwners(byoHostName), intervals...).Should(HaveEach(HaveField("UID", byoHost.UID)))

		err := adminClient.Delete(ctx, host.issued)
		Expect(err).NotTo(HaveOccurred())
		Eventually(func() bool {
			getErr := adminClient.Get(ctx, client.ObjectKeyFromObject(host.issued), &infrastructurev1beta1.BootstrapKubeconfig{})
			return apierrors.IsNotFound(getErr)
		}, intervals...).Should(BeTrue())

		Consistently(func() error { return rbacExists(byoHostName) }, "15s", "1s").Should(Succeed())
	})

	It("Should remove the host Role and RoleBinding with the ByoHost and leave other hosts alone", func() {
		first := onboardHost()
		second := onboardHost()
		firstByoHost := createByoHost(first)
		secondByoHost := createByoHost(second)
		for _, byoHost := range []*infrastructurev1beta1.ByoHost{firstByoHost, secondByoHost} {
			Eventually(rbacOwners(byoHost.Name), intervals...).Should(HaveEach(HaveField("UID", byoHost.UID)))
		}

		err := operator.Delete(ctx, firstByoHost)
		Expect(err).NotTo(HaveOccurred())

		Eventually(func() bool { return rbacGone(firstByoHost.Name) }, intervals...).Should(BeTrue())
		Consistently(func() error { return rbacExists(secondByoHost.Name) }, "15s", "1s").Should(Succeed())
	})

	// heartbeatPatch patches the status of target with the clients of a host, whichever host owns target.
	heartbeatPatch := func(clients *hostClients, target *infrastructurev1beta1.ByoHost) error {
		stale := &infrastructurev1beta1.ByoHost{ObjectMeta: metav1.ObjectMeta{Namespace: target.Namespace, Name: target.Name}}
		patch := client.MergeFrom(stale.DeepCopy())
		now := metav1.Now()
		stale.Status.LastHeartbeatTime = &now

		return clients.Client.Status().Patch(ctx, stale, patch)
	}

	// managerClient writes as the manager service account, which the ByoHost webhook trusts.
	managerClient := func() client.Client {
		GinkgoHelper()

		managerConfig := rest.CopyConfig(bootstrapClusterProxy.GetRESTConfig())
		managerConfig.Impersonate = rest.ImpersonationConfig{
			UserName: hostRBACManager,
			Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:byoh-system", "system:authenticated"},
		}
		manager, err := client.New(managerConfig, client.Options{Scheme: bootstrapClusterProxy.GetScheme()})
		Expect(err).NotTo(HaveOccurred())

		return manager
	}

	// bindByoHost sets a machine reference and all three Secret references of byoHost, as the
	// manager does when it binds a host. The machine reference is set first, because the byohost
	// controller clears the references of a host without one.
	bindByoHost := func(byoHost *infrastructurev1beta1.ByoHost) {
		GinkgoHelper()

		manager := managerClient()
		statusPatch := client.MergeFrom(byoHost.DeepCopy())
		byoHost.Status.MachineRef = &corev1.ObjectReference{Namespace: namespace.Name, Name: "owned-machine"}
		err := manager.Status().Patch(ctx, byoHost, statusPatch)
		Expect(err).NotTo(HaveOccurred())

		specPatch := client.MergeFrom(byoHost.DeepCopy())
		for _, reference := range secretReferences {
			*reference.field(&byoHost.Spec) = &corev1.ObjectReference{Namespace: namespace.Name, Name: "owned-" + reference.path}
		}
		err = manager.Patch(ctx, byoHost, specPatch)
		Expect(err).NotTo(HaveOccurred())
	}

	It("Should allow the host its own ByoHost", func() {
		host := onboardHost()
		own := host.identity.ByoHostName()
		clients := actAs(host)

		byoHostRule := func(verb, subresource, name string) *authorizationv1.ResourceAttributes {
			return &authorizationv1.ResourceAttributes{
				Verb:        verb,
				Group:       "infrastructure.cluster.x-k8s.io",
				Resource:    "byohosts",
				Subresource: subresource,
				Namespace:   namespace.Name,
				Name:        name,
			}
		}

		allowed := []*authorizationv1.ResourceAttributes{
			byoHostRule("get", "", own),
			byoHostRule("update", "", own),
			byoHostRule("patch", "", own),
			byoHostRule("delete", "", own),
			byoHostRule("get", "status", own),
			byoHostRule("patch", "status", own),
		}
		for _, attrs := range allowed {
			Eventually(func() (bool, error) {
				return hostAllowed(ctx, clients.Kube, attrs)
			}, intervals...).Should(BeTrue(), "%s %s of the own ByoHost", attrs.Verb, attrs.Subresource)
		}
	})

	It("Should deny the host any right on another ByoHost of its tenant", func() {
		skipUntilHostBindingsRemoved()
		host := onboardHost()
		other := "other-" + host.identity.ByoHostName()
		clients := actAs(host)

		byoHostRule := func(verb, name string) *authorizationv1.ResourceAttributes {
			return &authorizationv1.ResourceAttributes{
				Verb:      verb,
				Group:     "infrastructure.cluster.x-k8s.io",
				Resource:  "byohosts",
				Namespace: namespace.Name,
				Name:      name,
			}
		}

		var allowed []string
		for _, attrs := range []*authorizationv1.ResourceAttributes{
			byoHostRule("get", other),
			byoHostRule("list", other),
			byoHostRule("patch", other),
			byoHostRule("list", ""),
		} {
			got, reviewErr := hostAllowed(ctx, clients.Kube, attrs)
			Expect(reviewErr).NotTo(HaveOccurred())
			if got {
				allowed = append(allowed, fmt.Sprintf("%s of ByoHost %q", attrs.Verb, attrs.Name))
			}
		}
		Expect(allowed).To(BeEmpty(), "the host is allowed to touch a ByoHost that is not its own")
	})

	It("Should have the ByoHost webhook cover the status subresource", func() {
		webhooks, err := kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().List(ctx, metav1.ListOptions{})
		Expect(err).NotTo(HaveOccurred())

		var resources []string
		for i := range webhooks.Items {
			for _, webhook := range webhooks.Items[i].Webhooks {
				if webhook.Name != byoHostWebhookName {
					continue
				}
				for _, rule := range webhook.Rules {
					resources = append(resources, rule.Resources...)
				}
			}
		}
		Expect(resources).To(ContainElements("byohosts", "byohosts/status"))
	})

	It("Should allow a host patching the status of its own ByoHost", func() {
		host := onboardHost()
		clients := actAs(host)
		byoHost := createByoHostAs(host, clients)

		err := heartbeatPatch(clients, byoHost)
		Expect(err).NotTo(HaveOccurred())

		got := &infrastructurev1beta1.ByoHost{}
		err = adminClient.Get(ctx, client.ObjectKeyFromObject(byoHost), got)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Status.LastHeartbeatTime).NotTo(BeNil())
	})

	It("Should deny a host patching the status of another host in its tenant", func() {
		first, second := onboardHost(), onboardHost()
		firstClients, secondClients := actAs(first), actAs(second)
		createByoHostAs(first, firstClients)
		secondByoHost := createByoHostAs(second, secondClients)

		err := heartbeatPatch(firstClients, secondByoHost)

		Expect(err).To(MatchError(ContainSubstring(fmt.Sprintf("admission webhook %q denied the request", byoHostWebhookName))))
		got := &infrastructurev1beta1.ByoHost{}
		err = adminClient.Get(ctx, client.ObjectKeyFromObject(secondByoHost), got)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Status.LastHeartbeatTime).To(BeNil())
	})

	It("Should deny a host patching the status of a ByoHost in another tenant", func() {
		host := onboardHost()
		clients := actAs(host)
		createByoHostAs(host, clients)

		other := secondTenant()
		otherHost := onboardHostIn(other.Name)
		otherByoHost := createByoHostAs(otherHost, actAs(otherHost))

		err := heartbeatPatch(clients, otherByoHost)

		Expect(err).To(MatchError(ContainSubstring(fmt.Sprintf("admission webhook %q denied the request", byoHostWebhookName))))
		got := &infrastructurev1beta1.ByoHost{}
		err = adminClient.Get(ctx, client.ObjectKeyFromObject(otherByoHost), got)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Status.LastHeartbeatTime).To(BeNil())
	})

	It("Should deny a host changing any of its three Secret references", func() {
		host := onboardHost()
		clients := actAs(host)
		byoHost := createByoHostAs(host, clients)

		// The operator sets the references, as the manager does when it binds the host.
		current := &infrastructurev1beta1.ByoHost{}
		err := adminClient.Get(ctx, client.ObjectKeyFromObject(byoHost), current)
		Expect(err).NotTo(HaveOccurred())
		bindByoHost(current)

		for _, reference := range secretReferences {
			target := &infrastructurev1beta1.ByoHost{ObjectMeta: metav1.ObjectMeta{Namespace: namespace.Name, Name: byoHost.Name}}
			hostPatch := client.MergeFrom(target.DeepCopy())
			*reference.field(&target.Spec) = &corev1.ObjectReference{Namespace: namespace.Name, Name: "byoh-token"}

			err = clients.Client.Patch(ctx, target, hostPatch)

			Expect(err).To(MatchError(ContainSubstring("cannot change "+reference.path)), "patch of %s", reference.path)
		}

		got := &infrastructurev1beta1.ByoHost{}
		err = adminClient.Get(ctx, client.ObjectKeyFromObject(byoHost), got)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Spec.BootstrapSecret).To(Equal(current.Spec.BootstrapSecret))
		Expect(got.Spec.InstallationSecret).To(Equal(current.Spec.InstallationSecret))
		Expect(got.Spec.UninstallationSecret).To(Equal(current.Spec.UninstallationSecret))
	})

	It("Should allow a host clearing its Secret references and changing labels", func() {
		host := onboardHost()
		clients := actAs(host)
		byoHost := createByoHostAs(host, clients)

		current := &infrastructurev1beta1.ByoHost{}
		err := adminClient.Get(ctx, client.ObjectKeyFromObject(byoHost), current)
		Expect(err).NotTo(HaveOccurred())
		bindByoHost(current)

		// The patch is computed against the ByoHost with its references, so clearing one is a change.
		err = adminClient.Get(ctx, client.ObjectKeyFromObject(byoHost), current)
		Expect(err).NotTo(HaveOccurred())
		target := current.DeepCopy()
		hostPatch := client.MergeFrom(current.DeepCopy())
		target.Spec.InstallationSecret = nil
		target.Labels = map[string]string{"host-rbac-e2e": "labeled"}
		err = clients.Client.Patch(ctx, target, hostPatch)
		Expect(err).NotTo(HaveOccurred())

		got := &infrastructurev1beta1.ByoHost{}
		err = adminClient.Get(ctx, client.ObjectKeyFromObject(byoHost), got)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Labels).To(HaveKeyWithValue("host-rbac-e2e", "labeled"))
		Expect(got.Spec.InstallationSecret).To(BeNil())
		Expect(got.Spec.BootstrapSecret).To(Equal(current.Spec.BootstrapSecret))
		Expect(got.Spec.UninstallationSecret).To(Equal(current.Spec.UninstallationSecret))
	})

	It("Should deny a host creating its ByoHost with a Secret reference set", func() {
		host := onboardHost()
		clients := actAs(host)

		for _, reference := range secretReferences {
			byoHost := &infrastructurev1beta1.ByoHost{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace.Name, Name: host.identity.ByoHostName()},
			}
			*reference.field(&byoHost.Spec) = &corev1.ObjectReference{Namespace: namespace.Name, Name: "byoh-token"}

			err := clients.Client.Create(ctx, byoHost)

			Expect(err).To(MatchError(ContainSubstring("cannot set "+reference.path+" on create")), "create with %s", reference.path)
		}

		err := adminClient.Get(ctx, client.ObjectKey{Namespace: namespace.Name, Name: host.identity.ByoHostName()}, &infrastructurev1beta1.ByoHost{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "no ByoHost was created, got %v", err)
	})

	It("Should allow a host creating its ByoHost with an empty spec and stamp its identity", func() {
		host := onboardHost()
		byoHost := createByoHostAs(host, actAs(host))

		got := &infrastructurev1beta1.ByoHost{}
		err := adminClient.Get(ctx, client.ObjectKeyFromObject(byoHost), got)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Spec.Identity).To(Equal(host.identity.String()))
	})

	It("Should deny a host creating a ByoHost named for another host", func() {
		first, second := onboardHost(), onboardHost()
		clients := actAs(first)

		byoHost := &infrastructurev1beta1.ByoHost{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace.Name, Name: second.identity.ByoHostName()},
		}
		err := clients.Client.Create(ctx, byoHost)

		Expect(err).To(MatchError(ContainSubstring(fmt.Sprintf("admission webhook %q denied the request", byoHostWebhookName))))
		Expect(err).To(MatchError(ContainSubstring("cannot create resource " + second.identity.ByoHostName())))
	})

	It("Should let the manager change the Secret references", func() {
		host := onboardHost()
		byoHost := createByoHostAs(host, actAs(host))

		manager := managerClient()

		current := &infrastructurev1beta1.ByoHost{}
		err := adminClient.Get(ctx, client.ObjectKeyFromObject(byoHost), current)
		Expect(err).NotTo(HaveOccurred())
		patch := client.MergeFrom(current.DeepCopy())
		for _, reference := range secretReferences {
			*reference.field(&current.Spec) = &corev1.ObjectReference{Namespace: namespace.Name, Name: "owned-" + reference.path}
		}
		err = manager.Patch(ctx, current, patch)
		Expect(err).NotTo(HaveOccurred())

		got := &infrastructurev1beta1.ByoHost{}
		err = adminClient.Get(ctx, client.ObjectKeyFromObject(byoHost), got)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Spec.BootstrapSecret).NotTo(BeNil())
		Expect(got.Spec.InstallationSecret).NotTo(BeNil())
		Expect(got.Spec.UninstallationSecret).NotTo(BeNil())
	})

	It("Should deny a host reading or changing another ByoHost of its tenant", func() {
		skipUntilHostBindingsRemoved()
		first, second := onboardHost(), onboardHost()
		firstClients, secondClients := actAs(first), actAs(second)
		createByoHostAs(first, firstClients)
		secondByoHost := createByoHostAs(second, secondClients)
		key := client.ObjectKeyFromObject(secondByoHost)

		notDenied := rbacDenials(map[string]func() error{
			"get": func() error {
				return firstClients.Client.Get(ctx, key, &infrastructurev1beta1.ByoHost{})
			},
			"list": func() error {
				return firstClients.Client.List(ctx, &infrastructurev1beta1.ByoHostList{}, client.InNamespace(namespace.Name))
			},
			"patch": func() error {
				target := &infrastructurev1beta1.ByoHost{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}
				hostPatch := client.MergeFrom(target.DeepCopy())
				target.Labels = map[string]string{"host-rbac-e2e": "other-host"}
				return firstClients.Client.Patch(ctx, target, hostPatch)
			},
		})

		Expect(notDenied).To(BeEmpty(), "requests on another host's ByoHost that RBAC did not refuse")
	})

	It("Should deny a host any right on a ByoHost in another tenant", func() {
		skipUntilHostBindingsRemoved()
		host := onboardHost()
		clients := actAs(host)
		createByoHostAs(host, clients)

		other := secondTenant()
		otherHost := onboardHostIn(other.Name)
		otherByoHost := createByoHostAs(otherHost, actAs(otherHost))
		key := client.ObjectKeyFromObject(otherByoHost)

		notDenied := rbacDenials(map[string]func() error{
			"get": func() error {
				return clients.Client.Get(ctx, key, &infrastructurev1beta1.ByoHost{})
			},
			"list": func() error {
				return clients.Client.List(ctx, &infrastructurev1beta1.ByoHostList{}, client.InNamespace(other.Name))
			},
			"patch": func() error {
				target := &infrastructurev1beta1.ByoHost{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}
				hostPatch := client.MergeFrom(target.DeepCopy())
				target.Labels = map[string]string{"host-rbac-e2e": "other-tenant"}
				return clients.Client.Patch(ctx, target, hostPatch)
			},
		})

		Expect(notDenied).To(BeEmpty(), "requests on a ByoHost of another tenant that RBAC did not refuse")
	})

	It("Should deny a host reading Secrets of its tenant, another tenant and kube-system", func() {
		skipUntilHostBindingsRemoved()
		host := onboardHost()
		clients := actAs(host)
		other := secondTenant()

		canaries := map[string]*corev1.Secret{}
		for _, tenant := range []string{namespace.Name, other.Name} {
			canary := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: tenant, Name: "canary-" + util.RandomString(6)}}
			err := adminClient.Create(ctx, canary)
			Expect(err).NotTo(HaveOccurred())
			canaries[tenant] = canary
		}

		requests := map[string]func() error{
			"list in kube-system": func() error {
				return clients.Client.List(ctx, &corev1.SecretList{}, client.InNamespace(metav1.NamespaceSystem))
			},
		}
		for tenant, canary := range canaries {
			requests["get in "+tenant] = func() error {
				return clients.Client.Get(ctx, client.ObjectKeyFromObject(canary), &corev1.Secret{})
			}
			requests["list in "+tenant] = func() error {
				return clients.Client.List(ctx, &corev1.SecretList{}, client.InNamespace(tenant))
			}
		}

		Expect(rbacDenials(requests)).To(BeEmpty(), "reads of Secrets that RBAC did not refuse")
	})
})
