// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package rbacharness

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authv1 "k8s.io/api/authorization/v1"
	certv1 "k8s.io/api/certificates/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// harnesses holds one running API server per RBAC source.
var harnesses = map[Source]*Harness{}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	defer func() {
		for source, h := range harnesses {
			err := h.Stop()
			if err != nil {
				fmt.Fprintf(os.Stderr, "stop harness for %s: %v\n", source, err)
			}
		}
	}()

	for _, source := range Sources {
		h, err := Start(context.Background(), source)
		if err != nil {
			fmt.Fprintf(os.Stderr, "start harness for %s: %v\n", source, err)
			return 1
		}
		harnesses[source] = h
	}
	return m.Run()
}

const (
	byohGroup = "infrastructure.cluster.x-k8s.io"
	csrGroup  = "certificates.k8s.io"
	ownHost   = "h1-abc12"
)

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
				Namespace: TenantA,
				Name:      ownHost,
			},
		},
		{
			name: "get own ByoHost",
			attrs: authv1.ResourceAttributes{
				Verb:      "get",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: TenantA,
				Name:      ownHost,
			},
		},
		{
			name: "list own ByoHost with the name selector",
			attrs: authv1.ResourceAttributes{
				Verb:          "list",
				Group:         byohGroup,
				Resource:      "byohosts",
				Namespace:     TenantA,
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
				Namespace:     TenantA,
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
				Namespace: TenantA,
				Name:      ownHost,
			},
		},
		{
			name: "patch own ByoHost",
			attrs: authv1.ResourceAttributes{
				Verb:      "patch",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: TenantA,
				Name:      ownHost,
			},
		},
		{
			name: "delete own ByoHost",
			attrs: authv1.ResourceAttributes{
				Verb:      "delete",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: TenantA,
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
				Namespace:   TenantA,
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
				Namespace:   TenantA,
				Name:        ownHost,
			},
		},
		{
			name: "create Events in the tenant",
			attrs: authv1.ResourceAttributes{
				Verb:      "create",
				Resource:  "events",
				Namespace: TenantA,
			},
		},
		{
			name: "patch Events in the tenant",
			attrs: authv1.ResourceAttributes{
				Verb:      "patch",
				Resource:  "events",
				Namespace: TenantA,
			},
		},
	}

	for _, source := range Sources {
		h := harnesses[source]
		for _, tc := range testCases {
			t.Run(fmt.Sprintf("%s/%s", source, tc.name), func(t *testing.T) {
				got, err := h.Allowed(t.Context(), HostSubject(), &tc.attrs)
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
				Namespace: TenantA,
			},
			wantAllow: false,
		},
		{
			name: "create BootstrapKubeconfigs in tenant-a",
			attrs: authv1.ResourceAttributes{
				Verb:      "create",
				Group:     byohGroup,
				Resource:  "bootstrapkubeconfigs",
				Namespace: TenantA,
			},
			wantAllow: false,
		},
		{
			name: "list ByoHosts in tenant-a",
			attrs: authv1.ResourceAttributes{
				Verb:      "list",
				Group:     byohGroup,
				Resource:  "byohosts",
				Namespace: TenantA,
			},
			wantAllow: false,
		},
	}

	for _, source := range Sources {
		h := harnesses[source]
		for _, tc := range testCases {
			t.Run(fmt.Sprintf("%s/%s", source, tc.name), func(t *testing.T) {
				got, err := h.Allowed(t.Context(), BootstrapSubject(), &tc.attrs)
				require.NoError(t, err)
				assert.Equal(t, tc.wantAllow, got)
			})
		}
	}
}

func TestLoadHelmDocs(t *testing.T) {
	const chart = `---
apiVersion: v1
kind: Service
metadata:
  name: svc
spec:
  ports: [{{ .Values.notRendered | toYaml }}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: b
subjects:
  - kind: ServiceAccount
    name: sa
    namespace: '{{ .Release.Namespace }}'
`
	path := filepath.Join(t.TempDir(), "workload.yaml")
	err := os.WriteFile(path, []byte(chart), 0o600)
	require.NoError(t, err)

	docs, err := loadHelmDocs(path)
	require.NoError(t, err)

	require.Len(t, docs, 1)
	assert.Contains(t, string(docs[0]), "namespace: 'byoh-system'")
	assert.NotContains(t, string(docs[0]), "kind: Service\n")
}

func TestLoadHelmDocs_UnknownFunctionInRBACDocument(t *testing.T) {
	const chart = `kind: ClusterRole
metadata:
  name: '{{ include "name" . }}'
`
	path := filepath.Join(t.TempDir(), "workload.yaml")
	err := os.WriteFile(path, []byte(chart), 0o600)
	require.NoError(t, err)

	_, err = loadHelmDocs(path)
	require.Error(t, err)
}

func TestLoadKustomizeDocs(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"kustomization.yaml": "resources:\n- sa.yaml\n- role.yaml\n",
		"sa.yaml":            "kind: ServiceAccount\nmetadata:\n  name: sa\n",
		"role.yaml":          "kind: ClusterRole\nmetadata:\n  name: r\n",
	}
	for name, content := range files {
		err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
		require.NoError(t, err)
	}

	docs, err := loadKustomizeDocs(dir)
	require.NoError(t, err)

	require.Len(t, docs, 1)
	assert.Contains(t, string(docs[0]), "ClusterRole")
}

func TestLoadDocs_UnknownSource(t *testing.T) {
	_, err := loadDocs(Source("nonexistent"))
	require.Error(t, err)
}

func TestLoadDocs_NoRBACDocuments(t *testing.T) {
	dir := t.TempDir()
	err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte("resources:\n- sa.yaml\n"), 0o600)
	require.NoError(t, err)
	err = os.WriteFile(filepath.Join(dir, "sa.yaml"), []byte("kind: ServiceAccount\n"), 0o600)
	require.NoError(t, err)
	_, err = loadKustomizeDocs(dir)
	require.Error(t, err)

	chart := filepath.Join(t.TempDir(), "workload.yaml")
	err = os.WriteFile(chart, []byte("kind: Service\n"), 0o600)
	require.NoError(t, err)
	_, err = loadHelmDocs(chart)
	require.Error(t, err)
}

func TestHarness_Apply(t *testing.T) {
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
			h := &Harness{
				clients: fake.NewSimpleClientset(),
			}
			err := h.apply(t.Context(), []byte(tc.doc))
			require.Error(t, err)
		})
	}

	t.Run("valid ClusterRole", func(t *testing.T) {
		h := &Harness{
			clients: fake.NewSimpleClientset(),
		}
		err := h.apply(t.Context(), []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: r\n"))
		require.NoError(t, err)

		_, err = h.clients.RbacV1().ClusterRoles().Get(t.Context(), "r", metav1.GetOptions{})
		require.NoError(t, err)
	})
}

func TestHarness_Allowed(t *testing.T) {
	createCSR := authv1.ResourceAttributes{
		Verb:     "create",
		Group:    "certificates.k8s.io",
		Resource: "certificatesigningrequests",
	}
	getSecret := authv1.ResourceAttributes{
		Verb:      "get",
		Resource:  "secrets",
		Namespace: TenantA,
	}

	hostWithoutGroup := HostSubject()
	hostWithoutGroup.Groups = []string{"system:authenticated"}

	testCases := []struct {
		name      string
		subject   Subject
		attrs     authv1.ResourceAttributes
		wantAllow bool
	}{
		{
			name:      "bootstrap identity creates CSRs",
			subject:   BootstrapSubject(),
			attrs:     createCSR,
			wantAllow: true,
		},
		{
			name:      "bootstrap identity reads a Secret in tenant-a",
			subject:   BootstrapSubject(),
			attrs:     getSecret,
			wantAllow: false,
		},
		{
			name: "user without groups creates CSRs",
			subject: Subject{
				User: "nobody",
			},
			attrs:     createCSR,
			wantAllow: false,
		},
		{
			name: "user without groups reads a Secret in tenant-a",
			subject: Subject{
				User: "nobody",
			},
			attrs:     getSecret,
			wantAllow: false,
		},
		{
			name:      "byoh:hosts group reads a Secret in tenant-a",
			subject:   HostSubject(),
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

	for _, source := range Sources {
		h := harnesses[source]
		for _, tc := range testCases {
			t.Run(fmt.Sprintf("%s/%s", source, tc.name), func(t *testing.T) {
				got, err := h.Allowed(t.Context(), tc.subject, &tc.attrs)
				require.NoError(t, err)
				assert.Equal(t, tc.wantAllow, got)
			})
		}
	}
}
