// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta2"
)

const (
	legacyCRDDir = "testdata/v1beta1"
	finalCRDDir  = "../../config/crd/bases"
	legacyGroup  = "infrastructure.cluster.x-k8s.io"
	nsA          = "ns-a"
	nsB          = "ns-b"
	agentUpgrade = "byohostagentupgrades.infrastructure.cluster.x-k8s.io"
	waitTimeout  = 30 * time.Second
	waitTick     = 200 * time.Millisecond

	secretWithBYOHOwner  = "byoh-install-installer"
	secretWithOtherOwner = "other-owner"
)

// otherOwner is an owner reference to another provider's kind in the BYOH
// API group, which the migrator must leave alone.
var otherOwner = metav1.OwnerReference{
	APIVersion: legacyGroup + "/v1beta1",
	Kind:       "OpenStackMachine",
	Name:       "other",
	UID:        "other-uid",
}

func TestCleanLegacyFields_DropsLegacyFields(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"kind": kindByoCluster,
		"status": map[string]any{
			"ready": true,
			"failureDomains": map[string]any{
				"az1": map[string]any{"controlPlane": true},
			},
		},
	}}

	changed := cleanLegacyFields(obj)

	assert.True(t, changed)
	assert.Equal(t, map[string]any{}, obj.Object["status"])
}

func TestCleanLegacyFields_KeepsReasonlessConditions(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"kind": kindByoHost,
		"status": map[string]any{
			"conditions": []any{
				map[string]any{
					"type":               "A",
					"status":             "True",
					"reason":             "",
					"message":            "",
					"lastTransitionTime": "2026-01-01T00:00:00Z",
				},
				map[string]any{
					"type":   "B",
					"status": "True",
				},
				map[string]any{
					"type":               "C",
					"status":             "False",
					"reason":             "R",
					"message":            "m",
					"lastTransitionTime": "2026-01-01T00:00:00Z",
				},
			},
		},
	}}

	changed := cleanLegacyFields(obj)

	assert.True(t, changed)
	want := []any{
		map[string]any{
			"type":               "A",
			"status":             "True",
			"reason":             infrav1.MigratedFromV1beta1Reason,
			"message":            "",
			"lastTransitionTime": "2026-01-01T00:00:00Z",
		},
		map[string]any{
			"type":               "B",
			"status":             "True",
			"reason":             infrav1.MigratedFromV1beta1Reason,
			"message":            "",
			"lastTransitionTime": "1970-01-01T00:00:00Z",
		},
		map[string]any{
			"type":               "C",
			"status":             "False",
			"reason":             "R",
			"message":            "m",
			"lastTransitionTime": "2026-01-01T00:00:00Z",
		},
	}
	assert.Equal(t, want, obj.Object["status"].(map[string]any)["conditions"])
}

func TestCleanLegacyFields_AddsMissingMessage(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"kind": kindByoMachine,
		"status": map[string]any{
			"conditions": []any{
				map[string]any{
					"type":               "B",
					"status":             "False",
					"reason":             "R",
					"severity":           "Warning",
					"lastTransitionTime": "2026-01-01T00:00:00Z",
				},
			},
		},
	}}

	changed := cleanLegacyFields(obj)

	assert.True(t, changed)
	want := []any{
		map[string]any{
			"type":               "B",
			"status":             "False",
			"reason":             "R",
			"message":            "",
			"severity":           "Warning",
			"lastTransitionTime": "2026-01-01T00:00:00Z",
		},
	}
	assert.Equal(t, want, obj.Object["status"].(map[string]any)["conditions"])
}

func TestCleanLegacyFields_KeepsK8sInstallerConfigReady(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"kind": "K8sInstallerConfig",
		"status": map[string]any{
			"ready": true,
		},
	}}

	changed := cleanLegacyFields(obj)

	assert.False(t, changed)
	assert.Equal(t, map[string]any{"ready": true}, obj.Object["status"])
}

func TestCleanLegacyFields_DropsEmptyTemplateMetadata(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"kind": kindByoClusterTemplate,
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{},
				"spec":     map[string]any{},
			},
		},
	}}

	changed := cleanLegacyFields(obj)

	assert.True(t, changed)
	want := map[string]any{
		"template": map[string]any{
			"spec": map[string]any{},
		},
	}
	assert.Equal(t, want, obj.Object["spec"])
}

func TestCleanLegacyFields_NoopOnCleanObject(t *testing.T) {
	testCases := []struct {
		name string
		obj  map[string]any
	}{
		{
			name: "no status",
			obj: map[string]any{
				"kind": kindByoClusterTemplate,
			},
		},
		{
			name: "template metadata with labels",
			obj: map[string]any{
				"kind": kindByoClusterTemplate,
				"spec": map[string]any{
					"template": map[string]any{
						"metadata": map[string]any{
							"labels": map[string]any{"a": "b"},
						},
					},
				},
			},
		},
		{
			name: "empty template metadata on another kind",
			obj: map[string]any{
				"kind": "ByoMachineTemplate",
				"spec": map[string]any{
					"template": map[string]any{
						"metadata": map[string]any{},
					},
				},
			},
		},
		{
			name: "v1beta2 status",
			obj: map[string]any{
				"kind": kindByoCluster,
				"status": map[string]any{
					"conditions": []any{
						map[string]any{
							"type":               "Ready",
							"status":             "True",
							"reason":             "Ready",
							"message":            "",
							"lastTransitionTime": "2026-01-01T00:00:00Z",
						},
					},
					"failureDomains": []any{
						map[string]any{"name": "az1"},
					},
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			obj := &unstructured.Unstructured{Object: tc.obj}
			before := obj.DeepCopy()

			changed := cleanLegacyFields(obj)

			assert.False(t, changed)
			assert.Equal(t, before, obj)
		})
	}
}

func TestMigrateOwnerReferences(t *testing.T) {
	ref := func(apiVersion, kind string) metav1.OwnerReference {
		return metav1.OwnerReference{
			APIVersion: apiVersion,
			Kind:       kind,
			Name:       "owner",
			UID:        "uid",
		}
	}
	testCases := []struct {
		name        string
		refs        []metav1.OwnerReference
		want        []metav1.OwnerReference
		wantChanged bool
	}{
		{
			name:        "BYOH owner at v1beta1",
			refs:        []metav1.OwnerReference{ref(legacyGroup+"/v1beta1", kindByoMachine)},
			want:        []metav1.OwnerReference{ref(infrav1.GroupVersion.String(), kindByoMachine)},
			wantChanged: true,
		},
		{
			name: "BYOH owner at v1beta1 among other owners",
			refs: []metav1.OwnerReference{
				ref("cluster.x-k8s.io/v1beta1", "Machine"),
				ref(legacyGroup+"/v1beta1", "K8sInstallerConfig"),
			},
			want: []metav1.OwnerReference{
				ref("cluster.x-k8s.io/v1beta1", "Machine"),
				ref(infrav1.GroupVersion.String(), "K8sInstallerConfig"),
			},
			wantChanged: true,
		},
		{
			name:        "BYOH owner at v1beta2",
			refs:        []metav1.OwnerReference{ref(infrav1.GroupVersion.String(), kindByoMachine)},
			want:        []metav1.OwnerReference{ref(infrav1.GroupVersion.String(), kindByoMachine)},
			wantChanged: false,
		},
		{
			name:        "other provider's kind in the infrastructure group",
			refs:        []metav1.OwnerReference{ref(legacyGroup+"/v1beta1", "OpenStackMachine")},
			want:        []metav1.OwnerReference{ref(legacyGroup+"/v1beta1", "OpenStackMachine")},
			wantChanged: false,
		},
		{
			name:        "BYOH kind name in another group",
			refs:        []metav1.OwnerReference{ref("example.com/v1beta1", kindByoMachine)},
			want:        []metav1.OwnerReference{ref("example.com/v1beta1", kindByoMachine)},
			wantChanged: false,
		},
		{
			name:        "no owners",
			refs:        nil,
			want:        nil,
			wantChanged: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			obj := &metav1.ObjectMeta{OwnerReferences: tc.refs}

			changed := migrateOwnerReferences(obj)

			assert.Equal(t, tc.wantChanged, changed)
			assert.Equal(t, tc.want, obj.OwnerReferences)
		})
	}
}

func TestMigrateObject_NotFoundIsSkipped(t *testing.T) {
	testCases := []struct {
		name string
		kind string
	}{
		{
			name: "status subresource",
			kind: kindByoHost,
		},
		{
			name: "no status subresource",
			kind: kindByoClusterTemplate,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			crd := crdByKind(t, tc.kind)
			notFound := apierrors.NewNotFound(schema.GroupResource{Group: legacyGroup}, "gone")
			c := fake.NewClientBuilder().
				WithInterceptorFuncs(interceptor.Funcs{
					Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
						return notFound
					},
					SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
						return notFound
					},
				}).
				Build()
			m := &Migrator{
				Reader: c,
				Client: c,
				CRDs:   []CRD{crd},
			}

			err := m.migrateObject(context.Background(), crd, newObject(crd.Kind, nsA, "gone"))

			require.NoError(t, err)
		})
	}
}

func TestMigrateObject_ReturnsOtherErrors(t *testing.T) {
	crd := crdByKind(t, kindByoHost)
	c := fake.NewClientBuilder().
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
				return apierrors.NewForbidden(schema.GroupResource{Group: legacyGroup}, "h", nil)
			},
		}).
		Build()
	m := &Migrator{
		Reader: c,
		Client: c,
		CRDs:   []CRD{crd},
	}

	err := m.migrateObject(context.Background(), crd, newObject(crd.Kind, nsA, "h"))

	require.Error(t, err)
	assert.True(t, apierrors.IsForbidden(err))
	assert.Contains(t, err.Error(), "ByoHost ns-a/h")
}

func TestMigrateObject_RetriesOnConflict(t *testing.T) {
	crd := crdByKind(t, kindByoHost)
	stored := &infrav1.ByoHost{}
	stored.Namespace = nsA
	stored.Name = "h"
	s := newScheme(t)
	var updated []string
	c := fake.NewClientBuilder().
		WithScheme(s).
		WithObjects(stored).
		WithStatusSubresource(stored).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, cl client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				updated = append(updated, obj.GetResourceVersion())
				if len(updated) == 1 {
					return apierrors.NewConflict(schema.GroupResource{Group: legacyGroup, Resource: "byohosts"}, "h", nil)
				}
				return cl.SubResource(sub).Update(ctx, obj, opts...)
			},
		}).
		Build()
	m := &Migrator{
		Reader: c,
		Client: c,
		CRDs:   []CRD{crd},
	}
	stale := newObject(crd.Kind, nsA, "h")
	stale.SetResourceVersion("stale")

	err := m.migrateObject(context.Background(), crd, stale)

	require.NoError(t, err)
	require.Len(t, updated, 2)
	assert.Equal(t, "stale", updated[0])
	assert.NotEqual(t, "stale", updated[1], "the retry should use the object read again")
}

func TestMigrateDependent_RetriesOnConflict(t *testing.T) {
	stored := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       nsA,
			Name:            secretWithBYOHOwner,
			OwnerReferences: []metav1.OwnerReference{legacyOwner("K8sInstallerConfig", "installer")},
		},
	}
	var patched []string
	c := fake.NewClientBuilder().
		WithScheme(newScheme(t)).
		WithObjects(stored).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				patched = append(patched, obj.GetResourceVersion())
				if len(patched) == 1 {
					return apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, obj.GetName(), nil)
				}
				return cl.Patch(ctx, obj, p, opts...)
			},
		}).
		Build()
	m := &Migrator{
		Reader: c,
		Client: c,
	}
	stale := &metav1.PartialObjectMetadata{ObjectMeta: *stored.ObjectMeta.DeepCopy()}
	stale.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
	stale.SetResourceVersion("stale")

	err := m.migrateDependent(context.Background(), stale)

	require.NoError(t, err)
	require.Len(t, patched, 2)
	assert.Equal(t, "stale", patched[0])
	assert.NotEqual(t, "stale", patched[1], "the retry should use the object read again")
	got := &corev1.Secret{}
	err = c.Get(context.Background(), client.ObjectKeyFromObject(stored), got)
	require.NoError(t, err)
	assert.Equal(t, []metav1.OwnerReference{migratedOwner("K8sInstallerConfig", "installer")}, got.OwnerReferences)
}

func TestMigrateDependent_NotFoundIsSkipped(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).Build()
	m := &Migrator{
		Reader: c,
		Client: c,
	}
	gone := &metav1.PartialObjectMetadata{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       nsA,
			Name:            "gone",
			OwnerReferences: []metav1.OwnerReference{legacyOwner("K8sInstallerConfig", "installer")},
		},
	}
	gone.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))

	err := m.migrateDependent(context.Background(), gone)

	require.NoError(t, err)
}

func TestBYOHCRDs_MatchCRDBases(t *testing.T) {
	crds := readCRDs(t, finalCRDDir)
	want := make([]CRD, 0, len(crds))
	for _, crd := range crds {
		want = append(want, CRD{
			Name:      crd.Name,
			Kind:      crd.Spec.Names.Kind,
			HasStatus: crd.Spec.Versions[0].Subresources != nil && crd.Spec.Versions[0].Subresources.Status != nil,
		})
	}

	assert.ElementsMatch(t, want, BYOHCRDs)
}

func TestRun_MigratesLegacyObjects(t *testing.T) {
	env := startLegacyEnv(t)
	createLegacyObjects(t, env)
	c := installFinalCRDs(t, env, withUnservedV1beta1)

	err := newMigrator(c).Start(t.Context())

	require.NoError(t, err)
	assertStoredVersions(t, c, BYOHCRDs)
	assertObjectsMigrated(t, c)
	assertTypedStatusUpdates(t, c)
	assertStoredAtV1beta2(t, env, c)
}

func TestRun_IsIdempotent(t *testing.T) {
	env := startLegacyEnv(t)
	createLegacyObjects(t, env)
	c := installFinalCRDs(t, env, withUnservedV1beta1)
	err := newMigrator(c).Start(t.Context())
	require.NoError(t, err)

	base, err := client.NewWithWatch(env, client.Options{Scheme: newScheme(t)})
	require.NoError(t, err)
	writes := 0
	counting := interceptor.NewClient(base, interceptor.Funcs{
		Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			writes++
			return cl.Update(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			writes++
			return cl.Patch(ctx, obj, p, opts...)
		},
		SubResourceUpdate: func(ctx context.Context, cl client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			writes++
			return cl.SubResource(sub).Update(ctx, obj, opts...)
		},
		SubResourcePatch: func(ctx context.Context, cl client.Client, sub string, obj client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
			writes++
			return cl.SubResource(sub).Patch(ctx, obj, p, opts...)
		},
	})
	second := &Migrator{
		Reader:     base,
		Client:     counting,
		CRDs:       BYOHCRDs,
		Dependents: DependentKinds,
	}

	err = second.Start(t.Context())

	require.NoError(t, err)
	assert.Equal(t, 0, writes)
}

func TestRun_ResumesAfterPartialMigration(t *testing.T) {
	env := startLegacyEnv(t)
	createLegacyObjects(t, env)
	c := installFinalCRDs(t, env, withUnservedV1beta1)
	byoHosts := crdByKind(t, kindByoHost)
	host := &unstructured.Unstructured{}
	host.SetGroupVersionKind(infrav1.GroupVersion.WithKind(kindByoHost))
	err := c.Get(t.Context(), client.ObjectKey{Namespace: nsA, Name: "host"}, host)
	require.NoError(t, err)
	err = newMigrator(c).migrateObject(t.Context(), byoHosts, host)
	require.NoError(t, err)

	err = newMigrator(c).Start(t.Context())

	require.NoError(t, err)
	assertStoredVersions(t, c, BYOHCRDs)
	assertObjectsMigrated(t, c)
	assertTypedStatusUpdates(t, c)
	assertStoredAtV1beta2(t, env, c)
}

func TestRun_SkipsMissingCRD(t *testing.T) {
	env := startLegacyEnv(t)
	deleteCRD(t, env, agentUpgrade)
	createLegacyObjects(t, env)
	c := installFinalCRDs(t, env, withUnservedV1beta1)

	err := newMigrator(c).Start(t.Context())

	require.NoError(t, err)
	installed := make([]CRD, 0, len(BYOHCRDs))
	for _, crd := range BYOHCRDs {
		if crd.Name != agentUpgrade {
			installed = append(installed, crd)
		}
	}
	assertStoredVersions(t, c, installed)
	assertObjectsMigrated(t, c)
	missing := &apiextensionsv1.CustomResourceDefinition{}
	err = c.Get(t.Context(), client.ObjectKey{Name: agentUpgrade}, missing)
	assert.True(t, apierrors.IsNotFound(err))
}

func TestRun_MigratesTerminatingObject(t *testing.T) {
	env := startLegacyEnv(t)
	legacy := newLegacyClient(t, env)
	createNamespace(t, legacy, nsA)
	machine := newObject(kindByoMachine, nsA, "terminating")
	machine.SetAPIVersion(legacyGroup + "/v1beta1")
	machine.SetFinalizers([]string{"test.byoh/hold"})
	createWithStatus(t, legacy, machine, map[string]any{
		"ready":      true,
		"conditions": []any{legacyCondition("BYOHostReady", "True", "", "")},
	})
	err := legacy.Delete(t.Context(), machine)
	require.NoError(t, err)
	c := installFinalCRDs(t, env, withUnservedV1beta1)

	err = newMigrator(c).Start(t.Context())

	require.NoError(t, err)
	assertStoredVersions(t, c, BYOHCRDs)
	got := &infrav1.ByoMachine{}
	err = c.Get(t.Context(), client.ObjectKey{Namespace: nsA, Name: "terminating"}, got)
	require.NoError(t, err)
	assert.NotNil(t, got.DeletionTimestamp)
	assert.Equal(t, []string{"test.byoh/hold"}, got.Finalizers)
	want := []metav1.Condition{migratedCondition(infrav1.BYOHostReady, metav1.ConditionTrue)}
	assert.Equal(t, want, got.Status.Conditions)
	assertStoredAtV1beta2(t, env, c)
}

func TestRun_MigratesMoreThanOnePage(t *testing.T) {
	env := startLegacyEnv(t)
	legacy := newLegacyClient(t, env)
	createNamespace(t, legacy, nsA)
	for i := range listPageSize + 1 {
		template := newObject(kindByoClusterTemplate, nsA, fmt.Sprintf("template-%d", i))
		template.SetAPIVersion(legacyGroup + "/v1beta1")
		template.Object["spec"] = map[string]any{
			"template": map[string]any{"spec": map[string]any{}},
		}
		err := legacy.Create(t.Context(), template)
		require.NoError(t, err)
	}
	c := installFinalCRDs(t, env, withUnservedV1beta1)

	err := newMigrator(c).Start(t.Context())

	require.NoError(t, err)
	assertStoredVersions(t, c, BYOHCRDs)
	assertStoredAtV1beta2(t, env, c)
}

// TestStubRemoval_FailsWithoutMigration shows that the reads in
// assertStoredAtV1beta2 fail for an object still stored as v1beta1.
func TestStubRemoval_FailsWithoutMigration(t *testing.T) {
	env := startLegacyEnv(t)
	createLegacyObjects(t, env)
	c := installFinalCRDs(t, env, withUnservedV1beta1)
	for _, crd := range BYOHCRDs {
		def := &apiextensionsv1.CustomResourceDefinition{}
		err := c.Get(t.Context(), client.ObjectKey{Name: crd.Name}, def)
		require.NoError(t, err)
		patch := client.MergeFrom(def.DeepCopy())
		def.Status.StoredVersions = []string{infrav1.GroupVersion.Version}
		err = c.Status().Patch(t.Context(), def, patch)
		require.NoError(t, err)
	}
	updateCRDs(t, env, func(*apiextensionsv1.CustomResourceDefinition) {})

	host := &infrav1.ByoHost{}
	var err error
	require.Eventually(t, func() bool {
		err = c.Get(t.Context(), client.ObjectKey{Namespace: nsA, Name: "host"}, host)
		return err != nil
	}, waitTimeout, waitTick)
	assert.Contains(t, err.Error(), "invalid group/version")
}

// withUnservedV1beta1 mirrors config/crd/patches/unserved_v1beta1.yaml.
func withUnservedV1beta1(crd *apiextensionsv1.CustomResourceDefinition) {
	crd.Spec.Versions = append(crd.Spec.Versions, apiextensionsv1.CustomResourceDefinitionVersion{
		Name:    "v1beta1",
		Served:  false,
		Storage: false,
		Schema: &apiextensionsv1.CustomResourceValidation{
			OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
				Type:                   "object",
				XPreserveUnknownFields: new(true),
			},
		},
	})
}

func newMigrator(c client.Client) *Migrator {
	return &Migrator{
		Reader:     c,
		Client:     c,
		CRDs:       BYOHCRDs,
		Dependents: DependentKinds,
	}
}

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	err := clientgoscheme.AddToScheme(s)
	require.NoError(t, err)
	err = apiextensionsv1.AddToScheme(s)
	require.NoError(t, err)
	err = infrav1.AddToScheme(s)
	require.NoError(t, err)
	return s
}

// startLegacyEnv starts an API server with the BYOH CRDs as they were before
// v1beta2, so objects can be stored as v1beta1.
func startLegacyEnv(t *testing.T) *rest.Config {
	t.Helper()
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{legacyCRDDir},
		ErrorIfCRDPathMissing: true,
	}
	// Turn off CRD validation ratcheting, which would let the migrator's
	// writes through with fields the v1beta2 schema rejects. The gate is
	// locked on from 1.33, so emulate 1.32, the oldest version we run on.
	env.ControlPlane.GetAPIServer().Configure().
		Append("emulated-version", "1.32").
		Append("feature-gates", "CRDValidationRatcheting=false")
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() {
		err := env.Stop()
		assert.NoError(t, err)
	})
	return cfg
}

func newLegacyClient(t *testing.T, cfg *rest.Config) client.Client {
	t.Helper()
	c, err := client.New(cfg, client.Options{Scheme: newScheme(t)})
	require.NoError(t, err)
	return c
}

func readCRDs(t *testing.T, dir string) []*apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	crds := make([]*apiextensionsv1.CustomResourceDefinition, 0, len(entries))
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)
		crd := &apiextensionsv1.CustomResourceDefinition{}
		err = yaml.UnmarshalStrict(data, crd)
		require.NoError(t, err)
		crds = append(crds, crd)
	}
	return crds
}

func crdByKind(t *testing.T, kind string) CRD {
	t.Helper()
	for _, crd := range BYOHCRDs {
		if crd.Kind == kind {
			return crd
		}
	}
	require.FailNow(t, "no BYOH CRD for kind", kind)
	return CRD{}
}

func deleteCRD(t *testing.T, cfg *rest.Config, name string) {
	t.Helper()
	c := newLegacyClient(t, cfg)
	crd := &apiextensionsv1.CustomResourceDefinition{}
	crd.Name = name
	err := c.Delete(t.Context(), crd)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		err := c.Get(t.Context(), client.ObjectKey{Name: name}, crd)
		return apierrors.IsNotFound(err)
	}, waitTimeout, waitTick)
}

// updateCRDs replaces each installed BYOH CRD's spec with the one from
// config/crd/bases, passed through patch, the way an upgrade would. It
// updates the CRDs in place, since deleting a CRD deletes its objects. It
// returns the CRDs it updated.
func updateCRDs(t *testing.T, cfg *rest.Config, patch func(*apiextensionsv1.CustomResourceDefinition)) []*apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	c := newLegacyClient(t, cfg)
	var updated []*apiextensionsv1.CustomResourceDefinition
	for _, crd := range readCRDs(t, finalCRDDir) {
		patch(crd)
		existing := &apiextensionsv1.CustomResourceDefinition{}
		err := c.Get(t.Context(), client.ObjectKey{Name: crd.Name}, existing)
		if apierrors.IsNotFound(err) {
			continue
		}
		require.NoError(t, err)
		existing.Spec = crd.Spec
		err = c.Update(t.Context(), existing)
		require.NoError(t, err)
		updated = append(updated, existing)
	}
	return updated
}

// installFinalCRDs moves the installed BYOH CRDs from the legacy specs to
// the ones in config/crd/bases, passed through patch. It returns once every
// kind is served at v1beta2, which the legacy specs don't serve.
func installFinalCRDs(t *testing.T, cfg *rest.Config, patch func(*apiextensionsv1.CustomResourceDefinition)) client.Client {
	t.Helper()
	updated := updateCRDs(t, cfg, patch)

	// A client built before the update caches the old discovery, so build a
	// new one on each try.
	var final client.Client
	require.Eventually(t, func() bool {
		cl, err := client.New(cfg, client.Options{Scheme: newScheme(t)})
		if err != nil {
			return false
		}
		for _, crd := range updated {
			list := &unstructured.UnstructuredList{}
			list.SetGroupVersionKind(infrav1.GroupVersion.WithKind(crd.Spec.Names.Kind + "List"))
			if err := cl.List(t.Context(), list); err != nil {
				return false
			}
		}
		final = cl
		return true
	}, waitTimeout, waitTick)
	return final
}

// removeUnservedV1beta1 installs the CRDs from config/crd/bases without the
// v1beta1 stub, as the follow-up release will. The same update adds a
// printer column, and it returns once every CRD's table shows that column,
// so requests after it are served from the new spec.
func removeUnservedV1beta1(t *testing.T, cfg *rest.Config) client.Client {
	t.Helper()
	const marker = "StubRemoved"
	updated := updateCRDs(t, cfg, func(crd *apiextensionsv1.CustomResourceDefinition) {
		crd.Spec.Versions[0].AdditionalPrinterColumns = append(crd.Spec.Versions[0].AdditionalPrinterColumns, apiextensionsv1.CustomResourceColumnDefinition{
			Name:     marker,
			Type:     "string",
			JSONPath: ".metadata.name",
		})
	})

	httpClient, err := rest.HTTPClientFor(cfg)
	require.NoError(t, err)
	for _, crd := range updated {
		// The default namespace holds no BYOH objects, but the API server
		// still fails the list while any object is stored as v1beta1.
		url := fmt.Sprintf("%s/apis/%s/namespaces/default/%s", strings.TrimSuffix(cfg.Host, "/"), infrav1.GroupVersion, crd.Spec.Names.Plural)
		require.Eventually(t, func() bool {
			req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
			if reqErr != nil {
				return false
			}
			req.Header.Set("Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
			resp, doErr := httpClient.Do(req)
			if doErr != nil {
				return false
			}
			defer resp.Body.Close()
			table := &metav1.Table{}
			if decodeErr := json.NewDecoder(resp.Body).Decode(table); decodeErr != nil {
				return false
			}
			return slices.ContainsFunc(table.ColumnDefinitions, func(col metav1.TableColumnDefinition) bool {
				return col.Name == marker
			})
		}, waitTimeout, waitTick, "%s: the list fails while any object is still stored as v1beta1", crd.Name)
	}

	c, err := client.New(cfg, client.Options{Scheme: newScheme(t)})
	require.NoError(t, err)
	return c
}

func newObject(kind, namespace, name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(infrav1.GroupVersion.WithKind(kind))
	obj.SetNamespace(namespace)
	obj.SetName(name)
	return obj
}

// migratedCondition is the condition the migrator makes of a legacy condition
// with no reason, created by legacyCondition.
func migratedCondition(condType string, status metav1.ConditionStatus) metav1.Condition {
	return metav1.Condition{
		Type:    condType,
		Status:  status,
		Reason:  infrav1.MigratedFromV1beta1Reason,
		Message: "",
		// metav1.Time decodes into the local time zone.
		LastTransitionTime: metav1.NewTime(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC).Local()),
	}
}

// legacyOwner is an owner reference to the BYOH object kind/name at v1beta1.
func legacyOwner(kind, name string) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: legacyGroup + "/v1beta1",
		Kind:       kind,
		Name:       name,
		UID:        types.UID(name + "-uid"),
	}
}

// migratedOwner is legacyOwner(kind, name) after the migration.
func migratedOwner(kind, name string) metav1.OwnerReference {
	owner := legacyOwner(kind, name)
	owner.APIVersion = infrav1.GroupVersion.String()
	return owner
}

func legacyCondition(condType, status, reason, message string) map[string]any {
	cond := map[string]any{
		"type":               condType,
		"status":             status,
		"lastTransitionTime": "2026-01-01T00:00:00Z",
	}
	if reason != "" {
		cond["reason"] = reason
		cond["severity"] = "Warning"
	}
	if message != "" {
		cond["message"] = message
	}
	return cond
}

func createNamespace(t *testing.T, c client.Client, name string) {
	t.Helper()
	ns := &unstructured.Unstructured{}
	ns.SetAPIVersion("v1")
	ns.SetKind("Namespace")
	ns.SetName(name)
	err := c.Create(t.Context(), ns)
	require.NoError(t, err)
}

// createWithStatus creates obj and then writes status through the status
// subresource, which ignores status on create.
func createWithStatus(t *testing.T, c client.Client, obj *unstructured.Unstructured, status map[string]any) {
	t.Helper()
	err := c.Create(t.Context(), obj)
	require.NoError(t, err)
	obj.Object["status"] = status
	err = c.Status().Update(t.Context(), obj)
	require.NoError(t, err)
}

// createLegacyObjects stores BYOH objects as v1beta1 with the status shapes
// found on live management clusters.
func createLegacyObjects(t *testing.T, cfg *rest.Config) {
	t.Helper()
	c := newLegacyClient(t, cfg)
	legacy := func(kind, namespace, name string, spec map[string]any) *unstructured.Unstructured {
		obj := newObject(kind, namespace, name)
		obj.SetAPIVersion(legacyGroup + "/v1beta1")
		obj.Object["spec"] = spec
		return obj
	}
	for _, ns := range []string{nsA, nsB} {
		createNamespace(t, c, ns)
		createWithStatus(t, c, legacy(kindByoHost, ns, "host", map[string]any{}), map[string]any{
			"conditions": []any{
				legacyCondition(infrav1.AgentConnected, "True", "", ""),
				legacyCondition(infrav1.K8sComponentsInstallationSucceeded, "True", "", ""),
				legacyCondition("Stale", "False", "R", ""),
			},
		})
		createWithStatus(t, c, legacy(kindByoMachine, ns, "machine", map[string]any{}), map[string]any{
			"ready": true,
			"conditions": []any{
				legacyCondition(infrav1.BYOHostReady, "True", "", ""),
				legacyCondition(infrav1.K8sNodeBootstrapSucceeded, "True", "", ""),
				legacyCondition("Stale", "False", "R", ""),
			},
		})
	}
	createWithStatus(t, c, legacy(kindByoCluster, nsA, "cluster", map[string]any{}), map[string]any{
		"ready": true,
		"failureDomains": map[string]any{
			"az1": map[string]any{"controlPlane": true},
		},
		"conditions": []any{legacyCondition("Ready", "True", "", "")},
	})
	installer := legacy("K8sInstallerConfig", nsA, "installer", map[string]any{
		"bundleRepo": "repo",
		"bundleType": "k8s",
	})
	installer.SetOwnerReferences([]metav1.OwnerReference{legacyOwner(kindByoMachine, "machine")})
	createWithStatus(t, c, installer, map[string]any{
		"ready": true,
	})
	for name, owner := range map[string]metav1.OwnerReference{
		secretWithBYOHOwner:  legacyOwner("K8sInstallerConfig", "installer"),
		secretWithOtherOwner: otherOwner,
	} {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:       nsA,
				Name:            name,
				OwnerReferences: []metav1.OwnerReference{owner},
			},
		}
		err := c.Create(t.Context(), secret)
		require.NoError(t, err)
	}
	// Typed v1beta1 clients serialize an unset template metadata as {}.
	err := c.Create(t.Context(), legacy(kindByoClusterTemplate, nsA, "template", map[string]any{
		"template": map[string]any{
			"metadata": map[string]any{},
			"spec":     map[string]any{},
		},
	}))
	require.NoError(t, err)
}

func assertStoredVersions(t *testing.T, c client.Client, crds []CRD) {
	t.Helper()
	for _, crd := range crds {
		def := &apiextensionsv1.CustomResourceDefinition{}
		err := c.Get(t.Context(), client.ObjectKey{Name: crd.Name}, def)
		require.NoError(t, err)
		assert.Equal(t, []string{"v1beta2"}, def.Status.StoredVersions, crd.Name)
	}
}

// assertObjectsMigrated checks the objects createLegacyObjects made.
func assertObjectsMigrated(t *testing.T, c client.Client) {
	t.Helper()
	ctx := t.Context()

	stale := metav1.Condition{
		Type:    "Stale",
		Status:  metav1.ConditionFalse,
		Reason:  "R",
		Message: "",
		// metav1.Time decodes into the local time zone.
		LastTransitionTime: metav1.NewTime(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC).Local()),
	}
	wantHost := []metav1.Condition{
		migratedCondition(infrav1.AgentConnected, metav1.ConditionTrue),
		migratedCondition(infrav1.K8sComponentsInstallationSucceeded, metav1.ConditionTrue),
		stale,
	}
	wantMachine := []metav1.Condition{
		migratedCondition(infrav1.BYOHostReady, metav1.ConditionTrue),
		migratedCondition(infrav1.K8sNodeBootstrapSucceeded, metav1.ConditionTrue),
		stale,
	}
	for _, ns := range []string{nsA, nsB} {
		host := &infrav1.ByoHost{}
		err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "host"}, host)
		require.NoError(t, err)
		assert.Equal(t, wantHost, host.Status.Conditions)

		machine := &infrav1.ByoMachine{}
		err = c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "machine"}, machine)
		require.NoError(t, err)
		assert.Equal(t, wantMachine, machine.Status.Conditions)

		raw := newObject(kindByoMachine, ns, "machine")
		err = c.Get(ctx, client.ObjectKeyFromObject(raw), raw)
		require.NoError(t, err)
		_, found, err := unstructured.NestedFieldNoCopy(raw.Object, "status", "ready")
		require.NoError(t, err)
		assert.False(t, found)
	}

	cluster := &infrav1.ByoCluster{}
	err := c.Get(ctx, client.ObjectKey{Namespace: nsA, Name: "cluster"}, cluster)
	require.NoError(t, err)
	assert.Equal(t, []metav1.Condition{migratedCondition("Ready", metav1.ConditionTrue)}, cluster.Status.Conditions)
	assert.Empty(t, cluster.Status.FailureDomains)

	installer := &infrav1.K8sInstallerConfig{}
	err = c.Get(ctx, client.ObjectKey{Namespace: nsA, Name: "installer"}, installer)
	require.NoError(t, err)
	assert.True(t, installer.Status.Ready)
	assert.Equal(t, []metav1.OwnerReference{migratedOwner(kindByoMachine, "machine")}, installer.OwnerReferences)

	secret := &corev1.Secret{}
	err = c.Get(ctx, client.ObjectKey{Namespace: nsA, Name: secretWithBYOHOwner}, secret)
	require.NoError(t, err)
	assert.Equal(t, []metav1.OwnerReference{migratedOwner("K8sInstallerConfig", "installer")}, secret.OwnerReferences)

	err = c.Get(ctx, client.ObjectKey{Namespace: nsA, Name: secretWithOtherOwner}, secret)
	require.NoError(t, err)
	assert.Equal(t, []metav1.OwnerReference{otherOwner}, secret.OwnerReferences)

	template := newObject(kindByoClusterTemplate, nsA, "template")
	err = c.Get(ctx, client.ObjectKeyFromObject(template), template)
	require.NoError(t, err)
	_, found, err := unstructured.NestedFieldNoCopy(template.Object, "spec", "template", "metadata")
	require.NoError(t, err)
	assert.False(t, found)
}

// assertTypedStatusUpdates checks that a controller can write status after
// the migration, which the v1beta2 schema rejects on legacy conditions.
func assertTypedStatusUpdates(t *testing.T, c client.Client) {
	t.Helper()
	ctx := t.Context()
	ready := metav1.Condition{
		Type:    infrav1.BYOHostReady,
		Status:  metav1.ConditionTrue,
		Reason:  "Ready",
		Message: "",
	}
	for _, ns := range []string{nsA, nsB} {
		host := &infrav1.ByoHost{}
		err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "host"}, host)
		require.NoError(t, err)
		meta.SetStatusCondition(&host.Status.Conditions, ready)
		err = c.Status().Update(ctx, host)
		require.NoError(t, err)

		machine := &infrav1.ByoMachine{}
		err = c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "machine"}, machine)
		require.NoError(t, err)
		meta.SetStatusCondition(&machine.Status.Conditions, ready)
		err = c.Status().Update(ctx, machine)
		require.NoError(t, err)
	}

	cluster := &infrav1.ByoCluster{}
	err := c.Get(ctx, client.ObjectKey{Namespace: nsA, Name: "cluster"}, cluster)
	require.NoError(t, err)
	meta.SetStatusCondition(&cluster.Status.Conditions, ready)
	err = c.Status().Update(ctx, cluster)
	require.NoError(t, err)
}

// assertStoredAtV1beta2 lists every BYOH object, removes the v1beta1 stub
// and reads each object back. The API server can only decode an object
// stored as v1beta1 while v1beta1 is in spec.versions, so a read fails for
// any object the migrator didn't rewrite.
func assertStoredAtV1beta2(t *testing.T, cfg *rest.Config, c client.Client) {
	t.Helper()
	var objects []*unstructured.Unstructured
	for _, crd := range BYOHCRDs {
		def := &apiextensionsv1.CustomResourceDefinition{}
		err := c.Get(t.Context(), client.ObjectKey{Name: crd.Name}, def)
		if apierrors.IsNotFound(err) {
			continue
		}
		require.NoError(t, err)
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(infrav1.GroupVersion.WithKind(crd.Kind + "List"))
		err = c.List(t.Context(), list)
		require.NoError(t, err, crd.Name)
		for i := range list.Items {
			objects = append(objects, newObject(crd.Kind, list.Items[i].GetNamespace(), list.Items[i].GetName()))
		}
	}
	require.NotEmpty(t, objects)

	c = removeUnservedV1beta1(t, cfg)
	for _, obj := range objects {
		err := c.Get(t.Context(), client.ObjectKeyFromObject(obj), obj)
		assert.NoError(t, err, "%s %s", obj.GetKind(), client.ObjectKeyFromObject(obj))
	}
}
