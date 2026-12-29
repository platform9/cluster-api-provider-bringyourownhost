// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

// credentialGrantName returns the name of the Role and RoleBinding that let the
// creator of the BootstrapKubeconfig read its credential Secret.
func credentialGrantName(bootstrapKubeconfigName string) string {
	return "byoh-cred-" + bootstrapKubeconfigName
}

// credentialGrant returns the Role and RoleBinding that let the creator of
// bootstrapKubeconfig read its credential Secret and no other. The caller
// checks that spec.createdBy is set.
func credentialGrant(bootstrapKubeconfig *infrastructurev1beta1.BootstrapKubeconfig) (*rbacv1.Role, *rbacv1.RoleBinding) {
	meta := metav1.ObjectMeta{
		Name:      credentialGrantName(bootstrapKubeconfig.Name),
		Namespace: bootstrapKubeconfig.Namespace,
	}

	role := &rbacv1.Role{
		ObjectMeta: meta,
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups:     []string{""},
				Resources:     []string{secretsResource},
				ResourceNames: []string{bootstrapKubeconfig.Name + credentialSecretSuffix},
				Verbs:         []string{verbGet},
			},
		},
	}

	binding := &rbacv1.RoleBinding{
		ObjectMeta: meta,
		Subjects: []rbacv1.Subject{
			{
				Kind:     rbacv1.UserKind,
				APIGroup: rbacv1.GroupName,
				Name:     bootstrapKubeconfig.Spec.CreatedBy,
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     meta.Name,
		},
	}

	return role, binding
}

// ensureCredentialGrant lets the creator of bootstrapKubeconfig read
// credentialSecret, which owns the grant so that deleting the Secret deletes the
// grant with it. An object with no recorded creator gets no grant. A Role or
// RoleBinding that already exists is reset to the grant only if credentialSecret
// controls it, because one owned by anything else may give access to others.
func (r *BootstrapKubeconfigReconciler) ensureCredentialGrant(ctx context.Context, bootstrapKubeconfig *infrastructurev1beta1.BootstrapKubeconfig, credentialSecret *corev1.Secret) error {
	if bootstrapKubeconfig.Spec.CreatedBy == "" {
		return nil
	}

	role, binding := credentialGrant(bootstrapKubeconfig)
	for _, grant := range []struct {
		desired  client.Object
		existing client.Object
	}{
		{
			desired:  role,
			existing: &rbacv1.Role{},
		},
		{
			desired:  binding,
			existing: &rbacv1.RoleBinding{},
		},
	} {
		desired, existing := grant.desired, grant.existing

		// Blocking the owner's deletion would need update on secrets/finalizers.
		err := controllerutil.SetControllerReference(credentialSecret, desired, r.Scheme, controllerutil.WithBlockOwnerDeletion(false))
		if err != nil {
			return fmt.Errorf("set the owner of %T %q: %w", desired, desired.GetName(), err)
		}

		err = r.Create(ctx, desired)
		if err == nil {
			continue
		}
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create %T %q: %w", desired, desired.GetName(), err)
		}

		// Not the cached client: the manager may not list or watch these kinds.
		err = r.APIReader.Get(ctx, client.ObjectKeyFromObject(desired), existing)
		if err != nil {
			return fmt.Errorf("get the existing %T %q: %w", desired, desired.GetName(), err)
		}

		if !metav1.IsControlledBy(existing, credentialSecret) {
			return fmt.Errorf("%T %q already exists and is not controlled by Secret %q", existing, existing.GetName(), credentialSecret.Name)
		}

		desired.SetResourceVersion(existing.GetResourceVersion())
		err = r.Update(ctx, desired)
		if err != nil {
			return fmt.Errorf("update %T %q: %w", desired, desired.GetName(), err)
		}
	}

	return nil
}
