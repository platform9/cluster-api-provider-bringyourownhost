// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// Package rbacharness answers whether the shipped RBAC lets an identity do a
// verb. It starts an envtest API server that runs the RBAC authorizer, applies
// the RBAC objects of the repository and asks the server with a
// SubjectAccessReview. A fake client does no authorization, so it cannot show
// a denial.
package rbacharness

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"
)

const (
	// tenantA and tenantB are the tenant namespaces every API server creates.
	tenantA = "tenant-a"
	tenantB = "tenant-b"

	// authenticatedGroup is the group the API server adds to every authenticated
	// identity.
	authenticatedGroup = "system:authenticated"
)

var (
	// bootstrapSubject is the identity of a bootstrap token for the token abcdef.
	bootstrapSubject = subject{
		user: "system:bootstrap:abcdef",
		groups: []string{
			"system:bootstrappers",
			"system:bootstrappers:byoh",
			authenticatedGroup,
		},
	}

	// hostSubject is the identity of the certificate of host h1-abc12 in tenant-a.
	hostSubject = subject{
		user: "byoh:host:tenant-a:h1-abc12",
		groups: []string{
			"byoh:hosts",
			authenticatedGroup,
		},
	}
)

// subject is who a SubjectAccessReview is asked about. The API server adds no
// groups of its own to a review, so list system:authenticated when the subject
// holds it.
type subject struct {
	user   string
	groups []string
}

// apiServer is a running API server that holds the RBAC of one source and the
// ByoHost and BootstrapKubeconfig CRDs.
type apiServer struct {
	env     *envtest.Environment
	clients kubernetes.Interface
}

// startAPIServer runs an API server with the RBAC authorizer, creates the
// tenant namespaces and applies the RBAC objects of source. Call stop when done.
func startAPIServer(ctx context.Context, source rbacSource) (*apiServer, error) {
	docs, err := loadDocs(source)
	if err != nil {
		return nil, fmt.Errorf("load RBAC from %s: %w", source, err)
	}

	env := &envtest.Environment{
		CRDDirectoryPaths: []string{
			filepath.Join(repoRoot(), "config", "crd", "bases", "infrastructure.cluster.x-k8s.io_byohosts.yaml"),
			filepath.Join(repoRoot(), "config", "crd", "bases", "infrastructure.cluster.x-k8s.io_bootstrapkubeconfigs.yaml"),
		},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("start envtest: %w", err), env.Stop())
	}
	srv := &apiServer{
		env: env,
	}

	srv.clients, err = kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create client: %w", err), srv.stop())
	}

	namespaces := []string{
		managerNamespace,
		tenantA,
		tenantB,
	}
	for _, name := range namespaces {
		ns := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
			},
		}
		_, err = srv.clients.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})
		if err != nil {
			return nil, errors.Join(fmt.Errorf("create namespace %q: %w", name, err), srv.stop())
		}
	}

	for _, doc := range docs {
		err = srv.apply(ctx, doc)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("apply RBAC from %s: %w", source, err), srv.stop())
		}
	}
	return srv, nil
}

// stop terminates the etcd and API server processes.
func (s *apiServer) stop() error {
	return s.env.Stop()
}

// allowed asks the API server whether sub may do what attrs describes.
func (s *apiServer) allowed(ctx context.Context, sub subject, attrs *authv1.ResourceAttributes) (bool, error) {
	review := &authv1.SubjectAccessReview{
		Spec: authv1.SubjectAccessReviewSpec{
			User:               sub.user,
			Groups:             sub.groups,
			ResourceAttributes: attrs,
		},
	}
	result, err := s.clients.AuthorizationV1().SubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("create SubjectAccessReview for %q: %w", sub.user, err)
	}
	return result.Status.Allowed, nil
}

// CreateRBAC creates role and binding in the API server. Use it for the
// objects the manager creates at runtime, which no shipped file holds.
func (h *Harness) CreateRBAC(ctx context.Context, role *rbacv1.Role, binding *rbacv1.RoleBinding) error {
	rbac := h.clients.RbacV1()

	_, err := rbac.Roles(role.Namespace).Create(ctx, role, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create Role %q: %w", role.Name, err)
	}

	_, err = rbac.RoleBindings(binding.Namespace).Create(ctx, binding, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create RoleBinding %q: %w", binding.Name, err)
	}

	return nil
}

// AdminConfig returns a config with full access to the API server, for setting
// up the objects a test acts on.
func (h *Harness) AdminConfig() *rest.Config {
	return h.env.Config
}

// ClientConfig returns a config that authenticates to the API server as
// subject, with a client certificate that has the user and groups of subject.
// system:authenticated is left out, because the API server adds it.
func (h *Harness) ClientConfig(subject Subject) (*rest.Config, error) {
	groups := make([]string, 0, len(subject.Groups))
	for _, group := range subject.Groups {
		if group != authenticatedGroup {
			groups = append(groups, group)
		}
	}

	user, err := h.env.AddUser(envtest.User{Name: subject.User, Groups: groups}, h.env.Config)
	if err != nil {
		return nil, fmt.Errorf("add user %q: %w", subject.User, err)
	}

	return user.Config(), nil
}

// apply creates the Role, ClusterRole, RoleBinding or ClusterRoleBinding in doc.
// A field that the kind does not define is an error.
// A namespaced object without a namespace goes to managerNamespace.
func (s *apiServer) apply(ctx context.Context, doc []byte) error {
	var meta metav1.TypeMeta
	err := yaml.Unmarshal(doc, &meta)
	if err != nil {
		return fmt.Errorf("read kind: %w", err)
	}

	if !rbacKinds[meta.Kind] {
		return fmt.Errorf("kind %q is not an RBAC kind", meta.Kind)
	}

	rbac := s.clients.RbacV1()
	switch meta.Kind {
	case "ClusterRole":
		var obj rbacv1.ClusterRole
		err = yaml.UnmarshalStrict(doc, &obj)
		if err == nil {
			_, err = rbac.ClusterRoles().Create(ctx, &obj, metav1.CreateOptions{})
		}
	case "ClusterRoleBinding":
		var obj rbacv1.ClusterRoleBinding
		err = yaml.UnmarshalStrict(doc, &obj)
		if err == nil {
			_, err = rbac.ClusterRoleBindings().Create(ctx, &obj, metav1.CreateOptions{})
		}
	case "Role":
		var obj rbacv1.Role
		err = yaml.UnmarshalStrict(doc, &obj)
		if err == nil {
			_, err = rbac.Roles(namespaceOrDefault(obj.Namespace)).Create(ctx, &obj, metav1.CreateOptions{})
		}
	case "RoleBinding":
		var obj rbacv1.RoleBinding
		err = yaml.UnmarshalStrict(doc, &obj)
		if err == nil {
			_, err = rbac.RoleBindings(namespaceOrDefault(obj.Namespace)).Create(ctx, &obj, metav1.CreateOptions{})
		}
	}
	if err != nil {
		return fmt.Errorf("create %s: %w", meta.Kind, err)
	}
	return nil
}

func namespaceOrDefault(namespace string) string {
	if namespace == "" {
		return managerNamespace
	}
	return namespace
}
