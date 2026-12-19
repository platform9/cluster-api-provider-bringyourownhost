// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package rbacharness

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	certv1 "k8s.io/api/certificates/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
	controllers "github.com/platform9/cluster-api-provider-bringyourownhost/controllers/infrastructure"
)

const (
	byohGroup = "infrastructure.cluster.x-k8s.io"
	csrGroup  = "certificates.k8s.io"
	ownHost   = "h1-abc12"

	capiGroup = "cluster.x-k8s.io"
	rbacGroup = "rbac.authorization.k8s.io"

	deniedHost = "h3-qrs77"
	otherHost  = "h2-xyz99"

	rbacAPIGroup = "rbac.authorization.k8s.io"
	maxLifetime  = 3600

	reissuePermittedUser = "tenant-a-user"
)

var (
	// servers holds one running API server per RBAC source.
	servers = map[rbacSource]*apiServer{}

	// reissuerRoleNames is the name of the identity reissuer ClusterRole in each
	// source. The chart adds the byoh- prefix that kustomize adds on deploy.
	reissuerRoleNames = map[rbacSource]string{
		sourceKustomize: "identity-reissuer",
		sourceHelm:      "byoh-identity-reissuer",
	}
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	defer func() {
		for source, srv := range servers {
			err := srv.stop()
			if err != nil {
				fmt.Fprintf(os.Stderr, "stop API server for %s: %v\n", source, err)
			}
		}
	}()

	for _, source := range sources {
		srv, err := startAPIServer(context.Background(), source)
		if err != nil {
			fmt.Fprintf(os.Stderr, "start API server for %s: %v\n", source, err)
			return 1
		}
		servers[source] = srv
	}
	return m.Run()
}

// TestRBAC_HostKeepsAccess lists the access the agent and byohctl need. A
// later change that tightens the RBAC must keep every row allowed. The access
// comes from the Role the approver creates for the host.
func TestRBAC_HostKeepsAccess(t *testing.T) {
	ownHostSelector := &authv1.FieldSelectorAttributes{
		Requirements: []metav1.FieldSelectorRequirement{
			{
				Key:      "metadata.name",
				Operator: metav1.FieldSelectorOpIn,
				Values:   []string{ownHost},
			},
		},
	}

	testCases := []struct {
		name  string
		attrs authv1.ResourceAttributes
	}{
		{
			name: "create own ByoHost",
			attrs: authv1.ResourceAttributes{
				Verb:      "create",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: tenantA,
			},
		},
		{
			name: "get own ByoHost",
			attrs: authv1.ResourceAttributes{
				Verb:      "get",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: tenantA,
				Name:      ownHost,
			},
		},
		{
			name: "list own ByoHost with the name selector",
			attrs: authv1.ResourceAttributes{
				Verb:          "list",
				Group:         byohGroup,
				Resource:      "byohosts",
				Namespace:     tenantA,
				Name:          ownHost,
				FieldSelector: ownHostSelector,
			},
		},
		{
			name: "watch own ByoHost with the name selector",
			attrs: authv1.ResourceAttributes{
				Verb:          "watch",
				Group:         byohGroup,
				Resource:      "byohosts",
				Namespace:     tenantA,
				Name:          ownHost,
				FieldSelector: ownHostSelector,
			},
		},
		{
			name: "update own ByoHost",
			attrs: authv1.ResourceAttributes{
				Verb:      "update",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: tenantA,
				Name:      ownHost,
			},
		},
		{
			name: "patch own ByoHost",
			attrs: authv1.ResourceAttributes{
				Verb:      "patch",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: tenantA,
				Name:      ownHost,
			},
		},
		{
			name: "delete own ByoHost",
			attrs: authv1.ResourceAttributes{
				Verb:      "delete",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: tenantA,
				Name:      ownHost,
			},
		},
		{
			name: "get own ByoHost status",
			attrs: authv1.ResourceAttributes{
				Verb:        "get",
				Group:       byohGroup,
				Resource:    "byohosts",
				Subresource: "status",
				Namespace:   tenantA,
				Name:        ownHost,
			},
		},
		{
			name: "patch own ByoHost status",
			attrs: authv1.ResourceAttributes{
				Verb:        "patch",
				Group:       byohGroup,
				Resource:    "byohosts",
				Subresource: "status",
				Namespace:   tenantA,
				Name:        ownHost,
			},
		},
		{
			name: "create Events in the tenant",
			attrs: authv1.ResourceAttributes{
				Verb:      "create",
				Resource:  "events",
				Namespace: tenantA,
			},
		},
		{
			name: "patch Events in the tenant",
			attrs: authv1.ResourceAttributes{
				Verb:      "patch",
				Resource:  "events",
				Namespace: tenantA,
			},
		},
	}

	for _, source := range sources {
		srv := servers[source]

		role, binding := controllers.HostScopedRBAC(identity.HostIdentity{
			TenantNamespace:    tenantA,
			NormalizedHostName: "h1",
			Suffix:             "abc12",
		})
		err := srv.createRBAC(t.Context(), role, binding)
		require.NoError(t, err)

		ownGet := &authv1.ResourceAttributes{
			Verb:      "get",
			Group:     byohGroup,
			Resource:  "byohosts",
			Namespace: tenantA,
			Name:      ownHost,
		}
		requireAllowedEventually(t, srv, hostSubject, ownGet, true, "authorizer did not see the Role of %s", ownHost)

		for _, tc := range testCases {
			t.Run(fmt.Sprintf("%s/%s", source, tc.name), func(t *testing.T) {
				got, err := srv.allowed(t.Context(), hostSubject, &tc.attrs)
				require.NoError(t, err)
				assert.True(t, got)
			})
		}
	}
}

// TestRBAC_BootstrapAccess pins the access of a bootstrap token: the CSR verbs
// the agent uses and nothing else.
func TestRBAC_BootstrapAccess(t *testing.T) {
	csr := func(verb string) authv1.ResourceAttributes {
		return authv1.ResourceAttributes{
			Verb:     verb,
			Group:    csrGroup,
			Resource: "certificatesigningrequests",
		}
	}
	csrSubresource := func(verb, subresource string) authv1.ResourceAttributes {
		attrs := csr(verb)
		attrs.Subresource = subresource
		return attrs
	}

	testCases := []struct {
		name      string
		attrs     authv1.ResourceAttributes
		wantAllow bool
	}{
		{
			name:      "create CSRs",
			attrs:     csr("create"),
			wantAllow: true,
		},
		{
			name:      "get CSRs",
			attrs:     csr("get"),
			wantAllow: true,
		},
		{
			name:      "list CSRs",
			attrs:     csr("list"),
			wantAllow: true,
		},
		{
			name:      "watch CSRs",
			attrs:     csr("watch"),
			wantAllow: true,
		},
		{
			name:      "update CSRs",
			attrs:     csr("update"),
			wantAllow: false,
		},
		{
			name:      "patch CSRs",
			attrs:     csr("patch"),
			wantAllow: false,
		},
		{
			name:      "delete CSRs",
			attrs:     csr("delete"),
			wantAllow: false,
		},
		{
			name:      "deletecollection CSRs",
			attrs:     csr("deletecollection"),
			wantAllow: false,
		},
		{
			name:      "update CSR approval",
			attrs:     csrSubresource("update", "approval"),
			wantAllow: false,
		},
		{
			name:      "update CSR status",
			attrs:     csrSubresource("update", "status"),
			wantAllow: false,
		},
		{
			name: "approve on the kube-apiserver-client signer",
			attrs: authv1.ResourceAttributes{
				Verb:     "approve",
				Group:    csrGroup,
				Resource: "signers",
				Name:     certv1.KubeAPIServerClientSignerName,
			},
			wantAllow: false,
		},
		{
			name: "get a Secret in kube-system",
			attrs: authv1.ResourceAttributes{
				Verb:      "get",
				Resource:  "secrets",
				Namespace: metav1.NamespaceSystem,
			},
			wantAllow: false,
		},
		{
			name: "get a Secret in tenant-a",
			attrs: authv1.ResourceAttributes{
				Verb:      "get",
				Resource:  "secrets",
				Namespace: tenantA,
			},
			wantAllow: false,
		},
		{
			name: "create BootstrapKubeconfigs in tenant-a",
			attrs: authv1.ResourceAttributes{
				Verb:      "create",
				Group:     byohGroup,
				Resource:  "bootstrapkubeconfigs",
				Namespace: tenantA,
			},
			wantAllow: false,
		},
		{
			name: "list ByoHosts in tenant-a",
			attrs: authv1.ResourceAttributes{
				Verb:      "list",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: tenantA,
			},
			wantAllow: false,
		},
	}

	for _, source := range sources {
		srv := servers[source]
		for _, tc := range testCases {
			t.Run(fmt.Sprintf("%s/%s", source, tc.name), func(t *testing.T) {
				got, err := srv.allowed(t.Context(), bootstrapSubject, &tc.attrs)
				require.NoError(t, err)
				assert.Equal(t, tc.wantAllow, got)
			})
		}
	}
}

// createDeniedHostRBAC creates the Role and RoleBinding of host h3-qrs77, which
// no other test uses, and returns once the authorizer reflects them.
func createDeniedHostRBAC(t *testing.T, srv *apiServer, host subject) {
	t.Helper()

	role, binding := controllers.HostScopedRBAC(identity.HostIdentity{
		TenantNamespace:    tenantA,
		NormalizedHostName: "h3",
		Suffix:             "qrs77",
	})
	err := srv.createRBAC(t.Context(), role, binding)
	require.NoError(t, err)

	attrs := &authv1.ResourceAttributes{
		Verb:      "get",
		Group:     byohGroup,
		Resource:  "byohosts",
		Namespace: tenantA,
		Name:      deniedHost,
	}
	requireAllowedEventually(t, srv, host, attrs, true, "authorizer did not see the Role of %s", deniedHost)
}

// TestRBAC_HostDeniedRights lists the rights a host must never hold. The
// identity holds every group of a real certificate, so the rows also cover any
// cluster-wide binding of the tenant group. A change that adds one of these
// rights to a shipped file or to the Role of a host fails the matching row.
func TestRBAC_HostDeniedRights(t *testing.T) {
	host1 := subject{
		user: "byoh:host:tenant-a:" + deniedHost,
		groups: []string{
			identity.TenantGroupPrefix + tenantA,
			"system:authenticated",
		},
	}

	resource := func(namespace, verb, group, resource, subresource, name string) authv1.ResourceAttributes {
		return authv1.ResourceAttributes{
			Verb:        verb,
			Group:       group,
			Resource:    resource,
			Subresource: subresource,
			Namespace:   namespace,
			Name:        name,
		}
	}

	testCases := []struct {
		name  string
		attrs authv1.ResourceAttributes
	}{
		{name: "create bootstrapkubeconfigs", attrs: resource(tenantA, "create", byohGroup, "bootstrapkubeconfigs", "", "")},
		{
			name:  "create certificatesigningrequests",
			attrs: resource("", "create", csrGroup, "certificatesigningrequests", "", ""),
		},
		{
			name:  "list certificatesigningrequests",
			attrs: resource("", "list", csrGroup, "certificatesigningrequests", "", ""),
		},
		{name: "update bootstrapkubeconfigs status", attrs: resource(tenantA, "update", byohGroup, "bootstrapkubeconfigs", "status", "")},
		{
			name:  "update bootstrapkubeconfigs status by name",
			attrs: resource(tenantA, "update", byohGroup, "bootstrapkubeconfigs", "status", deniedHost),
		},
		{name: "create roles", attrs: resource(tenantA, "create", rbacGroup, "roles", "", "")},
		{name: "create rolebindings", attrs: resource(tenantA, "create", rbacGroup, "rolebindings", "", "")},
		{name: "update machines", attrs: resource(tenantA, "update", capiGroup, "machines", "", "")},
		{name: "update machines by name", attrs: resource(tenantA, "update", capiGroup, "machines", "", deniedHost)},
		{name: "patch machines", attrs: resource(tenantA, "patch", capiGroup, "machines", "", "")},
		{name: "patch machines by name", attrs: resource(tenantA, "patch", capiGroup, "machines", "", deniedHost)},
		{name: "update machinedeployments", attrs: resource(tenantA, "update", capiGroup, "machinedeployments", "", "")},
		{name: "update machinedeployments by name", attrs: resource(tenantA, "update", capiGroup, "machinedeployments", "", deniedHost)},
		{name: "patch machinedeployments", attrs: resource(tenantA, "patch", capiGroup, "machinedeployments", "", "")},
		{name: "patch machinedeployments by name", attrs: resource(tenantA, "patch", capiGroup, "machinedeployments", "", deniedHost)},
		{name: "update machinedeployments scale", attrs: resource(tenantA, "update", capiGroup, "machinedeployments", "scale", "")},
		{
			name:  "update machinedeployments scale by name",
			attrs: resource(tenantA, "update", capiGroup, "machinedeployments", "scale", deniedHost),
		},
		{name: "patch machinedeployments scale", attrs: resource(tenantA, "patch", capiGroup, "machinedeployments", "scale", "")},
		{
			name:  "patch machinedeployments scale by name",
			attrs: resource(tenantA, "patch", capiGroup, "machinedeployments", "scale", deniedHost),
		},
		{name: "create serviceaccounts token", attrs: resource(tenantA, "create", "", "serviceaccounts", "token", "")},
		{name: "list secrets", attrs: resource(tenantA, "list", "", "secrets", "", "")},
		{
			name:  "get a Secret its Role does not name",
			attrs: resource(tenantA, "get", "", "secrets", "", "foo"),
		},
		{
			name:  "get a Secret in kube-system",
			attrs: resource("kube-system", "get", "", "secrets", "", "foo"),
		},
		{
			name:  "get the ByoHost of another host",
			attrs: resource(tenantA, "get", byohGroup, "byohosts", "", otherHost),
		},
		{
			name:  "list ByoHosts without a name selector",
			attrs: resource(tenantA, "list", byohGroup, "byohosts", "", ""),
		},
		{
			name:  "list the ByoHost of another host",
			attrs: resource(tenantA, "list", byohGroup, "byohosts", "", otherHost),
		},
	}

	for _, source := range sources {
		srv := servers[source]
		createDeniedHostRBAC(t, srv, host1)

		for _, tc := range testCases {
			t.Run(fmt.Sprintf("%s/%s", source, tc.name), func(t *testing.T) {
				got, err := srv.allowed(t.Context(), host1, &tc.attrs)
				require.NoError(t, err)
				assert.False(t, got)
			})
		}
	}
}

// TestRBAC_ReissueGate asks the validating webhook to admit a
// BootstrapKubeconfig that sets reissueIdentity. The API server runs the RBAC
// authorizer for the review. Only a user with a RoleBinding to the shipped
// ClusterRole in the namespace of the object is admitted.
func TestRBAC_ReissueGate(t *testing.T) {
	const hostName = "h1"
	reissueIdentity := func(namespace string) string {
		return identity.HostIdentity{
			TenantNamespace:    namespace,
			NormalizedHostName: hostName,
			Suffix:             "abc12",
		}.String()
	}

	testCases := []struct {
		name      string
		user      string
		groups    []string
		namespace string
		wantAllow bool
	}{
		{
			name:      "user bound to the reissuer role in the namespace",
			user:      reissuePermittedUser,
			groups:    []string{"system:authenticated"},
			namespace: tenantA,
			wantAllow: true,
		},
		{
			name:      "user bound to the reissuer role in another namespace",
			user:      reissuePermittedUser,
			groups:    []string{"system:authenticated"},
			namespace: tenantB,
			wantAllow: false,
		},
		{
			name:      "user without the reissuer role",
			user:      "tenant-a-writer",
			groups:    []string{"system:authenticated"},
			namespace: tenantA,
			wantAllow: false,
		},
		{
			name:      "bootstrap token",
			user:      bootstrapSubject.user,
			groups:    bootstrapSubject.groups,
			namespace: tenantA,
			wantAllow: false,
		},
		{
			name:      "host certificate",
			user:      hostSubject.user,
			groups:    hostSubject.groups,
			namespace: tenantA,
			wantAllow: false,
		},
	}

	for _, source := range sources {
		srv := servers[source]
		clients, err := kubernetes.NewForConfig(srv.adminConfig())
		require.NoError(t, err)

		binding := &rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "reissuer",
				Namespace: tenantA,
			},
			Subjects: []rbacv1.Subject{
				{
					Kind:     rbacv1.UserKind,
					APIGroup: rbacv1.GroupName,
					Name:     reissuePermittedUser,
				},
			},
			RoleRef: rbacv1.RoleRef{
				APIGroup: rbacv1.GroupName,
				Kind:     clusterRoleKind,
				Name:     reissuerRoleNames[source],
			},
		}
		_, err = clients.RbacV1().RoleBindings(tenantA).Create(t.Context(), binding, metav1.CreateOptions{})
		require.NoError(t, err)

		validator := &infrastructurev1beta1.BootstrapKubeconfigValidator{
			Reviews: clients.AuthorizationV1().SubjectAccessReviews(),
		}
		stamp := func(user string, groups []string, namespace string) error {
			ctx := admission.NewContextWithRequest(t.Context(), admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{
					Operation: admissionv1.Create,
					UserInfo:  authenticationv1.UserInfo{Username: user, Groups: groups},
				},
			})
			obj := &infrastructurev1beta1.BootstrapKubeconfig{
				ObjectMeta: metav1.ObjectMeta{Name: "reissue", Namespace: namespace},
				Spec: infrastructurev1beta1.BootstrapKubeconfigSpec{
					HostName:        hostName,
					ReissueIdentity: reissueIdentity(namespace),
				},
			}
			_, err := validator.ValidateCreate(ctx, obj)
			return err
		}

		require.Eventually(t, func() bool {
			return stamp(reissuePermittedUser, []string{"system:authenticated"}, tenantA) == nil
		}, 10*time.Second, 100*time.Millisecond, "authorizer did not see the RoleBinding in %s", source)

		for _, tc := range testCases {
			t.Run(fmt.Sprintf("%s/%s", source, tc.name), func(t *testing.T) {
				err := stamp(tc.user, tc.groups, tc.namespace)

				if tc.wantAllow {
					assert.NoError(t, err)
					return
				}
				require.Error(t, err)
				assert.ErrorIs(t, err, infrastructurev1beta1.ErrReissueDenied)
			})
		}
	}
}

// TestRBAC_ReissuerRoleHasNoBinding checks that the manager does not bind the
// reissuer role to anyone. A tenant gets it through its own RoleBinding.
func TestRBAC_ReissuerRoleHasNoBinding(t *testing.T) {
	for _, source := range sources {
		t.Run(string(source), func(t *testing.T) {
			srv := servers[source]
			clients, err := kubernetes.NewForConfig(srv.adminConfig())
			require.NoError(t, err)

			_, err = clients.RbacV1().ClusterRoles().Get(t.Context(), reissuerRoleNames[source], metav1.GetOptions{})
			require.NoError(t, err, "the reissuer ClusterRole must exist for the check to mean anything")

			var bound []string

			bindings, err := clients.RbacV1().ClusterRoleBindings().List(t.Context(), metav1.ListOptions{})
			require.NoError(t, err)
			require.NotEmpty(t, bindings.Items)
			for _, binding := range bindings.Items {
				if binding.RoleRef.Name == reissuerRoleNames[source] {
					bound = append(bound, "ClusterRoleBinding "+binding.Name)
				}
			}

			roleBindings, err := clients.RbacV1().RoleBindings(metav1.NamespaceAll).List(t.Context(), metav1.ListOptions{})
			require.NoError(t, err)
			for _, binding := range roleBindings.Items {
				if binding.RoleRef.Name == reissuerRoleNames[source] && binding.Name != "reissuer" {
					bound = append(bound, "RoleBinding "+binding.Namespace+"/"+binding.Name)
				}
			}

			assert.Empty(t, bound)
		})
	}
}

func TestAPIServer_Apply(t *testing.T) {
	testCases := []struct {
		name string
		doc  string
	}{
		{
			name: "non-RBAC kind",
			doc:  "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: c\n",
		},
		{
			name: "field the kind does not define",
			doc:  "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: r\nrulez: []\n",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := &apiServer{
				clients: fake.NewSimpleClientset(),
			}
			err := srv.apply(t.Context(), []byte(tc.doc))
			require.Error(t, err)
		})
	}

	t.Run("valid ClusterRole", func(t *testing.T) {
		srv := &apiServer{
			clients: fake.NewSimpleClientset(),
		}
		err := srv.apply(t.Context(), []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: r\n"))
		require.NoError(t, err)

		_, err = srv.clients.RbacV1().ClusterRoles().Get(t.Context(), "r", metav1.GetOptions{})
		require.NoError(t, err)
	})
}

func TestAPIServer_CreateRBAC(t *testing.T) {
	srv := &apiServer{
		clients: fake.NewSimpleClientset(),
	}
	role, binding := controllers.HostScopedRBAC(identity.HostIdentity{
		TenantNamespace:    tenantA,
		NormalizedHostName: "h1",
		Suffix:             "abc12",
	})

	err := srv.createRBAC(t.Context(), role, binding)
	require.NoError(t, err)

	changed := role.DeepCopy()
	changed.Rules = nil
	err = srv.createRBAC(t.Context(), changed, binding)
	require.NoError(t, err)

	got, err := srv.clients.RbacV1().Roles(tenantA).Get(t.Context(), role.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, role.Rules, got.Rules)
}

func TestAPIServer_Allowed(t *testing.T) {
	createCSR := authv1.ResourceAttributes{
		Verb:     "create",
		Group:    "certificates.k8s.io",
		Resource: "certificatesigningrequests",
	}
	getSecret := authv1.ResourceAttributes{
		Verb:      "get",
		Resource:  "secrets",
		Namespace: tenantA,
	}

	testCases := []struct {
		name      string
		subject   subject
		attrs     authv1.ResourceAttributes
		wantAllow bool
	}{
		{
			name:      "bootstrap identity creates CSRs",
			subject:   bootstrapSubject,
			attrs:     createCSR,
			wantAllow: true,
		},
		{
			name:      "bootstrap identity reads a Secret in tenant-a",
			subject:   bootstrapSubject,
			attrs:     getSecret,
			wantAllow: false,
		},
		{
			name: "user without groups creates CSRs",
			subject: subject{
				user: "nobody",
			},
			attrs:     createCSR,
			wantAllow: false,
		},
		{
			name: "user without groups reads a Secret in tenant-a",
			subject: subject{
				user: "nobody",
			},
			attrs:     getSecret,
			wantAllow: false,
		},
		{
			name:      "cert host without a Role reads a Secret in tenant-a",
			subject:   hostSubject,
			attrs:     getSecret,
			wantAllow: false,
		},
	}

	for _, source := range sources {
		srv := servers[source]
		for _, tc := range testCases {
			t.Run(fmt.Sprintf("%s/%s", source, tc.name), func(t *testing.T) {
				got, err := srv.allowed(t.Context(), tc.subject, &tc.attrs)
				require.NoError(t, err)
				assert.Equal(t, tc.wantAllow, got)
			})
		}
	}
}

// tenantGroupSubject returns the identity of a certificate for user with every
// group the agent requests: the tenant-a group.
func tenantGroupSubject(user string) subject {
	return subject{
		user: user,
		groups: []string{
			identity.TenantGroupPrefix + tenantA,
			authenticatedGroup,
		},
	}
}

// createHostScopedRBAC creates, through the approver's own builder, the Role and
// RoleBinding of the hosts h1-abc12 and h2-xyz99 in tenant-a. It returns once
// the authorizer reflects both, because it reads the objects from a cache.
func createHostScopedRBAC(t *testing.T, srv *apiServer, host1, host2 subject) {
	t.Helper()

	hosts := []identity.HostIdentity{
		{
			TenantNamespace:    tenantA,
			NormalizedHostName: "h1",
			Suffix:             "abc12",
		},
		{
			TenantNamespace:    tenantA,
			NormalizedHostName: "h2",
			Suffix:             "xyz99",
		},
	}
	for _, host := range hosts {
		role, binding := controllers.HostScopedRBAC(host)
		err := srv.createRBAC(t.Context(), role, binding)
		require.NoError(t, err)
	}

	for subject, name := range map[*subject]string{&host1: ownHost, &host2: otherHost} {
		attrs := &authv1.ResourceAttributes{
			Verb:      "get",
			Group:     byohGroup,
			Resource:  "byohosts",
			Namespace: tenantA,
			Name:      name,
		}
		requireAllowedEventually(t, srv, *subject, attrs, true, "authorizer did not see the Role of %s", name)
	}
}

// TestRBAC_HostScopedRole checks the access of a host whose certificate holds
// the tenant group and its own user, against the Role and RoleBinding the
// approver creates for each host.
func TestRBAC_HostScopedRole(t *testing.T) {
	host1 := tenantGroupSubject("byoh:host:tenant-a:h1-abc12")
	host2 := tenantGroupSubject("byoh:host:tenant-a:h2-xyz99")

	selector := func(name string) *authv1.FieldSelectorAttributes {
		return &authv1.FieldSelectorAttributes{
			Requirements: []metav1.FieldSelectorRequirement{
				{
					Key:      "metadata.name",
					Operator: metav1.FieldSelectorOpIn,
					Values:   []string{name},
				},
			},
		}
	}
	byohost := func(verb, namespace, name string) authv1.ResourceAttributes {
		return authv1.ResourceAttributes{
			Verb:      verb,
			Group:     byohGroup,
			Resource:  "byohosts",
			Namespace: namespace,
			Name:      name,
		}
	}
	event := func(verb, namespace string) authv1.ResourceAttributes {
		return authv1.ResourceAttributes{
			Verb:      verb,
			Resource:  "events",
			Namespace: namespace,
		}
	}
	status := func(verb, name string) authv1.ResourceAttributes {
		attrs := byohost(verb, tenantA, name)
		attrs.Subresource = "status"

		return attrs
	}
	withSelector := func(attrs authv1.ResourceAttributes, name string) authv1.ResourceAttributes {
		attrs.FieldSelector = selector(name)

		return attrs
	}

	testCases := []struct {
		name    string
		subject subject
		attrs   authv1.ResourceAttributes
		want    bool
	}{
		{
			name:    "host 1 gets its ByoHost",
			subject: host1,
			attrs:   byohost("get", tenantA, ownHost),
			want:    true,
		},
		{
			name:    "host 1 updates its ByoHost",
			subject: host1,
			attrs:   byohost("update", tenantA, ownHost),
			want:    true,
		},
		{
			name:    "host 1 patches its ByoHost",
			subject: host1,
			attrs:   byohost("patch", tenantA, ownHost),
			want:    true,
		},
		{
			name:    "host 1 deletes its ByoHost",
			subject: host1,
			attrs:   byohost("delete", tenantA, ownHost),
			want:    true,
		},
		{
			name:    "host 1 gets its ByoHost status",
			subject: host1,
			attrs:   status("get", ownHost),
			want:    true,
		},
		{
			name:    "host 1 patches its ByoHost status",
			subject: host1,
			attrs:   status("patch", ownHost),
			want:    true,
		},
		{
			name:    "host 1 lists ByoHosts with its name selector",
			subject: host1,
			attrs:   withSelector(byohost("list", tenantA, ownHost), ownHost),
			want:    true,
		},
		{
			name:    "host 1 watches ByoHosts with its name selector",
			subject: host1,
			attrs:   withSelector(byohost("watch", tenantA, ownHost), ownHost),
			want:    true,
		},
		{
			name:    "host 2 gets its ByoHost",
			subject: host2,
			attrs:   byohost("get", tenantA, otherHost),
			want:    true,
		},
		{
			name:    "host 1 gets host 2's ByoHost",
			subject: host1,
			attrs:   byohost("get", tenantA, otherHost),
			want:    false,
		},
		{
			name:    "host 1 patches host 2's ByoHost",
			subject: host1,
			attrs:   byohost("patch", tenantA, otherHost),
			want:    false,
		},
		{
			name:    "host 1 deletes host 2's ByoHost",
			subject: host1,
			attrs:   byohost("delete", tenantA, otherHost),
			want:    false,
		},
		{
			name:    "host 1 patches host 2's ByoHost status",
			subject: host1,
			attrs:   status("patch", otherHost),
			want:    false,
		},
		{
			name:    "host 1 lists ByoHosts with host 2's name selector",
			subject: host1,
			attrs:   withSelector(byohost("list", tenantA, otherHost), otherHost),
			want:    false,
		},
		{
			name:    "host 1 lists ByoHosts without a name selector",
			subject: host1,
			attrs:   byohost("list", tenantA, ""),
			want:    false,
		},
		{
			name:    "host 2 gets host 1's ByoHost",
			subject: host2,
			attrs:   byohost("get", tenantA, ownHost),
			want:    false,
		},
		{
			name:    "host 1 gets its own name in tenant-b",
			subject: host1,
			attrs:   byohost("get", tenantB, ownHost),
			want:    false,
		},
		{
			name:    "host 1 creates a ByoHost in tenant-a",
			subject: host1,
			attrs:   byohost("create", tenantA, ""),
			want:    true,
		},
		{
			name:    "host 1 creates a ByoHost in tenant-b",
			subject: host1,
			attrs:   byohost("create", tenantB, ""),
			want:    false,
		},
		{
			name:    "host 1 creates an Event in tenant-a",
			subject: host1,
			attrs:   event("create", tenantA),
			want:    true,
		},
		{
			name:    "host 1 patches an Event in tenant-a",
			subject: host1,
			attrs:   event("patch", tenantA),
			want:    true,
		},
		{
			name:    "host 1 creates an Event in tenant-b",
			subject: host1,
			attrs:   event("create", tenantB),
			want:    false,
		},
		{
			name:    "host 1 patches an Event in tenant-b",
			subject: host1,
			attrs:   event("patch", tenantB),
			want:    false,
		},
	}

	for _, source := range sources {
		srv := servers[source]
		createHostScopedRBAC(t, srv, host1, host2)

		for _, tc := range testCases {
			t.Run(fmt.Sprintf("%s/%s", source, tc.name), func(t *testing.T) {
				got, err := srv.allowed(t.Context(), tc.subject, &tc.attrs)
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			})
		}

		t.Run(string(source), func(t *testing.T) {
			checkHostInformer(t, srv, host1)
		})
	}
}

// checkHostInformer starts the cache of the agent, scoped to the tenant
// namespace and a ByoHost name selector, as host 1.
func checkHostInformer(t *testing.T, srv *apiServer, host1 subject) {
	t.Helper()

	scheme := runtime.NewScheme()
	err := infrastructurev1beta1.AddToScheme(scheme)
	require.NoError(t, err)

	testCases := []struct {
		name     string
		selector fields.Selector
		wantSync bool
	}{
		{
			name:     "own ByoHost selector",
			selector: fields.SelectorFromSet(fields.Set{"metadata.name": ownHost}),
			wantSync: true,
		},
		{
			name:     "other host's ByoHost selector",
			selector: fields.SelectorFromSet(fields.Set{"metadata.name": otherHost}),
			wantSync: false,
		},
		{
			name:     "no selector",
			selector: fields.Everything(),
			wantSync: false,
		},
	}

	cfg, err := srv.clientConfig(host1)
	require.NoError(t, err)

	for _, tc := range testCases {
		t.Run("informer/"+tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			c, err := cache.New(cfg, cache.Options{
				Scheme:            scheme,
				DefaultNamespaces: map[string]cache.Config{tenantA: {}},
				ByObject: map[client.Object]cache.ByObject{
					&infrastructurev1beta1.ByoHost{}: {Field: tc.selector},
				},
			})
			require.NoError(t, err)

			_, err = c.GetInformer(ctx, &infrastructurev1beta1.ByoHost{})
			require.NoError(t, err)

			go func() { _ = c.Start(ctx) }()

			assert.Equal(t, tc.wantSync, c.WaitForCacheSync(ctx))
		})
	}
}

// managerIdentity finds the ServiceAccount that the shipped manager
// ClusterRole is bound to, and returns its ClusterRole name and the identity
// its token authenticates as.
func managerIdentity(t *testing.T, admin kubernetes.Interface) (string, subject) {
	t.Helper()

	roles, err := admin.RbacV1().ClusterRoles().List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)

	roleName := ""
	for i := range roles.Items {
		role := &roles.Items[i]
		managesRoles := false
		managesByoHosts := false
		for _, rule := range role.Rules {
			managesRoles = managesRoles || (slices.Contains(rule.APIGroups, rbacAPIGroup) && slices.Contains(rule.Resources, "roles"))
			managesByoHosts = managesByoHosts || slices.Contains(rule.Resources, "byohosts")
		}
		if managesRoles && managesByoHosts {
			roleName = role.Name
		}
	}
	require.NotEmpty(t, roleName, "no shipped ClusterRole grants roles and byohosts")

	bindings, err := admin.RbacV1().ClusterRoleBindings().List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)

	for i := range bindings.Items {
		binding := &bindings.Items[i]
		if binding.RoleRef.Name != roleName {
			continue
		}
		for _, bound := range binding.Subjects {
			if bound.Kind == rbacv1.ServiceAccountKind {
				return roleName, subject{
					user:   fmt.Sprintf("system:serviceaccount:%s:%s", bound.Namespace, bound.Name),
					groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + bound.Namespace, authenticatedGroup},
				}
			}
		}
	}
	require.FailNow(t, "no ServiceAccount is bound to the manager ClusterRole")

	return "", subject{}
}

// certificateRequestPEM returns a PEM certificate request for commonName with
// the organizations of a host in tenant.
func certificateRequestPEM(t *testing.T, commonName, tenant string) []byte {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: commonName, Organization: identity.Organization(tenant)},
	}, key)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

// hostOnboarding is one host that asks for a certificate.
type hostOnboarding struct {
	host    identity.HostIdentity
	tokenID string
	csrName string
}

// startOnboarding creates the BootstrapKubeconfig that issued the token of
// onboarding, and, as that token, the CSR of the host.
func startOnboarding(t *testing.T, srv *apiServer, adminClient client.Client, onboarding *hostOnboarding) {
	t.Helper()

	bkc := &infrastructurev1beta1.BootstrapKubeconfig{
		ObjectMeta: metav1.ObjectMeta{Name: onboarding.host.ByoHostName(), Namespace: onboarding.host.TenantNamespace},
		Spec:       infrastructurev1beta1.BootstrapKubeconfigSpec{HostName: onboarding.host.NormalizedHostName},
	}
	err := adminClient.Create(t.Context(), bkc)
	require.NoError(t, err)

	bkc.Status.TokenID = onboarding.tokenID
	err = adminClient.Status().Update(t.Context(), bkc)
	require.NoError(t, err)

	bootstrap := bootstrapSubject
	bootstrap.user = "system:bootstrap:" + onboarding.tokenID
	cfg, err := srv.clientConfig(bootstrap)
	require.NoError(t, err)
	bootstrapKube, err := kubernetes.NewForConfig(cfg)
	require.NoError(t, err)

	csr := &certv1.CertificateSigningRequest{
		ObjectMeta: metav1.ObjectMeta{Name: onboarding.csrName},
		Spec: certv1.CertificateSigningRequestSpec{
			Request:           certificateRequestPEM(t, onboarding.host.String(), onboarding.host.TenantNamespace),
			SignerName:        certv1.KubeAPIServerClientSignerName,
			Usages:            []certv1.KeyUsage{certv1.UsageClientAuth},
			ExpirationSeconds: ptr.To(int32(maxLifetime)),
		},
	}
	_, err = bootstrapKube.CertificatesV1().CertificateSigningRequests().Create(t.Context(), csr, metav1.CreateOptions{})
	require.NoError(t, err)
}

// reconcileAsManager runs the approver for the CSR named csrName with every
// client authenticated as the manager ServiceAccount.
func reconcileAsManager(ctx context.Context, srv *apiServer, scheme *runtime.Scheme, manager subject, csrName string) error {
	cfg, err := srv.clientConfig(manager)
	if err != nil {
		return err
	}

	direct, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return err
	}

	// The manager reads BootstrapKubeconfigs by token id through a cache index.
	// A direct client has no index, so the list is filtered here instead.
	managerClient := interceptor.NewClient(direct, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			bkcs, ok := list.(*infrastructurev1beta1.BootstrapKubeconfigList)
			listOpts := &client.ListOptions{}
			listOpts.ApplyOptions(opts)
			if !ok || listOpts.FieldSelector == nil {
				return c.List(ctx, list, opts...)
			}

			listErr := c.List(ctx, bkcs, client.InNamespace(listOpts.Namespace))
			if listErr != nil {
				return listErr
			}
			tokenID := listOpts.FieldSelector.Requirements()[0].Value
			bkcs.Items = slices.DeleteFunc(bkcs.Items, func(bkc infrastructurev1beta1.BootstrapKubeconfig) bool {
				return bkc.Status.TokenID != tokenID
			})

			return nil
		},
	})

	managerKube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}

	reconciler := &controllers.ByoAdmissionReconciler{
		ClientSet:                     managerKube,
		Client:                        managerClient,
		APIReader:                     managerClient,
		MaxCertificateLifetimeSeconds: maxLifetime,
	}
	_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: csrName}})

	return err
}

// TestRBAC_ManagerCreatesHostRBAC runs the approver as the manager
// ServiceAccount against the shipped manager RBAC. A fake client or an admin
// client cannot show whether the API server lets the manager create the host
// Role, because it checks that the manager holds every right the Role grants.
func TestRBAC_ManagerCreatesHostRBAC(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, infrastructurev1beta1.AddToScheme(scheme))

	for _, source := range sources {
		t.Run(string(source), func(t *testing.T) {
			srv, err := startAPIServer(t.Context(), source)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, srv.stop()) })

			admin, err := kubernetes.NewForConfig(srv.adminConfig())
			require.NoError(t, err)
			adminClient, err := client.New(srv.adminConfig(), client.Options{Scheme: scheme})
			require.NoError(t, err)

			clusterRoleName, manager := managerIdentity(t, admin)
			createRoles := &authv1.ResourceAttributes{
				Verb:      "create",
				Group:     rbacAPIGroup,
				Resource:  "roles",
				Namespace: tenantA,
			}
			requireAllowedEventually(t, srv, manager, createRoles, true)

			host1 := identity.HostIdentity{
				TenantNamespace:    tenantA,
				NormalizedHostName: "h1",
				Suffix:             "abc12",
			}
			startOnboarding(t, srv, adminClient, &hostOnboarding{
				host:    host1,
				tokenID: "abcdef",
				csrName: "byoh-csr-h1",
			})

			err = reconcileAsManager(t.Context(), srv, scheme, manager, "byoh-csr-h1")
			require.NoError(t, err)

			csr, err := admin.CertificatesV1().CertificateSigningRequests().Get(t.Context(), "byoh-csr-h1", metav1.GetOptions{})
			require.NoError(t, err)
			require.Len(t, csr.Status.Conditions, 1)
			assert.Equal(t, certv1.CertificateApproved, csr.Status.Conditions[0].Type)

			_, err = admin.RbacV1().Roles(tenantA).Get(t.Context(), "byoh-host-h1-abc12", metav1.GetOptions{})
			require.NoError(t, err)
			_, err = admin.RbacV1().RoleBindings(tenantA).Get(t.Context(), "byoh-host-h1-abc12", metav1.GetOptions{})
			require.NoError(t, err)

			hostSub := tenantGroupSubject(host1.String())
			ownGet := &authv1.ResourceAttributes{
				Verb:      "get",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: tenantA,
				Name:      ownHost,
			}
			requireAllowedEventually(t, srv, hostSub, ownGet, true)

			otherGet := &authv1.ResourceAttributes{
				Verb:      "get",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: tenantA,
				Name:      otherHost,
			}
			got, err := srv.allowed(t.Context(), hostSub, otherGet)
			require.NoError(t, err)
			assert.False(t, got)

			// Take delete on ByoHosts away from the manager. The Role grants it,
			// so the API server must now refuse the Role as an escalation.
			clusterRole, err := admin.RbacV1().ClusterRoles().Get(t.Context(), clusterRoleName, metav1.GetOptions{})
			require.NoError(t, err)
			for i := range clusterRole.Rules {
				if slices.Contains(clusterRole.Rules[i].Resources, "byohosts") {
					clusterRole.Rules[i].Verbs = slices.DeleteFunc(clusterRole.Rules[i].Verbs, func(verb string) bool { return verb == "delete" })
				}
			}
			_, err = admin.RbacV1().ClusterRoles().Update(t.Context(), clusterRole, metav1.UpdateOptions{})
			require.NoError(t, err)

			deleteByoHost := &authv1.ResourceAttributes{
				Verb:      "delete",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: tenantA,
			}
			requireAllowedEventually(t, srv, manager, deleteByoHost, false)

			host3 := identity.HostIdentity{
				TenantNamespace:    tenantA,
				NormalizedHostName: "h3",
				Suffix:             "qrs45",
			}
			startOnboarding(t, srv, adminClient, &hostOnboarding{
				host:    host3,
				tokenID: "ghijkl",
				csrName: "byoh-csr-h3",
			})

			err = reconcileAsManager(t.Context(), srv, scheme, manager, "byoh-csr-h3")
			require.Error(t, err)
			assert.True(t, apierrors.IsForbidden(err), "want a forbidden error, got %v", err)

			csr, err = admin.CertificatesV1().CertificateSigningRequests().Get(t.Context(), "byoh-csr-h3", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Empty(t, csr.Status.Conditions)
		})
	}
}

// TestRBAC_ManagerGrantsHostSecrets updates the host Role as the manager
// ServiceAccount against the shipped manager RBAC. The API server accepts the
// Secret rule only while the manager itself holds get on Secrets.
func TestRBAC_ManagerGrantsHostSecrets(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, infrastructurev1beta1.AddToScheme(scheme))

	for _, source := range sources {
		t.Run(string(source), func(t *testing.T) {
			srv, err := startAPIServer(t.Context(), source)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, srv.stop()) })

			admin, err := kubernetes.NewForConfig(srv.adminConfig())
			require.NoError(t, err)
			adminClient, err := client.New(srv.adminConfig(), client.Options{Scheme: scheme})
			require.NoError(t, err)

			clusterRoleName, manager := managerIdentity(t, admin)
			updateRoles := &authv1.ResourceAttributes{
				Verb:      "update",
				Group:     rbacAPIGroup,
				Resource:  "roles",
				Namespace: tenantA,
			}
			requireAllowedEventually(t, srv, manager, updateRoles, true)

			host1 := identity.HostIdentity{
				TenantNamespace:    tenantA,
				NormalizedHostName: "h1",
				Suffix:             "abc12",
			}
			startOnboarding(t, srv, adminClient, &hostOnboarding{
				host:    host1,
				tokenID: "abcdef",
				csrName: "byoh-csr-h1",
			})
			err = reconcileAsManager(t.Context(), srv, scheme, manager, "byoh-csr-h1")
			require.NoError(t, err)

			managerCfg, err := srv.clientConfig(manager)
			require.NoError(t, err)
			managerKube, err := kubernetes.NewForConfig(managerCfg)
			require.NoError(t, err)

			setSecrets := func(names []string) error {
				role, getErr := managerKube.RbacV1().Roles(tenantA).Get(t.Context(), "byoh-host-h1-abc12", metav1.GetOptions{})
				require.NoError(t, getErr)
				role.Rules = controllers.HostSecretRules(role.Rules, names)
				_, updateErr := managerKube.RbacV1().Roles(tenantA).Update(t.Context(), role, metav1.UpdateOptions{})

				return updateErr
			}

			err = setSecrets([]string{"m1-bootstrap", "byoh-install-m1", "byoh-uninstall-m1"})
			require.NoError(t, err)

			hostSub := tenantGroupSubject(host1.String())
			getBootstrap := &authv1.ResourceAttributes{
				Verb:      "get",
				Resource:  "secrets",
				Namespace: tenantA,
				Name:      "m1-bootstrap",
			}
			requireAllowedEventually(t, srv, hostSub, getBootstrap, true)

			// Take get on Secrets away from the manager. The rule grants it, so
			// the API server must now refuse the new names as an escalation.
			clusterRole, err := admin.RbacV1().ClusterRoles().Get(t.Context(), clusterRoleName, metav1.GetOptions{})
			require.NoError(t, err)
			for i := range clusterRole.Rules {
				if slices.Contains(clusterRole.Rules[i].Resources, "secrets") {
					clusterRole.Rules[i].Verbs = slices.DeleteFunc(clusterRole.Rules[i].Verbs, func(verb string) bool { return verb == "get" })
				}
			}
			_, err = admin.RbacV1().ClusterRoles().Update(t.Context(), clusterRole, metav1.UpdateOptions{})
			require.NoError(t, err)

			getSecrets := &authv1.ResourceAttributes{
				Verb:      "get",
				Resource:  "secrets",
				Namespace: tenantA,
			}
			requireAllowedEventually(t, srv, manager, getSecrets, false)

			err = setSecrets([]string{"m2-bootstrap"})
			require.Error(t, err)
			assert.True(t, apierrors.IsForbidden(err), "want a forbidden error, got %v", err)
		})
	}
}

// setHostSecretNames sets the Secret rule of the host-scoped Role of h1-abc12 to
// names, through the builder the manager uses, and creates the Role first when
// no other test has. It returns once the authorizer reflects the change: the
// host may get sentinel exactly when wantSentinel says so.
func setHostSecretNames(t *testing.T, srv *apiServer, host1 subject, names []string, sentinel string, wantSentinel bool) {
	t.Helper()

	admin, err := kubernetes.NewForConfig(srv.adminConfig())
	require.NoError(t, err)

	roles := admin.RbacV1().Roles(tenantA)
	role, err := roles.Get(t.Context(), "byoh-host-"+ownHost, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		hostIdentity := identity.HostIdentity{
			TenantNamespace:    tenantA,
			NormalizedHostName: "h1",
			Suffix:             "abc12",
		}
		newRole, binding := controllers.HostScopedRBAC(hostIdentity)
		require.NoError(t, srv.createRBAC(t.Context(), newRole, binding))
		role, err = roles.Get(t.Context(), newRole.Name, metav1.GetOptions{})
	}
	require.NoError(t, err)

	role.Rules = controllers.HostSecretRules(role.Rules, names)
	_, err = roles.Update(t.Context(), role, metav1.UpdateOptions{})
	require.NoError(t, err)

	attrs := &authv1.ResourceAttributes{
		Verb:      "get",
		Resource:  "secrets",
		Namespace: tenantA,
		Name:      sentinel,
	}
	requireAllowedEventually(t, srv, host1, attrs, wantSentinel, "authorizer did not reflect the Secret rule")
}

// TestRBAC_HostSecrets checks the Secrets a host may read once the manager sets
// the Secret rule of its Role to the Secrets of its binding.
func TestRBAC_HostSecrets(t *testing.T) {
	host1 := tenantGroupSubject("byoh:host:tenant-a:h1-abc12")
	secret := func(verb, namespace, name string) authv1.ResourceAttributes {
		return authv1.ResourceAttributes{
			Verb:      verb,
			Resource:  "secrets",
			Namespace: namespace,
			Name:      name,
		}
	}
	ownByoHost := authv1.ResourceAttributes{
		Verb:      "get",
		Group:     byohGroup,
		Resource:  "byohosts",
		Namespace: tenantA,
		Name:      ownHost,
	}

	type row struct {
		name  string
		attrs authv1.ResourceAttributes
		want  bool
	}
	bound := []row{
		{
			name:  "gets the bootstrap Secret",
			attrs: secret("get", tenantA, "m1-bootstrap"),
			want:  true,
		},
		{
			name:  "gets the installation Secret",
			attrs: secret("get", tenantA, "byoh-install-m1"),
			want:  true,
		},
		{
			name:  "gets the uninstallation Secret",
			attrs: secret("get", tenantA, "byoh-uninstall-m1"),
			want:  true,
		},
		{
			name:  "still gets its ByoHost",
			attrs: ownByoHost,
			want:  true,
		},
		{
			name:  "does not get byoh-token",
			attrs: secret("get", tenantA, "byoh-token"),
			want:  false,
		},
		{
			name:  "does not get a credential Secret",
			attrs: secret("get", tenantA, "h1-abc12-cred"),
			want:  false,
		},
		{
			name:  "does not get byoh-bootstrap-kc",
			attrs: secret("get", tenantA, "byoh-bootstrap-kc"),
			want:  false,
		},
		{
			name:  "does not get the Secrets of host 2",
			attrs: secret("get", tenantA, "m2-bootstrap"),
			want:  false,
		},
		{
			name:  "does not get host 2's installation Secret",
			attrs: secret("get", tenantA, "byoh-install-m2"),
			want:  false,
		},
		{
			name:  "does not get host 2's uninstallation Secret",
			attrs: secret("get", tenantA, "byoh-uninstall-m2"),
			want:  false,
		},
		{
			name:  "does not get its Secret name in tenant-b",
			attrs: secret("get", tenantB, "m1-bootstrap"),
			want:  false,
		},
		{
			name:  "does not list Secrets in tenant-a",
			attrs: secret("list", tenantA, ""),
			want:  false,
		},
		{
			name:  "does not watch Secrets in tenant-a",
			attrs: secret("watch", tenantA, ""),
			want:  false,
		},
		{
			name:  "does not list Secrets in tenant-b",
			attrs: secret("list", tenantB, ""),
			want:  false,
		},
		{
			name:  "does not list Secrets in kube-system",
			attrs: secret("list", "kube-system", ""),
			want:  false,
		},
		{
			name:  "does not list Secrets in the manager namespace",
			attrs: secret("list", "byoh-system", ""),
			want:  false,
		},
		{
			name:  "does not update its bootstrap Secret",
			attrs: secret("update", tenantA, "m1-bootstrap"),
			want:  false,
		},
	}
	released := []row{
		{
			name:  "released host does not get the bootstrap Secret",
			attrs: secret("get", tenantA, "m1-bootstrap"),
			want:  false,
		},
		{
			name:  "released host does not get the installation Secret",
			attrs: secret("get", tenantA, "byoh-install-m1"),
			want:  false,
		},
		{
			name:  "released host does not get the uninstallation Secret",
			attrs: secret("get", tenantA, "byoh-uninstall-m1"),
			want:  false,
		},
		{
			name:  "released host still gets its ByoHost",
			attrs: ownByoHost,
			want:  true,
		},
	}
	rebound := []row{
		{
			name:  "second machine: gets the new bootstrap Secret",
			attrs: secret("get", tenantA, "m3-bootstrap"),
			want:  true,
		},
		{
			name:  "second machine: gets the new installation Secret",
			attrs: secret("get", tenantA, "byoh-install-m3"),
			want:  true,
		},
		{
			name:  "second machine: gets the new uninstallation Secret",
			attrs: secret("get", tenantA, "byoh-uninstall-m3"),
			want:  true,
		},
		{
			name:  "second machine: does not get the old bootstrap Secret",
			attrs: secret("get", tenantA, "m1-bootstrap"),
			want:  false,
		},
		{
			name:  "second machine: does not get the old installation Secret",
			attrs: secret("get", tenantA, "byoh-install-m1"),
			want:  false,
		},
		{
			name:  "second machine: does not get the old uninstallation Secret",
			attrs: secret("get", tenantA, "byoh-uninstall-m1"),
			want:  false,
		},
	}

	phases := []struct {
		name     string
		names    []string
		sentinel string
		want     bool
		rows     []row
	}{
		{
			name:     "bound",
			names:    []string{"m1-bootstrap", "byoh-install-m1", "byoh-uninstall-m1"},
			sentinel: "m1-bootstrap",
			want:     true,
			rows:     bound,
		},
		{
			name:     "released",
			names:    nil,
			sentinel: "m1-bootstrap",
			want:     false,
			rows:     released,
		},
		{
			name:     "rebound",
			names:    []string{"m3-bootstrap", "byoh-install-m3", "byoh-uninstall-m3"},
			sentinel: "m3-bootstrap",
			want:     true,
			rows:     rebound,
		},
	}

	for _, source := range sources {
		srv := servers[source]
		for _, phase := range phases {
			setHostSecretNames(t, srv, host1, phase.names, phase.sentinel, phase.want)

			for _, tc := range phase.rows {
				t.Run(fmt.Sprintf("%s/%s/%s", source, phase.name, tc.name), func(t *testing.T) {
					got, err := srv.allowed(t.Context(), host1, &tc.attrs)
					require.NoError(t, err)
					assert.Equal(t, tc.want, got)
				})
			}
		}
	}
}

// requireAllowedEventually waits until srv reports want for subject and attrs. The
// authorizer reads RBAC objects from a cache, so a new or changed object takes a
// moment to show up.
func requireAllowedEventually(t *testing.T, srv *apiServer, subject subject, attrs *authv1.ResourceAttributes, want bool, msgAndArgs ...any) {
	t.Helper()

	require.Eventually(t, func() bool {
		got, err := srv.allowed(t.Context(), subject, attrs)
		return err == nil && got == want
	}, 10*time.Second, 100*time.Millisecond, msgAndArgs...)
}

// managerAccessCase is one access review of the manager ServiceAccount.
type managerAccessCase struct {
	name      string
	attrs     authv1.ResourceAttributes
	wantAllow bool
}

// assertManagerAccess runs every case as the manager ServiceAccount against
// the shipped manager RBAC of each source. The authorizer reads informer
// caches, so the first allowed case is polled until the shipped rules are
// visible. Denied cases are checked once afterwards.
func assertManagerAccess(t *testing.T, cases []managerAccessCase) {
	t.Helper()

	for _, source := range sources {
		t.Run(string(source), func(t *testing.T) {
			srv, err := startAPIServer(t.Context(), source)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, srv.stop()) })

			admin, err := kubernetes.NewForConfig(srv.adminConfig())
			require.NoError(t, err)
			_, manager := managerIdentity(t, admin)

			for i := range cases {
				tc := &cases[i]
				t.Run(tc.name, func(t *testing.T) {
					if tc.wantAllow {
						requireAllowedEventually(t, srv, manager, &tc.attrs, true)

						return
					}

					got, reviewErr := srv.allowed(t.Context(), manager, &tc.attrs)
					require.NoError(t, reviewErr)
					assert.False(t, got)
				})
			}
		})
	}
}

// TestRBAC_ManagerNamespaces checks that the manager can read a Namespace and
// nothing more. Denied cases run after the allowed one in each source, so a
// denial is not an artifact of a cache that has not synced.
func TestRBAC_ManagerNamespaces(t *testing.T) {
	namespaces := func(verb string) authv1.ResourceAttributes {
		return authv1.ResourceAttributes{Verb: verb, Resource: "namespaces"}
	}

	assertManagerAccess(t, []managerAccessCase{
		{
			name:      "get namespaces",
			attrs:     namespaces("get"),
			wantAllow: true,
		},
		{
			name:      "list namespaces",
			attrs:     namespaces("list"),
			wantAllow: false,
		},
		{
			name:      "watch namespaces",
			attrs:     namespaces("watch"),
			wantAllow: false,
		},
		{
			name:      "update namespaces",
			attrs:     namespaces("update"),
			wantAllow: false,
		},
		{
			name:      "delete namespaces",
			attrs:     namespaces("delete"),
			wantAllow: false,
		},
	})
}

// TestRBAC_ManagerApproveSigner checks that the manager may approve only the
// kube-apiserver-client signer. Approving a CSR of another signer is refused
// by the API server with Forbidden, so the approver must not touch those.
func TestRBAC_ManagerApproveSigner(t *testing.T) {
	approve := func(signer string) authv1.ResourceAttributes {
		return authv1.ResourceAttributes{
			Verb:     "approve",
			Group:    "certificates.k8s.io",
			Resource: "signers",
			Name:     signer,
		}
	}

	assertManagerAccess(t, []managerAccessCase{
		{
			name:      "approve kube-apiserver-client",
			attrs:     approve("kubernetes.io/kube-apiserver-client"),
			wantAllow: true,
		},
		{
			name:      "approve kube-apiserver-client-kubelet",
			attrs:     approve("kubernetes.io/kube-apiserver-client-kubelet"),
			wantAllow: false,
		},
	})
}
