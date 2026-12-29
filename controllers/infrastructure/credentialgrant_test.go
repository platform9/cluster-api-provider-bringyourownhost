// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers_test

import (
	"context"
	b64 "encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	controllers "github.com/platform9/cluster-api-provider-bringyourownhost/controllers/infrastructure"
)

const (
	grantTestCreator = "alice@example.com"
	grantTestName    = "byoh-cred-" + bkTestName
)

// credentialOwnerRef returns the owner reference of a grant owned by the
// credential Secret of the test object with the given UID.
func credentialOwnerRef(uid types.UID) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion:         "v1",
		Kind:               "Secret",
		Name:               bkTestName + "-cred",
		UID:                uid,
		Controller:         new(true),
		BlockOwnerDeletion: new(false),
	}
}

// createWithSecretUID creates obj and gives a Secret the UID that the API
// server would set.
func createWithSecretUID(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
	if secret, ok := obj.(*corev1.Secret); ok {
		secret.UID = "cred-uid"
	}
	return c.Create(ctx, obj, opts...)
}

// wantCredentialGrant returns the Role and RoleBinding that let creator read
// the credential Secret of the test object.
func wantCredentialGrant(creator string) (*rbacv1.Role, *rbacv1.RoleBinding) {
	meta := metav1.ObjectMeta{
		Name:            grantTestName,
		Namespace:       bkTestNamespace,
		OwnerReferences: []metav1.OwnerReference{credentialOwnerRef("cred-uid")},
	}
	role := &rbacv1.Role{
		ObjectMeta: meta,
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups:     []string{""},
				Resources:     []string{"secrets"},
				ResourceNames: []string{bkTestName + "-cred"},
				Verbs:         []string{"get"},
			},
		},
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: meta,
		Subjects: []rbacv1.Subject{
			{
				Kind:     "User",
				APIGroup: "rbac.authorization.k8s.io",
				Name:     creator,
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "Role",
			Name:     grantTestName,
		},
	}
	return role, binding
}

// grantObjects returns the Roles and RoleBindings in cl, without their
// resource versions.
func grantObjects(t *testing.T, cl client.Client) ([]rbacv1.Role, []rbacv1.RoleBinding) {
	t.Helper()

	roles := &rbacv1.RoleList{}
	err := cl.List(t.Context(), roles)
	require.NoError(t, err)
	for i := range roles.Items {
		roles.Items[i].ResourceVersion = ""
	}

	bindings := &rbacv1.RoleBindingList{}
	err = cl.List(t.Context(), bindings)
	require.NoError(t, err)
	for i := range bindings.Items {
		bindings.Items[i].ResourceVersion = ""
	}
	return roles.Items, bindings.Items
}

// createdByBKObjects returns resumableBKObjects with creator recorded as the
// creator of the test object.
func createdByBKObjects(t *testing.T, creator string, extra ...client.Object) []client.Object {
	t.Helper()

	objs := resumableBKObjects(t, extra...)
	for _, obj := range objs {
		if bk, ok := obj.(*infrastructurev1beta1.BootstrapKubeconfig); ok {
			bk.Spec.CreatedBy = creator
		}
	}
	return objs
}

func TestBootstrapKubeconfigReconciler_CredentialGrant(t *testing.T) {
	tamperedRole, tamperedBinding := wantCredentialGrant("mallory@example.com")
	tamperedRole.Rules[0].ResourceNames = nil

	testCases := []struct {
		name     string
		creator  string
		existing []client.Object
	}{
		{
			name:    "user",
			creator: grantTestCreator,
		},
		{
			name:    "service account",
			creator: "system:serviceaccount:tenant-a:onboarder",
		},
		{
			name:     "own Role and RoleBinding with other content",
			creator:  grantTestCreator,
			existing: []client.Object{tamperedRole, tamperedBinding},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBKHarness(t, "", &interceptor.Funcs{Create: createWithSecretUID}, createdByBKObjects(t, tc.creator, tc.existing...)...)

			_, err := h.reconcile(t)
			require.NoError(t, err)

			roles, bindings := grantObjects(t, h.client)
			wantRole, wantBinding := wantCredentialGrant(tc.creator)
			assert.Equal(t, []rbacv1.Role{*wantRole}, roles)
			assert.Equal(t, []rbacv1.RoleBinding{*wantBinding}, bindings)
			assert.Equal(t, bkTestName+"-cred", h.getObject(t).Status.CredentialSecretRef)
		})
	}
}

func TestBootstrapKubeconfigReconciler_CredentialGrantNoCreator(t *testing.T) {
	h := newBKHarness(t, "", nil, createdByBKObjects(t, "")...)

	_, err := h.reconcile(t)
	require.NoError(t, err)

	roles, bindings := grantObjects(t, h.client)
	assert.Empty(t, roles)
	assert.Empty(t, bindings)
	assert.Equal(t, bkTestName+"-cred", h.getObject(t).Status.CredentialSecretRef)
}

func TestBootstrapKubeconfigReconciler_CredentialGrantBeforeStatus(t *testing.T) {
	var writes []string
	funcs := &interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			writes = append(writes, fmt.Sprintf("create %T", obj))
			return createWithSecretUID(ctx, c, obj, opts...)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, subResource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			writes = append(writes, "patch "+subResource)
			return c.SubResource(subResource).Patch(ctx, obj, patch, opts...)
		},
	}
	// The token exists already, so the only status write is the one that sets
	// credentialSecretRef.
	h := newBKHarness(t, "", funcs, createdByBKObjects(t, grantTestCreator)...)

	_, err := h.reconcile(t)
	require.NoError(t, err)

	assert.Equal(t, []string{"create *v1.Secret", "create *v1.Role", "create *v1.RoleBinding", "patch status"}, writes)
}

func TestBootstrapKubeconfigReconciler_CredentialGrantRetry(t *testing.T) {
	errWrite := errors.New("api server unavailable")

	testCases := []struct {
		name   string
		failOn string
	}{
		{
			name:   "Role create fails",
			failOn: "*v1.Role",
		},
		{
			name:   "RoleBinding create fails",
			failOn: "*v1.RoleBinding",
		},
		{
			name:   "status write fails",
			failOn: "status",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			failOn := tc.failOn
			funcs := &interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if fmt.Sprintf("%T", obj) == failOn {
						return errWrite
					}
					return createWithSecretUID(ctx, c, obj, opts...)
				},
				SubResourcePatch: func(ctx context.Context, c client.Client, subResource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if subResource == failOn {
						return errWrite
					}
					return c.SubResource(subResource).Patch(ctx, obj, patch, opts...)
				},
			}
			h := newBKHarness(t, "", funcs, createdByBKObjects(t, grantTestCreator)...)

			_, err := h.reconcile(t)
			require.ErrorIs(t, err, errWrite)
			assert.Empty(t, h.getObject(t).Status.CredentialSecretRef)

			failOn = ""
			_, err = h.reconcile(t)
			require.NoError(t, err)

			roles, bindings := grantObjects(t, h.client)
			wantRole, wantBinding := wantCredentialGrant(grantTestCreator)
			assert.Equal(t, []rbacv1.Role{*wantRole}, roles)
			assert.Equal(t, []rbacv1.RoleBinding{*wantBinding}, bindings)
			assert.Equal(t, bkTestName+"-cred", h.getObject(t).Status.CredentialSecretRef)
		})
	}
}

func TestBootstrapKubeconfigReconciler_CredentialGrantNotControlled(t *testing.T) {
	noOwnerRole, _ := wantCredentialGrant("mallory@example.com")
	noOwnerRole.OwnerReferences = nil
	otherOwnerRole, _ := wantCredentialGrant("mallory@example.com")
	otherOwnerRole.OwnerReferences = []metav1.OwnerReference{credentialOwnerRef("other-uid")}
	_, noOwnerBinding := wantCredentialGrant("mallory@example.com")
	noOwnerBinding.OwnerReferences = nil
	_, otherOwnerBinding := wantCredentialGrant("mallory@example.com")
	otherOwnerBinding.OwnerReferences = []metav1.OwnerReference{credentialOwnerRef("other-uid")}

	testCases := []struct {
		name     string
		existing client.Object
	}{
		{
			name:     "Role without an owner",
			existing: noOwnerRole,
		},
		{
			name:     "Role of an earlier Secret of the same name",
			existing: otherOwnerRole,
		},
		{
			name:     "RoleBinding without an owner",
			existing: noOwnerBinding,
		},
		{
			name:     "RoleBinding of an earlier Secret of the same name",
			existing: otherOwnerBinding,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBKHarness(t, "", &interceptor.Funcs{Create: createWithSecretUID}, createdByBKObjects(t, grantTestCreator, tc.existing)...)
			key := client.ObjectKeyFromObject(tc.existing)
			before := tc.existing.DeepCopyObject().(client.Object)
			err := h.client.Get(t.Context(), key, before)
			require.NoError(t, err)

			_, err = h.reconcile(t)
			require.ErrorContains(t, err, "is not controlled by")

			after := tc.existing.DeepCopyObject().(client.Object)
			err = h.client.Get(t.Context(), key, after)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			assert.Empty(t, h.getObject(t).Status.CredentialSecretRef)
		})
	}
}

// requireGrantOwnedBySecret checks that the credential Secret at key owns the
// Role and RoleBinding. envtest runs no garbage collector, so the owner is what
// shows that the grant goes with the Secret.
func requireGrantOwnedBySecret(t *testing.T, key client.ObjectKey) {
	t.Helper()

	secret := &corev1.Secret{}
	err := directClient.Get(ctx, key, secret)
	require.NoError(t, err)
	for _, obj := range []client.Object{&rbacv1.Role{}, &rbacv1.RoleBinding{}} {
		err = directClient.Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: grantTestName}, obj)
		require.NoError(t, err)
		require.Equal(t, []metav1.OwnerReference{credentialOwnerRef(secret.UID)}, obj.GetOwnerReferences())
	}
}

// TestCredentialGrant_APIServer checks the grant against the authorizer of a
// real API server. The reconciler runs with the manager's own ClusterRole, so
// the test also fails when that role cannot write the grant.
func TestCredentialGrant_APIServer(t *testing.T) {
	const (
		managerUser = "credential-grant-manager"
		otherUser   = "bob@example.com"
	)

	userClient := func(name string) client.Client {
		user, err := testEnv.AddUser(envtest.User{Name: name}, cfg)
		require.NoError(t, err)
		cl, err := client.New(user.Config(), client.Options{Scheme: scheme.Scheme})
		require.NoError(t, err)
		return cl
	}

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "credential-grant-"}}
	err := directClient.Create(ctx, ns)
	require.NoError(t, err)

	roleYAML, err := os.ReadFile(filepath.Join("..", "..", "config", "rbac", "role.yaml"))
	require.NoError(t, err)
	managerRole := &rbacv1.ClusterRole{}
	err = yaml.Unmarshal(roleYAML, managerRole)
	require.NoError(t, err)
	managerRole.Name = managerUser
	managerBinding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: managerUser},
		Subjects: []rbacv1.Subject{
			{
				Kind:     "User",
				APIGroup: "rbac.authorization.k8s.io",
				Name:     managerUser,
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     managerUser,
		},
	}
	otherSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: ns.Name}}
	bk := &infrastructurev1beta1.BootstrapKubeconfig{
		ObjectMeta: metav1.ObjectMeta{Name: bkTestName, Namespace: ns.Name},
		Spec: infrastructurev1beta1.BootstrapKubeconfigSpec{
			APIServer:                "https://127.0.0.1:6443",
			CertificateAuthorityData: b64.StdEncoding.EncodeToString([]byte(bkTestSpecCA)),
			HostName:                 "host-a",
			CreatedBy:                grantTestCreator,
		},
	}
	for _, obj := range []client.Object{managerRole, managerBinding, otherSecret, bk} {
		err = directClient.Create(ctx, obj)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = directClient.Delete(ctx, obj)
		})
	}

	manager := userClient(managerUser)
	reconciler := &controllers.BootstrapKubeconfigReconciler{
		Client:    manager,
		APIReader: manager,
		Scheme:    scheme.Scheme,
		Recorder:  record.NewFakeRecorder(10),
	}
	key := client.ObjectKeyFromObject(bk)
	reconcileUntilIssued := func() {
		// The authorizer sees the manager's ClusterRole after a short delay.
		require.Eventually(t, func() bool {
			_, reconcileErr := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			getErr := directClient.Get(ctx, key, bk)
			return reconcileErr == nil && getErr == nil && bk.Status.CredentialSecretRef != ""
		}, 30*time.Second, 200*time.Millisecond)
		requireGrantOwnedBySecret(t, client.ObjectKey{Namespace: ns.Name, Name: bk.Status.CredentialSecretRef})
	}
	reconcileUntilIssued()

	// The second pass finds the Role and RoleBinding and goes through the update.
	bk.Status.CredentialSecretRef = ""
	err = directClient.Status().Update(ctx, bk)
	require.NoError(t, err)
	reconcileUntilIssued()

	creator := userClient(grantTestCreator)
	other := userClient(otherUser)
	credentialKey := client.ObjectKey{Namespace: ns.Name, Name: bk.Status.CredentialSecretRef}

	require.Eventually(t, func() bool {
		return creator.Get(ctx, credentialKey, &corev1.Secret{}) == nil
	}, 30*time.Second, 200*time.Millisecond, "the creator reads its credential")

	err = other.Get(ctx, credentialKey, &corev1.Secret{})
	assert.True(t, apierrors.IsForbidden(err), "another user reads the credential: %v", err)
	err = creator.Get(ctx, client.ObjectKeyFromObject(otherSecret), &corev1.Secret{})
	assert.True(t, apierrors.IsForbidden(err), "the creator reads another Secret: %v", err)
	err = creator.List(ctx, &corev1.SecretList{}, client.InNamespace(ns.Name))
	assert.True(t, apierrors.IsForbidden(err), "the creator lists Secrets: %v", err)
	err = creator.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: credentialKey.Name, Namespace: ns.Name}})
	assert.True(t, apierrors.IsForbidden(err), "the creator deletes its credential: %v", err)
}
