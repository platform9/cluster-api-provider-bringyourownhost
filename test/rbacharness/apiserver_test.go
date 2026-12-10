// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package rbacharness

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authv1 "k8s.io/api/authorization/v1"
	certv1 "k8s.io/api/certificates/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

const (
	byohGroup = "infrastructure.cluster.x-k8s.io"
	csrGroup  = "certificates.k8s.io"
	ownHost   = "h1-abc12"
)

var (
	// servers holds one running API server per RBAC source.
	servers = map[rbacSource]*apiServer{}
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
// later change that tightens the RBAC must keep every row allowed.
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
				Name:      ownHost,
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

	hostWithoutGroup := hostSubject
	hostWithoutGroup.groups = []string{"system:authenticated"}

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
			name:      "byoh:hosts group reads a Secret in tenant-a",
			subject:   hostSubject,
			attrs:     getSecret,
			wantAllow: true,
		},
		{
			name:      "host identity without the byoh:hosts group reads a Secret in tenant-a",
			subject:   hostWithoutGroup,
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
