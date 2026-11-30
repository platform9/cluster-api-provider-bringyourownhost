// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1

import (
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestBootstrapKubeconfig_ValidateOptionalAPIServerAndCA(t *testing.T) {
	apiServerPath := field.NewPath("spec").Child("apiserver")
	caDataPath := field.NewPath("spec").Child("caData")
	notPEMCAData := base64.StdEncoding.EncodeToString([]byte("not-a-pem-block"))

	testCases := []struct {
		name      string
		update    bool
		apiServer string
		caData    string
		wantErr   error
	}{
		{
			name:      "create with empty apiserver and CA is admitted",
			update:    false,
			apiServer: "",
			caData:    "",
			wantErr:   nil,
		},
		{
			name:      "create with a valid apiserver and CA is admitted",
			update:    false,
			apiServer: "https://abc.com:1234",
			caData:    testCADataValid,
			wantErr:   nil,
		},
		{
			name:      "create with a malformed apiserver URL is rejected",
			update:    false,
			apiServer: "htt p://test.com",
			caData:    "",
			wantErr:   field.Invalid(apiServerPath, "htt p://test.com", "APIServer URL is not valid"),
		},
		{
			name:      "create with an apiserver that has no port is rejected",
			update:    false,
			apiServer: "https://test.com",
			caData:    "",
			wantErr:   field.Invalid(apiServerPath, "https://test.com", "APIServer is not of the format https://hostname:port"),
		},
		{
			name:      "create with CA data that is not base64 is rejected",
			update:    false,
			apiServer: "https://abc.com:1234",
			caData:    "test-ca-data",
			wantErr:   field.Invalid(caDataPath, "test-ca-data", "cannot base64 decode CertificateAuthorityData"),
		},
		{
			name:      "create with CA data that is not PEM is rejected",
			update:    false,
			apiServer: "https://abc.com:1234",
			caData:    notPEMCAData,
			wantErr:   field.Invalid(caDataPath, notPEMCAData, "CertificateAuthorityData is not PEM encoded"),
		},
		{
			name:      "update with empty apiserver and CA is admitted",
			update:    true,
			apiServer: "",
			caData:    "",
			wantErr:   nil,
		},
		{
			name:      "update with a malformed apiserver URL is rejected",
			update:    true,
			apiServer: "htt p://test.com",
			caData:    "",
			wantErr:   field.Invalid(apiServerPath, "htt p://test.com", "APIServer URL is not valid"),
		},
		{
			name:      "update with CA data that is not PEM is rejected",
			update:    true,
			apiServer: "https://abc.com:1234",
			caData:    notPEMCAData,
			wantErr:   field.Invalid(caDataPath, notPEMCAData, "CertificateAuthorityData is not PEM encoded"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			obj := &BootstrapKubeconfig{
				Spec: BootstrapKubeconfigSpec{
					APIServer:                tc.apiServer,
					CertificateAuthorityData: tc.caData,
					HostName:                 testHostName,
				},
			}

			var err error
			if tc.update {
				ctx := admission.NewContextWithRequest(t.Context(), admission.Request{})
				_, err = obj.ValidateUpdate(ctx, &BootstrapKubeconfig{}, obj)
			} else {
				_, err = obj.ValidateCreate(t.Context(), obj)
			}

			assert.Equal(t, tc.wantErr, err)
		})
	}
}

func TestBootstrapKubeconfig_ValidateCreateHostName(t *testing.T) {
	hostNamePath := field.NewPath("spec").Child("hostName")

	testCases := []struct {
		name     string
		hostName string
		wantErr  error
	}{
		{
			name:     "normalized host name is admitted",
			hostName: "example-worker-1",
			wantErr:  nil,
		},
		{
			name:     "unnormalized host name is rejected",
			hostName: "Example_Worker_1",
			wantErr:  field.Invalid(hostNamePath, "Example_Worker_1", `host name is not normalized, use "example-worker-1"`),
		},
		{
			name:     "trailing dot is rejected",
			hostName: "example-worker-1.",
			wantErr:  field.Invalid(hostNamePath, "example-worker-1.", `host name is not normalized, use "example-worker-1"`),
		},
		{
			name:     "empty host name is rejected",
			hostName: "",
			wantErr:  field.Invalid(hostNamePath, "", "hostName field cannot be empty"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			obj := &BootstrapKubeconfig{Spec: BootstrapKubeconfigSpec{HostName: tc.hostName}}

			_, err := obj.ValidateCreate(t.Context(), obj)

			assert.Equal(t, tc.wantErr, err)
		})
	}
}

// The token lifetime bounds how long a leaked bootstrap token can be used, so a
// change to it has to be a deliberate edit of this test.
func TestDefaultTokenExpiry(t *testing.T) {
	assert.Equal(t, 30*time.Minute, DefaultTokenExpiry)
}

// statusSubResource is the subresource name of a status write in an admission
// request.
const statusSubResource = "status"

func TestManagerServiceAccounts(t *testing.T) {
	testCases := []struct {
		name         string
		podNamespace string
		want         map[string]struct{}
	}{
		{
			name:         "POD_NAMESPACE unset",
			podNamespace: "",
			want: map[string]struct{}{
				kaapiManagerServiceAccount:      {},
				byohSystemManagerServiceAccount: {},
			},
		},
		{
			name:         "POD_NAMESPACE set",
			podNamespace: "pcd",
			want: map[string]struct{}{
				kaapiManagerServiceAccount:                          {},
				byohSystemManagerServiceAccount:                     {},
				"system:serviceaccount:pcd:byoh-controller-manager": {},
			},
		},
		{
			name:         "POD_NAMESPACE equals a fixed namespace",
			podNamespace: "byoh-system",
			want: map[string]struct{}{
				kaapiManagerServiceAccount:      {},
				byohSystemManagerServiceAccount: {},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(podNamespaceEnv, tc.podNamespace)

			got := managerServiceAccounts()

			assert.Equal(t, tc.want, got)
		})
	}
}

func TestBootstrapKubeconfig_ValidateUpdate_statusWrites(t *testing.T) {
	const podNamespaceAccount = "system:serviceaccount:pcd:byoh-controller-manager"

	testCases := []struct {
		name         string
		podNamespace string
		subResource  string
		userName     string
		groups       []string
		wantErr      bool
	}{
		{
			name:         "manager from POD_NAMESPACE",
			podNamespace: "pcd",
			subResource:  statusSubResource,
			userName:     podNamespaceAccount,
		},
		{
			name:         "fixed manager with POD_NAMESPACE set",
			podNamespace: "pcd",
			subResource:  statusSubResource,
			userName:     kaapiManagerServiceAccount,
		},
		{
			name:        "fixed manager with POD_NAMESPACE unset",
			subResource: statusSubResource,
			userName:    byohSystemManagerServiceAccount,
		},
		{
			name:        "manager named after a namespace when POD_NAMESPACE is unset",
			subResource: statusSubResource,
			userName:    podNamespaceAccount,
			wantErr:     true,
		},
		{
			name:        "member of system:masters",
			subResource: statusSubResource,
			userName:    "kubernetes-admin",
			groups:      []string{"system:masters"},
		},
		{
			name:         "other user",
			podNamespace: "pcd",
			subResource:  statusSubResource,
			userName:     "du:alice@example.com",
			groups:       []string{"tenant-users"},
			wantErr:      true,
		},
		{
			name:        "other user writing the object itself",
			subResource: "",
			userName:    "du:alice@example.com",
			groups:      []string{"tenant-users"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(podNamespaceEnv, tc.podNamespace)

			bootstrapKubeconfig := &BootstrapKubeconfig{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "worker-1",
					Namespace: "tenant-a",
				},
				Spec: BootstrapKubeconfigSpec{
					HostName: "worker-1",
				},
			}
			ctx := admission.NewContextWithRequest(t.Context(), admission.Request{
				AdmissionRequest: admissionv1.AdmissionRequest{
					SubResource: tc.subResource,
					UserInfo: authenticationv1.UserInfo{
						Username: tc.userName,
						Groups:   tc.groups,
					},
				},
			})
			validator := &BootstrapKubeconfig{}

			_, err := validator.ValidateUpdate(ctx, bootstrapKubeconfig, bootstrapKubeconfig)

			if tc.wantErr {
				require.Error(t, err)
				require.ErrorIs(t, err, errStatusWriteDenied)

				return
			}
			require.NoError(t, err)
		})
	}
}

// TestBootstrapKubeconfigWebhook_statusWrites sends status writes through a
// real API server. RBAC lets the tenant group write the status, so only the
// webhook can deny it.
func TestBootstrapKubeconfigWebhook_statusWrites(t *testing.T) {
	testEnv, testScheme := startByoHostWebhookEnv(t)

	managerClient := newWebhookUserClient(t, testEnv, testScheme, kaapiManagerServiceAccount)
	bootstrapKubeconfig := &BootstrapKubeconfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "worker-1",
			Namespace: statusTenant,
		},
		Spec: BootstrapKubeconfigSpec{
			HostName: "worker-1",
		},
	}
	err := managerClient.Create(t.Context(), bootstrapKubeconfig)
	require.NoError(t, err)

	const tenantGroup = "tenant-users"
	clusterRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant-bootstrapkubeconfig-writer"},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{GroupVersion.Group},
				Resources: []string{bootstrapKubeconfigsResource, bootstrapKubeconfigsResource + "/" + statusSubResource},
				Verbs:     []string{"get", "update"},
			},
		},
	}
	err = managerClient.Create(t.Context(), clusterRole)
	require.NoError(t, err)
	clusterRoleBinding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant-bootstrapkubeconfig-writer"},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     clusterRole.Name,
		},
		Subjects: []rbacv1.Subject{
			{
				APIGroup: "rbac.authorization.k8s.io",
				Kind:     "Group",
				Name:     tenantGroup,
			},
		},
	}
	err = managerClient.Create(t.Context(), clusterRoleBinding)
	require.NoError(t, err)

	testCases := []struct {
		name      string
		userName  string
		groups    []string
		wantAllow bool
	}{
		{
			name:      "fixed-namespace manager",
			userName:  kaapiManagerServiceAccount,
			groups:    []string{tenantGroup},
			wantAllow: true,
		},
		{
			name:      "byoh-system manager",
			userName:  byohSystemManagerServiceAccount,
			groups:    []string{tenantGroup},
			wantAllow: true,
		},
		{
			name:      "cluster admin",
			userName:  "kubernetes-admin",
			groups:    []string{"system:masters"},
			wantAllow: true,
		},
		{
			name:      "tenant user",
			userName:  "du:alice@example.com",
			groups:    []string{tenantGroup},
			wantAllow: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			userClient := newWebhookUserClientInGroups(t, testEnv, testScheme, tc.userName, tc.groups)

			current := &BootstrapKubeconfig{}
			err := userClient.Get(t.Context(), client.ObjectKeyFromObject(bootstrapKubeconfig), current)
			require.NoError(t, err)
			current.Status.TokenID = "abcdef"
			err = userClient.Status().Update(t.Context(), current)

			if tc.wantAllow {
				require.NoError(t, err)

				return
			}
			require.Error(t, err)
			assert.True(t, apierrors.IsForbidden(err), "want a forbidden error, got %v", err)
		})
	}

	t.Run("tenant user updates the object itself", func(t *testing.T) {
		userClient := newWebhookUserClientInGroups(t, testEnv, testScheme, "du:alice@example.com", []string{tenantGroup})

		current := &BootstrapKubeconfig{}
		err := userClient.Get(t.Context(), client.ObjectKeyFromObject(bootstrapKubeconfig), current)
		require.NoError(t, err)
		current.Labels = map[string]string{"team": "a"}
		err = userClient.Update(t.Context(), current)
		require.NoError(t, err)
	})
}

// bootstrapKubeconfigsResource is the resource name RBAC rules use for
// BootstrapKubeconfigs.
const bootstrapKubeconfigsResource = "bootstrapkubeconfigs"

func TestBootstrapKubeconfig_ValidateCreateReissueTenant(t *testing.T) {
	path := field.NewPath("spec").Child("reissueIdentity")

	testCases := []struct {
		name     string
		identity string
		wantErr  error
	}{
		{
			name:     "no reissue identity is admitted",
			identity: "",
			wantErr:  nil,
		},
		{
			name:     "tenant equal to the namespace is admitted",
			identity: "byoh:host:tenant-a:example-worker-1-a1b2c",
			wantErr:  nil,
		},
		{
			name:     "tenant of another namespace is rejected",
			identity: "byoh:host:tenant-b:example-worker-1-a1b2c",
			wantErr:  field.Invalid(path, "byoh:host:tenant-b:example-worker-1-a1b2c", `tenant "tenant-b" is not the namespace "tenant-a" of this object`),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			obj := &BootstrapKubeconfig{
				ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a"},
				Spec: BootstrapKubeconfigSpec{
					HostName:        testHostName,
					ReissueIdentity: tc.identity,
				},
			}

			_, err := obj.ValidateCreate(t.Context(), obj)

			assert.Equal(t, tc.wantErr, err)
		})
	}

	t.Run("malformed identity is rejected", func(t *testing.T) {
		obj := &BootstrapKubeconfig{
			ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a"},
			Spec: BootstrapKubeconfigSpec{
				HostName:        testHostName,
				ReissueIdentity: "not-an-identity",
			},
		}

		_, err := obj.ValidateCreate(t.Context(), obj)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "spec.reissueIdentity")
	})
}

func TestBootstrapKubeconfigValidator_ValidateCreate_Reissue(t *testing.T) {
	const identity = "byoh:host:tenant-a:example-worker-1-a1b2c"

	testCases := []struct {
		name            string
		reissueIdentity string
		allowed         bool
		reviewFails     bool
		wantReviews     int
		wantErr         string
	}{
		{
			name:        "no reissue identity asks no review",
			wantReviews: 0,
		},
		{
			name:            "requester with the reissue verb",
			reissueIdentity: identity,
			allowed:         true,
			wantReviews:     1,
		},
		{
			name:            "requester without the reissue verb",
			reissueIdentity: identity,
			allowed:         false,
			wantReviews:     1,
			wantErr:         `user "admin@example.com" is not allowed to reissue bootstrapkubeconfigs in namespace "tenant-a"`,
		},
		{
			name:            "review that fails",
			reissueIdentity: identity,
			reviewFails:     true,
			wantReviews:     1,
			wantErr:         "review whether",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			clientset := fake.NewSimpleClientset()
			var reviews []*authv1.SubjectAccessReview
			clientset.PrependReactor("create", "subjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
				review := action.(k8stesting.CreateAction).GetObject().(*authv1.SubjectAccessReview)
				reviews = append(reviews, review.DeepCopy())
				if tc.reviewFails {
					return true, nil, errors.New("api server unavailable")
				}
				review.Status.Allowed = tc.allowed
				return true, review, nil
			})

			v := &BootstrapKubeconfigValidator{Reviews: clientset.AuthorizationV1().SubjectAccessReviews()}
			obj := &BootstrapKubeconfig{
				ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a"},
				Spec: BootstrapKubeconfigSpec{
					HostName:        testHostName,
					ReissueIdentity: tc.reissueIdentity,
				},
			}

			_, err := v.ValidateCreate(defaultingContext(t, testRequester), obj)

			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
			}
			require.Len(t, reviews, tc.wantReviews)
			if tc.wantReviews == 0 {
				return
			}
			wantAttrs := &authv1.ResourceAttributes{
				Verb:      "reissue",
				Group:     "infrastructure.cluster.x-k8s.io",
				Resource:  "bootstrapkubeconfigs",
				Namespace: "tenant-a",
			}
			assert.Equal(t, wantAttrs, reviews[0].Spec.ResourceAttributes)
			assert.Equal(t, testRequester, reviews[0].Spec.User)
		})
	}
}
