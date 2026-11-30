// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package rbacharness_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
	"github.com/platform9/cluster-api-provider-bringyourownhost/test/rbacharness"
)

// reissuerRoleNames is the name of the identity reissuer ClusterRole in each
// source. The chart adds the byoh- prefix that kustomize adds on deploy.
var reissuerRoleNames = map[rbacharness.Source]string{
	rbacharness.SourceKustomize: "identity-reissuer",
	rbacharness.SourceHelm:      "byoh-identity-reissuer",
}

const reissuePermittedUser = "tenant-a-user"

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
			namespace: rbacharness.TenantA,
			wantAllow: true,
		},
		{
			name:      "user bound to the reissuer role in another namespace",
			user:      reissuePermittedUser,
			groups:    []string{"system:authenticated"},
			namespace: rbacharness.TenantB,
			wantAllow: false,
		},
		{
			name:      "user without the reissuer role",
			user:      "tenant-a-writer",
			groups:    []string{"system:authenticated"},
			namespace: rbacharness.TenantA,
			wantAllow: false,
		},
		{
			name:      "bootstrap token",
			user:      rbacharness.BootstrapSubject().User,
			groups:    rbacharness.BootstrapSubject().Groups,
			namespace: rbacharness.TenantA,
			wantAllow: false,
		},
		{
			name:      "host certificate",
			user:      rbacharness.HostSubject().User,
			groups:    rbacharness.HostSubject().Groups,
			namespace: rbacharness.TenantA,
			wantAllow: false,
		},
	}

	for _, source := range rbacharness.Sources() {
		h := harnesses[source]
		clients, err := kubernetes.NewForConfig(h.AdminConfig())
		require.NoError(t, err)

		binding := &rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "reissuer",
				Namespace: rbacharness.TenantA,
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
				Kind:     "ClusterRole",
				Name:     reissuerRoleNames[source],
			},
		}
		_, err = clients.RbacV1().RoleBindings(rbacharness.TenantA).Create(t.Context(), binding, metav1.CreateOptions{})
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
			return stamp(reissuePermittedUser, []string{"system:authenticated"}, rbacharness.TenantA) == nil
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
	for _, source := range rbacharness.Sources() {
		t.Run(string(source), func(t *testing.T) {
			h := harnesses[source]
			clients, err := kubernetes.NewForConfig(h.AdminConfig())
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
