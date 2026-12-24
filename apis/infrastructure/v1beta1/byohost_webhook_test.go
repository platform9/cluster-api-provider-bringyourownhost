// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
)

const (
	// statusTenant is the tenant namespace of the hosts in the status tests.
	statusTenant = "tenant-a"
)

var (
	// masterGroups puts a user in system:masters, so RBAC allows every request and
	// only admission can deny one.
	masterGroups = []string{"system:masters"}

	statusHostOne = identity.HostIdentity{
		TenantNamespace:    statusTenant,
		NormalizedHostName: "h1",
		Suffix:             "abc12",
	}
	statusHostTwo = identity.HostIdentity{
		TenantNamespace:    statusTenant,
		NormalizedHostName: "h2",
		Suffix:             "def34",
	}
)

func TestByoHostValidator_Handle_statusSubresource(t *testing.T) {
	testCases := []struct {
		name        string
		userName    string
		namespace   string
		oldIdentity string
		wantAllow   bool
		wantMsg     string
	}{
		{
			name:        "host patching the status of its own ByoHost",
			userName:    statusHostOne.String(),
			namespace:   statusTenant,
			oldIdentity: statusHostOne.String(),
			wantAllow:   true,
			wantMsg:     "",
		},
		{
			name:        "host patching the status of another host in its tenant",
			userName:    statusHostOne.String(),
			namespace:   statusTenant,
			oldIdentity: statusHostTwo.String(),
			wantAllow:   false,
			wantMsg:     statusHostOne.String() + " cannot update resource " + statusHostTwo.ByoHostName(),
		},
		{
			name:        "host patching the status of a ByoHost in another tenant",
			userName:    statusHostOne.String(),
			namespace:   "tenant-b",
			oldIdentity: statusHostOne.String(),
			wantAllow:   false,
			wantMsg:     statusHostOne.String() + " cannot create/update resource " + statusHostOne.ByoHostName(),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			v := newFakeByoHostValidator(t, nil)

			hostName := statusHostOne.ByoHostName()
			if tc.oldIdentity == statusHostTwo.String() {
				hostName = statusHostTwo.ByoHostName()
			}
			host := &ByoHost{
				TypeMeta: metav1.TypeMeta{
					Kind:       testByoHostKind,
					APIVersion: testAPIVersion,
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      hostName,
					Namespace: tc.namespace,
				},
				Spec: ByoHostSpec{
					Identity: tc.oldIdentity,
				},
			}
			raw, err := json.Marshal(host)
			require.NoError(t, err)

			req := admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{
					Operation:   admissionv1.Update,
					SubResource: "status",
					Namespace:   tc.namespace,
					UserInfo:    authenticationv1.UserInfo{Username: tc.userName},
					Object:      runtime.RawExtension{Raw: raw},
					OldObject:   runtime.RawExtension{Raw: raw},
				},
			}

			resp := v.Handle(t.Context(), req)

			assert.Equal(t, tc.wantAllow, resp.Allowed)
			assert.Equal(t, tc.wantMsg, resp.Result.Message)
		})
	}
}

// startByoHostWebhookEnv starts an API server with the ByoHost webhooks
// registered and returns it with the scheme of its clients. The Namespace
// statusTenant exists.
func startByoHostWebhookEnv(t *testing.T) (*envtest.Environment, *runtime.Scheme) {
	t.Helper()

	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
		WebhookInstallOptions: envtest.WebhookInstallOptions{
			Paths: []string{filepath.Join("..", "..", "..", "config", "webhook")},
		},
	}
	adminConfig, err := testEnv.Start()
	require.NoError(t, err)
	t.Cleanup(func() {
		stopErr := testEnv.Stop()
		assert.NoError(t, stopErr)
	})

	testScheme := runtime.NewScheme()
	err = scheme.AddToScheme(testScheme)
	require.NoError(t, err)
	err = AddToScheme(testScheme)
	require.NoError(t, err)

	webhookOptions := &testEnv.WebhookInstallOptions
	mgr, err := ctrl.NewManager(adminConfig, ctrl.Options{
		Scheme: testScheme,
		WebhookServer: webhook.NewServer(webhook.Options{
			Host:    webhookOptions.LocalServingHost,
			Port:    webhookOptions.LocalServingPort,
			CertDir: webhookOptions.LocalServingCertDir,
		}),
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	require.NoError(t, err)

	mgr.GetWebhookServer().Register("/validate-infrastructure-cluster-x-k8s-io-v1beta1-byohost", &webhook.Admission{
		Handler: &ByoHostValidator{
			Client:  mgr.GetClient(),
			Decoder: admission.NewDecoder(testScheme),
		},
	})
	mgr.GetWebhookServer().Register("/mutate-infrastructure-cluster-x-k8s-io-v1beta1-byohost", &webhook.Admission{
		Handler: &ByoHostIdentityStamper{
			Decoder: admission.NewDecoder(testScheme),
		},
	})

	err = (&BootstrapKubeconfig{}).SetupWebhookWithManager(mgr, fake.NewSimpleClientset().AuthorizationV1().SubjectAccessReviews())
	require.NoError(t, err)

	go func() {
		startErr := mgr.Start(t.Context())
		assert.NoError(t, startErr)
	}()

	dialer := &net.Dialer{Timeout: time.Second}
	addr := fmt.Sprintf("%s:%d", webhookOptions.LocalServingHost, webhookOptions.LocalServingPort)
	require.Eventually(t, func() bool {
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config:    &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the test server has a self-signed certificate
		}
		conn, dialErr := tlsDialer.DialContext(t.Context(), "tcp", addr)
		if dialErr != nil {
			return false
		}
		return conn.Close() == nil
	}, 10*time.Second, 100*time.Millisecond)

	adminClient, err := client.New(adminConfig, client.Options{Scheme: testScheme})
	require.NoError(t, err)
	err = adminClient.Create(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: statusTenant},
	})
	require.NoError(t, err)

	return testEnv, testScheme
}

// newWebhookUserClientInGroups returns a client that authenticates as userName
// in groups. RBAC decides what the groups may do.
func newWebhookUserClientInGroups(t *testing.T, testEnv *envtest.Environment, testScheme *runtime.Scheme, userName string, groups []string) client.Client {
	t.Helper()

	user, err := testEnv.AddUser(envtest.User{
		Name:   userName,
		Groups: groups,
	}, nil)
	require.NoError(t, err)

	userClient, err := client.New(user.Config(), client.Options{Scheme: testScheme})
	require.NoError(t, err)

	return userClient
}

// TestByoHostWebhook_statusPatchWithHostCertificate sends status patches
// through a real API server. The webhook registration decides whether the
// validator sees them.
func TestByoHostWebhook_statusPatchWithHostCertificate(t *testing.T) {
	testEnv, testScheme := startByoHostWebhookEnv(t)

	hostOneClient := newWebhookUserClientInGroups(t, testEnv, testScheme, statusHostOne.String(), masterGroups)
	hostTwoClient := newWebhookUserClientInGroups(t, testEnv, testScheme, statusHostTwo.String(), masterGroups)

	// Each host creates its own ByoHost, so the stamper records its identity.
	for hostClient, hostIdentity := range map[client.Client]identity.HostIdentity{
		hostOneClient: statusHostOne,
		hostTwoClient: statusHostTwo,
	} {
		createErr := hostClient.Create(t.Context(), &ByoHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      hostIdentity.ByoHostName(),
				Namespace: statusTenant,
			},
		})
		require.NoError(t, createErr)
	}

	patch := []byte(`{"status":{"machineRef":{"name":"machine-1"}}}`)

	testCases := []struct {
		name      string
		client    client.Client
		hostName  string
		wantAllow bool
	}{
		{
			name:      "host patching the status of its own ByoHost",
			client:    hostOneClient,
			hostName:  statusHostOne.ByoHostName(),
			wantAllow: true,
		},
		{
			name:      "host patching the status of another host in its tenant",
			client:    hostOneClient,
			hostName:  statusHostTwo.ByoHostName(),
			wantAllow: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			host := &ByoHost{
				ObjectMeta: metav1.ObjectMeta{
					Name:      tc.hostName,
					Namespace: statusTenant,
				},
			}

			err := tc.client.Status().Patch(t.Context(), host, client.RawPatch(types.MergePatchType, patch))

			if tc.wantAllow {
				require.NoError(t, err)
				assert.Equal(t, "machine-1", host.Status.MachineRef.Name)
				return
			}
			require.Error(t, err)
			assert.True(t, apierrors.IsForbidden(err), "want a forbidden error, got %v", err)
		})
	}
}

// secretRefs holds the three Secret references of a ByoHost spec.
type secretRefs struct {
	bootstrap      *corev1.ObjectReference
	installation   *corev1.ObjectReference
	uninstallation *corev1.ObjectReference
}

func secretRef(namespace, name string) *corev1.ObjectReference {
	return &corev1.ObjectReference{
		Namespace: namespace,
		Name:      name,
	}
}

func TestByoHostValidator_Handle_secretReferences(t *testing.T) {
	hostName := statusHostOne.ByoHostName()
	hostUser := statusHostOne.String()
	managerUser := kaapiManagerServiceAccount
	tokenUser := "system:serviceaccount:" + statusTenant + ":byoh"

	existing := secretRefs{
		bootstrap:      secretRef("", "m1-bootstrap"),
		installation:   secretRef("", "byoh-install-m1"),
		uninstallation: secretRef(statusTenant, "byoh-uninstall-m1"),
	}
	withBootstrap := func(refs secretRefs, ref *corev1.ObjectReference) secretRefs {
		refs.bootstrap = ref
		return refs
	}
	withInstallation := func(refs secretRefs, ref *corev1.ObjectReference) secretRefs {
		refs.installation = ref
		return refs
	}
	withUninstallation := func(refs secretRefs, ref *corev1.ObjectReference) secretRefs {
		refs.uninstallation = ref
		return refs
	}

	testCases := []struct {
		name      string
		operation admissionv1.Operation
		userName  string
		oldRefs   secretRefs
		newRefs   secretRefs
		newLabels map[string]string
		wantAllow bool
		wantMsg   string
	}{
		{
			name:      "host changes uninstallationSecret to another Secret",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldRefs:   existing,
			newRefs:   withUninstallation(existing, secretRef(statusTenant, "tenant-secret")),
			wantAllow: false,
			wantMsg:   hostUser + " cannot change spec.uninstallationSecret of resource " + hostName,
		},
		{
			name:      "host changes bootstrapSecret to another Secret",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldRefs:   existing,
			newRefs:   withBootstrap(existing, secretRef("", "tenant-secret")),
			wantAllow: false,
			wantMsg:   hostUser + " cannot change spec.bootstrapSecret of resource " + hostName,
		},
		{
			name:      "host changes installationSecret to another Secret",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldRefs:   existing,
			newRefs:   withInstallation(existing, secretRef("", "tenant-secret")),
			wantAllow: false,
			wantMsg:   hostUser + " cannot change spec.installationSecret of resource " + hostName,
		},
		{
			name:      "host sets an unset reference",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldRefs:   withUninstallation(existing, nil),
			newRefs:   existing,
			wantAllow: false,
			wantMsg:   hostUser + " cannot change spec.uninstallationSecret of resource " + hostName,
		},
		{
			name:      "host clears installationSecret",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldRefs:   existing,
			newRefs:   withInstallation(existing, nil),
			wantAllow: true,
			wantMsg:   "",
		},
		{
			name:      "host clears bootstrapSecret",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldRefs:   existing,
			newRefs:   withBootstrap(existing, nil),
			wantAllow: true,
			wantMsg:   "",
		},
		{
			name:      "host changes labels and keeps the references",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldRefs:   existing,
			newRefs:   existing,
			newLabels: map[string]string{"zone": "a"},
			wantAllow: true,
			wantMsg:   "",
		},
		{
			name:      "host updates a ByoHost that has no references",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldRefs:   secretRefs{},
			newRefs:   secretRefs{},
			wantAllow: true,
			wantMsg:   "",
		},
		{
			name:      "manager changes the references",
			operation: admissionv1.Update,
			userName:  managerUser,
			oldRefs:   existing,
			newRefs:   withUninstallation(existing, secretRef(statusTenant, "byoh-uninstall-m2")),
			wantAllow: true,
			wantMsg:   "",
		},
		{
			name:      "token ServiceAccount cannot change the references",
			operation: admissionv1.Update,
			userName:  tokenUser,
			oldRefs:   existing,
			newRefs:   withUninstallation(existing, secretRef(statusTenant, "byoh-uninstall-m2")),
			wantAllow: false,
			wantMsg: fmt.Sprintf("%s is not a valid agent username: identity %q is invalid: does not start with %q",
				tokenUser, tokenUser, identity.Prefix),
		},
		{
			name:      "host creates its ByoHost with uninstallationSecret",
			operation: admissionv1.Create,
			userName:  hostUser,
			newRefs:   secretRefs{uninstallation: secretRef(statusTenant, "tenant-secret")},
			wantAllow: false,
			wantMsg:   hostUser + " cannot set spec.uninstallationSecret on create of resource " + hostName,
		},
		{
			name:      "host creates its ByoHost with bootstrapSecret",
			operation: admissionv1.Create,
			userName:  hostUser,
			newRefs:   secretRefs{bootstrap: secretRef("", "tenant-secret")},
			wantAllow: false,
			wantMsg:   hostUser + " cannot set spec.bootstrapSecret on create of resource " + hostName,
		},
		{
			name:      "host creates its ByoHost with installationSecret",
			operation: admissionv1.Create,
			userName:  hostUser,
			newRefs:   secretRefs{installation: secretRef("", "tenant-secret")},
			wantAllow: false,
			wantMsg:   hostUser + " cannot set spec.installationSecret on create of resource " + hostName,
		},
		{
			name:      "host creates its ByoHost with an empty spec",
			operation: admissionv1.Create,
			userName:  hostUser,
			newRefs:   secretRefs{},
			wantAllow: true,
			wantMsg:   "",
		},
		{
			name:      "manager creates a ByoHost with references",
			operation: admissionv1.Create,
			userName:  managerUser,
			newRefs:   existing,
			wantAllow: true,
			wantMsg:   "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			v := newFakeByoHostValidator(t, nil)

			newHost := &ByoHost{
				TypeMeta: metav1.TypeMeta{
					Kind:       testByoHostKind,
					APIVersion: testAPIVersion,
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      hostName,
					Namespace: statusTenant,
					Labels:    tc.newLabels,
				},
				Spec: ByoHostSpec{
					Identity:             hostUser,
					BootstrapSecret:      tc.newRefs.bootstrap,
					InstallationSecret:   tc.newRefs.installation,
					UninstallationSecret: tc.newRefs.uninstallation,
				},
			}
			oldHost := newHost.DeepCopy()
			oldHost.Labels = nil
			oldHost.Spec.BootstrapSecret = tc.oldRefs.bootstrap
			oldHost.Spec.InstallationSecret = tc.oldRefs.installation
			oldHost.Spec.UninstallationSecret = tc.oldRefs.uninstallation

			newRaw, err := json.Marshal(newHost)
			require.NoError(t, err)
			oldRaw, err := json.Marshal(oldHost)
			require.NoError(t, err)

			req := admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{
					Operation: tc.operation,
					Namespace: statusTenant,
					UserInfo:  authenticationv1.UserInfo{Username: tc.userName},
					Object:    runtime.RawExtension{Raw: newRaw},
				},
			}
			if tc.operation == admissionv1.Update {
				req.OldObject = runtime.RawExtension{Raw: oldRaw}
			}

			resp := v.Handle(t.Context(), req)

			assert.Equal(t, tc.wantAllow, resp.Allowed)
			assert.Equal(t, tc.wantMsg, resp.Result.Message)
		})
	}
}

func TestByoHostValidator_Handle_attachedMachineLabel(t *testing.T) {
	hostName := statusHostOne.ByoHostName()
	hostUser := statusHostOne.String()
	managerUser := kaapiManagerServiceAccount
	labelKey := AttachedByoMachineLabel

	testCases := []struct {
		name      string
		operation admissionv1.Operation
		userName  string
		oldLabels map[string]string
		newLabels map[string]string
		wantAllow bool
		wantMsg   string
	}{
		{
			name:      "host sets the label on update",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldLabels: nil,
			newLabels: map[string]string{labelKey: "tenant-b.m1"},
			wantAllow: false,
			wantMsg:   hostUser + " cannot change label " + labelKey + " of resource " + hostName,
		},
		{
			name:      "host changes the label value",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldLabels: map[string]string{labelKey: "tenant-a.m1"},
			newLabels: map[string]string{labelKey: "tenant-b.m1"},
			wantAllow: false,
			wantMsg:   hostUser + " cannot change label " + labelKey + " of resource " + hostName,
		},
		{
			name:      "host keeps the label as it is",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldLabels: map[string]string{labelKey: "tenant-a.m1"},
			newLabels: map[string]string{labelKey: "tenant-a.m1", "zone": "a"},
			wantAllow: true,
			wantMsg:   "",
		},
		{
			name:      "host removes the label",
			operation: admissionv1.Update,
			userName:  hostUser,
			oldLabels: map[string]string{labelKey: "tenant-a.m1"},
			newLabels: nil,
			wantAllow: true,
			wantMsg:   "",
		},
		{
			name:      "host creates its ByoHost with the label",
			operation: admissionv1.Create,
			userName:  hostUser,
			newLabels: map[string]string{labelKey: "tenant-b.m1"},
			wantAllow: false,
			wantMsg:   hostUser + " cannot set label " + labelKey + " on create of resource " + hostName,
		},
		{
			name:      "manager sets the label",
			operation: admissionv1.Update,
			userName:  managerUser,
			oldLabels: nil,
			newLabels: map[string]string{labelKey: "tenant-a.m1"},
			wantAllow: true,
			wantMsg:   "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			v := newFakeByoHostValidator(t, nil)

			newHost := &ByoHost{
				TypeMeta: metav1.TypeMeta{
					Kind:       testByoHostKind,
					APIVersion: testAPIVersion,
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      hostName,
					Namespace: statusTenant,
					Labels:    tc.newLabels,
				},
				Spec: ByoHostSpec{
					Identity: hostUser,
				},
			}
			oldHost := newHost.DeepCopy()
			oldHost.Labels = tc.oldLabels

			newRaw, err := json.Marshal(newHost)
			require.NoError(t, err)
			oldRaw, err := json.Marshal(oldHost)
			require.NoError(t, err)

			req := admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{
					Operation: tc.operation,
					Namespace: statusTenant,
					UserInfo:  authenticationv1.UserInfo{Username: tc.userName},
					Object:    runtime.RawExtension{Raw: newRaw},
				},
			}
			if tc.operation == admissionv1.Update {
				req.OldObject = runtime.RawExtension{Raw: oldRaw}
			}

			resp := v.Handle(t.Context(), req)

			assert.Equal(t, tc.wantAllow, resp.Allowed)
			assert.Equal(t, tc.wantMsg, resp.Result.Message)
		})
	}
}

// TestByoHostWebhook_secretReferencesWithHostCertificate sends writes of the
// Secret references through a real API server.
func TestByoHostWebhook_secretReferencesWithHostCertificate(t *testing.T) {
	testEnv, testScheme := startByoHostWebhookEnv(t)

	hostOneClient := newWebhookUserClientInGroups(t, testEnv, testScheme, statusHostOne.String(), masterGroups)
	hostTwoClient := newWebhookUserClientInGroups(t, testEnv, testScheme, statusHostTwo.String(), masterGroups)
	managerClient := newWebhookUserClientInGroups(t, testEnv, testScheme, kaapiManagerServiceAccount, masterGroups)

	// Creating with a reference set is denied, so the host creates an empty
	// ByoHost and the manager sets the references afterwards.
	hostName := statusHostOne.ByoHostName()
	err := hostOneClient.Create(t.Context(), &ByoHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      hostName,
			Namespace: statusTenant,
		},
	})
	require.NoError(t, err)

	hostKey := client.ObjectKey{
		Namespace: statusTenant,
		Name:      hostName,
	}
	managerSets := &ByoHost{}
	err = managerClient.Get(t.Context(), hostKey, managerSets)
	require.NoError(t, err)
	managerSets.Spec.InstallationSecret = secretRef("", "byoh-install-m1")
	managerSets.Spec.UninstallationSecret = secretRef(statusTenant, "byoh-uninstall-m1")
	err = managerClient.Update(t.Context(), managerSets)
	require.NoError(t, err)

	hostPatch := func(c client.Client, patch string) error {
		host := &ByoHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      hostName,
				Namespace: statusTenant,
			},
		}
		return c.Patch(t.Context(), host, client.RawPatch(types.MergePatchType, []byte(patch)))
	}

	t.Run("host changes uninstallationSecret to tenant-secret", func(t *testing.T) {
		err := hostPatch(hostOneClient, `{"spec":{"uninstallationSecret":{"namespace":"tenant-a","name":"tenant-secret"}}}`)

		require.Error(t, err)
		assert.True(t, apierrors.IsForbidden(err), "want a forbidden error, got %v", err)
	})

	t.Run("host creates a ByoHost with uninstallationSecret set", func(t *testing.T) {
		err := hostTwoClient.Create(t.Context(), &ByoHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      statusHostTwo.ByoHostName(),
				Namespace: statusTenant,
			},
			Spec: ByoHostSpec{
				UninstallationSecret: secretRef(statusTenant, "tenant-secret"),
			},
		})

		require.Error(t, err)
		assert.True(t, apierrors.IsForbidden(err), "want a forbidden error, got %v", err)
	})

	t.Run("host clears installationSecret", func(t *testing.T) {
		err := hostPatch(hostOneClient, `{"spec":{"installationSecret":null}}`)
		require.NoError(t, err)

		got := &ByoHost{}
		err = managerClient.Get(t.Context(), hostKey, got)
		require.NoError(t, err)
		assert.Nil(t, got.Spec.InstallationSecret)
		assert.Equal(t, secretRef(statusTenant, "byoh-uninstall-m1"), got.Spec.UninstallationSecret)
	})
}

func TestSecretReferenceSet(t *testing.T) {
	ref := func(name string) *corev1.ObjectReference {
		return &corev1.ObjectReference{Name: name}
	}

	testCases := []struct {
		name     string
		oldSpec  ByoHostSpec
		newSpec  ByoHostSpec
		wantPath string
		wantSet  bool
	}{
		{
			name:     "no references set",
			wantPath: "",
		},
		{
			name:     "bootstrap set on an empty spec",
			newSpec:  ByoHostSpec{BootstrapSecret: ref("b")},
			wantPath: bootstrapRefPath,
			wantSet:  true,
		},
		{
			name:     "installation set on an empty spec",
			newSpec:  ByoHostSpec{InstallationSecret: ref("i")},
			wantPath: installationRefPath,
			wantSet:  true,
		},
		{
			name:     "uninstallation set on an empty spec",
			newSpec:  ByoHostSpec{UninstallationSecret: ref("u")},
			wantPath: uninstallationRefPath,
			wantSet:  true,
		},
		{
			name:     "bootstrap wins when several are set",
			newSpec:  ByoHostSpec{BootstrapSecret: ref("b"), InstallationSecret: ref("i")},
			wantPath: bootstrapRefPath,
			wantSet:  true,
		},
		{
			name:     "references equal to the old ones",
			oldSpec:  ByoHostSpec{BootstrapSecret: ref("b"), InstallationSecret: ref("i")},
			newSpec:  ByoHostSpec{BootstrapSecret: ref("b"), InstallationSecret: ref("i")},
			wantPath: "",
		},
		{
			name:     "reference cleared",
			oldSpec:  ByoHostSpec{BootstrapSecret: ref("b")},
			wantPath: "",
		},
		{
			name:     "only the second reference changed",
			oldSpec:  ByoHostSpec{BootstrapSecret: ref("b"), InstallationSecret: ref("i")},
			newSpec:  ByoHostSpec{BootstrapSecret: ref("b"), InstallationSecret: ref("other")},
			wantPath: installationRefPath,
			wantSet:  true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, gotSet := secretReferenceSet(&tc.oldSpec, &tc.newSpec)

			assert.Equal(t, tc.wantPath, gotPath)
			assert.Equal(t, tc.wantSet, gotSet)
		})
	}
}

func TestAttachedMachineLabelSet(t *testing.T) {
	testCases := []struct {
		name      string
		oldLabels map[string]string
		newLabels map[string]string
		want      bool
	}{
		{
			name: "no labels",
			want: false,
		},
		{
			name:      "label set on a host without it",
			newLabels: map[string]string{AttachedByoMachineLabel: "m1"},
			want:      true,
		},
		{
			name:      "label set to another value",
			oldLabels: map[string]string{AttachedByoMachineLabel: "m1"},
			newLabels: map[string]string{AttachedByoMachineLabel: "m2"},
			want:      true,
		},
		{
			name:      "label unchanged",
			oldLabels: map[string]string{AttachedByoMachineLabel: "m1"},
			newLabels: map[string]string{AttachedByoMachineLabel: "m1"},
			want:      false,
		},
		{
			name:      "label removed",
			oldLabels: map[string]string{AttachedByoMachineLabel: "m1"},
			want:      false,
		},
		{
			name:      "other label set",
			newLabels: map[string]string{"other": "x"},
			want:      false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := attachedMachineLabelSet(tc.oldLabels, tc.newLabels)

			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSecretReferenceChanged(t *testing.T) {
	testCases := []struct {
		name   string
		oldRef *corev1.ObjectReference
		newRef *corev1.ObjectReference
		want   bool
	}{
		{
			name: "both unset",
			want: false,
		},
		{
			name:   "set on a spec without it",
			newRef: &corev1.ObjectReference{Name: "s"},
			want:   true,
		},
		{
			name:   "cleared",
			oldRef: &corev1.ObjectReference{Name: "s"},
			want:   false,
		},
		{
			name:   "equal",
			oldRef: &corev1.ObjectReference{Namespace: "ns", Name: "s"},
			newRef: &corev1.ObjectReference{Namespace: "ns", Name: "s"},
			want:   false,
		},
		{
			name:   "other name",
			oldRef: &corev1.ObjectReference{Name: "s"},
			newRef: &corev1.ObjectReference{Name: "t"},
			want:   true,
		},
		{
			name:   "other namespace",
			oldRef: &corev1.ObjectReference{Namespace: "a", Name: "s"},
			newRef: &corev1.ObjectReference{Namespace: "b", Name: "s"},
			want:   true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := secretReferenceChanged(tc.oldRef, tc.newRef)

			assert.Equal(t, tc.want, got)
		})
	}
}

func TestByoHostValidator_Handle_clusterLabelUsers(t *testing.T) {
	const labelUser = "system:serviceaccount:kaapi:barista-controller-manager"
	const otherUser = "system:serviceaccount:kaapi:someone-else"

	baseHost := func() *ByoHost {
		return &ByoHost{
			TypeMeta: metav1.TypeMeta{
				Kind:       testByoHostKind,
				APIVersion: testAPIVersion,
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:      defaultHostName,
				Namespace: testNamespace,
				Labels:    map[string]string{"keep": "me"},
			},
			Spec: ByoHostSpec{
				Identity: byohHostOneUser,
			},
		}
	}

	testCases := []struct {
		name      string
		operation admissionv1.Operation
		userName  string
		mutate    func(h *ByoHost)
		wantAllow bool
		wantMsg   string
	}{
		{
			name:      "listed user sets the cluster-name-cp label",
			operation: admissionv1.Update,
			userName:  labelUser,
			mutate: func(h *ByoHost) {
				h.Labels[ClusterLabelCP] = "c1"
			},
			wantAllow: true,
		},
		{
			name:      "listed user sets both cluster labels",
			operation: admissionv1.Update,
			userName:  labelUser,
			mutate: func(h *ByoHost) {
				h.Labels[ClusterLabel] = "c1"
				h.Labels[ClusterLabelCP] = "c1"
			},
			wantAllow: true,
		},
		{
			name:      "listed user removes the cluster labels",
			operation: admissionv1.Update,
			userName:  labelUser,
			mutate: func(h *ByoHost) {
				delete(h.Labels, ClusterLabel)
				delete(h.Labels, ClusterLabelCP)
			},
			wantAllow: true,
		},
		{
			name:      "listed user changes another label",
			operation: admissionv1.Update,
			userName:  labelUser,
			mutate: func(h *ByoHost) {
				h.Labels["keep"] = "changed"
			},
			wantAllow: false,
			wantMsg:   labelUser + " can only change labels " + ClusterLabel + " and " + ClusterLabelCP + " of resource " + defaultHostName,
		},
		{
			name:      "listed user adds an annotation",
			operation: admissionv1.Update,
			userName:  labelUser,
			mutate: func(h *ByoHost) {
				h.Annotations = map[string]string{"a": "b"}
			},
			wantAllow: false,
			wantMsg:   labelUser + " can only change labels " + ClusterLabel + " and " + ClusterLabelCP + " of resource " + defaultHostName,
		},
		{
			name:      "listed user changes the spec",
			operation: admissionv1.Update,
			userName:  labelUser,
			mutate: func(h *ByoHost) {
				h.Spec.BootstrapSecret = secretRef(testNamespace, "s")
			},
			wantAllow: false,
			wantMsg:   labelUser + " can only change labels " + ClusterLabel + " and " + ClusterLabelCP + " of resource " + defaultHostName,
		},
		{
			name:      "listed user changes the status",
			operation: admissionv1.Update,
			userName:  labelUser,
			mutate: func(h *ByoHost) {
				h.Status.MachineRef = &corev1.ObjectReference{Name: "m"}
			},
			wantAllow: false,
			wantMsg:   labelUser + " can only change labels " + ClusterLabel + " and " + ClusterLabelCP + " of resource " + defaultHostName,
		},
		{
			name:      "listed user cannot create a host",
			operation: admissionv1.Create,
			userName:  labelUser,
			mutate:    func(_ *ByoHost) {},
			wantAllow: false,
			wantMsg:   labelUser + " cannot create resource " + defaultHostName,
		},
		{
			name:      "unlisted user setting the cluster label is denied",
			operation: admissionv1.Update,
			userName:  otherUser,
			mutate: func(h *ByoHost) {
				h.Labels[ClusterLabelCP] = "c1"
			},
			wantAllow: false,
			wantMsg:   otherUser + " is not a valid agent username: identity \"" + otherUser + "\" is invalid: does not start with \"byoh:host:\"",
		},
		{
			name:      "agent updating its own host is unchanged",
			operation: admissionv1.Update,
			userName:  byohHostOneUser,
			mutate: func(h *ByoHost) {
				h.Labels["keep"] = "changed"
			},
			wantAllow: true,
		},
		{
			name:      "agent of another host is still denied",
			operation: admissionv1.Update,
			userName:  byohHostTwoUser,
			mutate: func(h *ByoHost) {
				h.Labels[ClusterLabelCP] = "c1"
			},
			wantAllow: false,
			wantMsg:   byohHostTwoUser + " cannot update resource " + defaultHostName,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			v := newFakeByoHostValidator(t, nil)
			v.ClusterLabelUsers = []string{labelUser}

			oldHost := baseHost()
			oldRaw, err := json.Marshal(oldHost)
			require.NoError(t, err)

			newHost := baseHost()
			tc.mutate(newHost)
			newRaw, err := json.Marshal(newHost)
			require.NoError(t, err)

			req := admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{
					Operation: tc.operation,
					Namespace: testNamespace,
					UserInfo:  authenticationv1.UserInfo{Username: tc.userName},
					Object:    runtime.RawExtension{Raw: newRaw},
				},
			}
			if tc.operation == admissionv1.Update {
				req.OldObject = runtime.RawExtension{Raw: oldRaw}
			}

			resp := v.Handle(t.Context(), req)

			assert.Equal(t, tc.wantAllow, resp.Allowed)
			assert.Equal(t, tc.wantMsg, resp.Result.Message)
		})
	}
}
