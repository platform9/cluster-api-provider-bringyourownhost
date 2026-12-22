// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/scheme"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	controllers "github.com/platform9/cluster-api-provider-bringyourownhost/controllers/infrastructure"
	"github.com/platform9/cluster-api-provider-bringyourownhost/test/builder"
)

const (
	bcTestNamespace      = "tenant-a"
	bcTestOtherNamespace = "tenant-b"
	bcTestClusterName    = "workload"
	bcTestByoClusterName = "workload-infra"
	bcTestEndpointHost   = "du.example.com"
)

func TestByoClusterReconciler_Reconcile(t *testing.T) {
	testCases := []struct {
		name             string
		host             string
		port             int32
		clusterPaused    bool
		byoClusterPaused bool
		noOwner          bool
		wantPort         int32
		wantFinalizers   []string
		wantProvisioned  bool
	}{
		{
			name:            "host set and port unset",
			host:            bcTestEndpointHost,
			wantPort:        controllers.DefaultAPIEndpointPort,
			wantFinalizers:  []string{infrastructurev1beta1.ClusterFinalizer},
			wantProvisioned: true,
		},
		{
			name:            "host and port set",
			host:            bcTestEndpointHost,
			port:            8443,
			wantPort:        8443,
			wantFinalizers:  []string{infrastructurev1beta1.ClusterFinalizer},
			wantProvisioned: true,
		},
		{
			name:            "no host and port unset",
			wantPort:        0,
			wantFinalizers:  []string{infrastructurev1beta1.ClusterFinalizer},
			wantProvisioned: true,
		},
		{
			name:          "paused Cluster",
			host:          bcTestEndpointHost,
			clusterPaused: true,
		},
		{
			name:             "paused ByoCluster",
			host:             bcTestEndpointHost,
			byoClusterPaused: true,
		},
		{
			name:    "no owner reference",
			host:    bcTestEndpointHost,
			noOwner: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			owner := builder.Cluster(bcTestNamespace, bcTestClusterName).
				WithPausedField(tc.clusterPaused).
				Build()
			byoClusterBuilder := builder.ByoCluster(bcTestNamespace, bcTestByoClusterName)
			if !tc.noOwner {
				byoClusterBuilder = byoClusterBuilder.WithOwnerCluster(owner)
			}
			obj := byoClusterBuilder.Build()
			if tc.byoClusterPaused {
				obj.Annotations = map[string]string{clusterv1.PausedAnnotation: ""}
			}
			obj.Spec.ControlPlaneEndpoint.Host = tc.host
			obj.Spec.ControlPlaneEndpoint.Port = tc.port

			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme.Scheme).
				WithObjects(owner, obj).
				WithStatusSubresource(&infrastructurev1beta1.ByoCluster{}).
				Build()
			r := &controllers.ByoClusterReconciler{Client: fakeClient}

			result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)})
			require.NoError(t, err)
			assert.Equal(t, ctrl.Result{}, result)

			stored := &infrastructurev1beta1.ByoCluster{}
			err = fakeClient.Get(t.Context(), client.ObjectKeyFromObject(obj), stored)
			require.NoError(t, err)
			wantEndpoint := infrastructurev1beta1.APIEndpoint{
				Host: tc.host,
				Port: tc.wantPort,
			}
			assert.Equal(t, wantEndpoint, stored.Spec.ControlPlaneEndpoint)
			assert.Equal(t, tc.wantFinalizers, stored.Finalizers)
			provisioned := stored.Status.Initialization != nil && stored.Status.Initialization.Provisioned
			assert.Equal(t, tc.wantProvisioned, provisioned)
		})
	}
}

func TestByoClusterReconciler_Reconcile_Delete(t *testing.T) {
	testCases := []struct {
		name             string
		machines         []*infrastructurev1beta1.ByoMachine
		clusterPaused    bool
		byoClusterPaused bool
		wantResult       ctrl.Result
		wantGone         bool
	}{
		{
			name: "ByoMachine labeled with the Cluster name",
			machines: []*infrastructurev1beta1.ByoMachine{
				builder.ByoMachine(bcTestNamespace, "machine-").WithClusterLabel(bcTestClusterName).Build(),
			},
			wantResult: ctrl.Result{RequeueAfter: 10 * time.Second},
		},
		{
			name:     "no ByoMachines",
			wantGone: true,
		},
		{
			name: "ByoMachine of another cluster",
			machines: []*infrastructurev1beta1.ByoMachine{
				builder.ByoMachine(bcTestNamespace, "machine-").WithClusterLabel("other-workload").Build(),
			},
			wantGone: true,
		},
		{
			name: "ByoMachine labeled with the ByoCluster name",
			machines: []*infrastructurev1beta1.ByoMachine{
				builder.ByoMachine(bcTestNamespace, "machine-").WithClusterLabel(bcTestByoClusterName).Build(),
			},
			wantGone: true,
		},
		{
			name: "ByoMachine of a same-named cluster in another namespace",
			machines: []*infrastructurev1beta1.ByoMachine{
				builder.ByoMachine(bcTestOtherNamespace, "machine-").WithClusterLabel(bcTestClusterName).Build(),
			},
			wantGone: true,
		},
		{
			name:          "paused Cluster",
			clusterPaused: true,
		},
		{
			name:             "paused ByoCluster",
			byoClusterPaused: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			owner := builder.Cluster(bcTestNamespace, bcTestClusterName).
				WithPausedField(tc.clusterPaused).
				Build()
			obj := builder.ByoCluster(bcTestNamespace, bcTestByoClusterName).
				WithOwnerCluster(owner).
				Build()
			obj.Finalizers = []string{infrastructurev1beta1.ClusterFinalizer}
			obj.DeletionTimestamp = &metav1.Time{Time: time.Now()}
			if tc.byoClusterPaused {
				obj.Annotations = map[string]string{clusterv1.PausedAnnotation: ""}
			}

			objects := []client.Object{owner, obj}
			for _, machine := range tc.machines {
				objects = append(objects, machine.DeepCopy())
			}
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme.Scheme).
				WithObjects(objects...).
				WithStatusSubresource(&infrastructurev1beta1.ByoCluster{}).
				Build()
			r := &controllers.ByoClusterReconciler{Client: fakeClient}

			result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)})
			require.NoError(t, err)
			assert.Equal(t, tc.wantResult, result)

			stored := &infrastructurev1beta1.ByoCluster{}
			err = fakeClient.Get(t.Context(), client.ObjectKeyFromObject(obj), stored)
			// The fake client deletes the object once its last finalizer is removed.
			if tc.wantGone {
				isNotFound := apierrors.IsNotFound(err)
				assert.True(t, isNotFound, "want NotFound, got error %v and finalizers %v", err, stored.Finalizers)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{infrastructurev1beta1.ClusterFinalizer}, stored.Finalizers)
		})
	}
}

func TestByoClusterReconciler_Reconcile_NoControlPlaneEndpoint(t *testing.T) {
	testCases := []struct {
		name        string
		clusterName string
		storedReady bool
	}{
		{
			name:        "new ByoCluster",
			clusterName: "no-endpoint-new",
		},
		{
			name:        "ready ByoCluster without a finalizer",
			clusterName: "no-endpoint-ready",
			storedReady: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			owner := builder.Cluster(defaultNamespace, tc.clusterName).Build()
			err := directClient.Create(t.Context(), owner)
			require.NoError(t, err)

			// A typed ByoCluster serializes an empty controlPlaneEndpoint, so
			// only an unstructured one can be stored without the field.
			obj := &unstructured.Unstructured{}
			obj.SetGroupVersionKind(infrastructurev1beta1.GroupVersion.WithKind("ByoCluster"))
			obj.SetNamespace(defaultNamespace)
			obj.SetName(tc.clusterName + "-infra")
			obj.SetOwnerReferences([]metav1.OwnerReference{
				{
					APIVersion: clusterv1.GroupVersion.String(),
					Kind:       "Cluster",
					Name:       owner.Name,
					UID:        owner.UID,
				},
			})
			err = directClient.Create(t.Context(), obj)
			require.NoError(t, err)

			if tc.storedReady {
				status := map[string]any{
					"ready":          true,
					"initialization": map[string]any{"provisioned": true},
				}
				err = unstructured.SetNestedMap(obj.Object, status, "status")
				require.NoError(t, err)
				err = directClient.Status().Update(t.Context(), obj)
				require.NoError(t, err)
			}

			_, found, err := unstructured.NestedFieldNoCopy(obj.Object, "spec", "controlPlaneEndpoint")
			require.NoError(t, err)
			require.False(t, found, "precondition: no controlPlaneEndpoint stored")
			finalizers := obj.GetFinalizers()
			require.Empty(t, finalizers, "precondition: no finalizer stored")

			r := &controllers.ByoClusterReconciler{Client: directClient}
			_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)})
			require.NoError(t, err)

			stored := &unstructured.Unstructured{}
			stored.SetGroupVersionKind(obj.GroupVersionKind())
			err = directClient.Get(t.Context(), client.ObjectKeyFromObject(obj), stored)
			require.NoError(t, err)
			storedFinalizers := stored.GetFinalizers()
			assert.Equal(t, []string{infrastructurev1beta1.ClusterFinalizer}, storedFinalizers)

			provisioned, _, err := unstructured.NestedBool(stored.Object, "status", "initialization", "provisioned")
			require.NoError(t, err)
			assert.True(t, provisioned)

			_, found, err = unstructured.NestedFieldNoCopy(stored.Object, "spec", "controlPlaneEndpoint")
			require.NoError(t, err)
			assert.False(t, found, "controlPlaneEndpoint should stay absent")
		})
	}
}

func TestByoClusterReconciler_Reconcile_DeleteWaitsForByoMachines(t *testing.T) {
	owner := builder.Cluster(defaultNamespace, "delete-wait").Build()
	err := directClient.Create(t.Context(), owner)
	require.NoError(t, err)

	// The host and finalizer are preset so this test depends only on the
	// delete path.
	obj := builder.ByoCluster(defaultNamespace, "delete-wait-infra").
		WithOwnerCluster(owner).
		Build()
	obj.Spec.ControlPlaneEndpoint.Host = bcTestEndpointHost
	obj.Spec.ControlPlaneEndpoint.Port = controllers.DefaultAPIEndpointPort
	obj.Finalizers = []string{infrastructurev1beta1.ClusterFinalizer}
	err = directClient.Create(t.Context(), obj)
	require.NoError(t, err)

	machine := builder.ByoMachine(defaultNamespace, "delete-wait-machine-").
		WithClusterLabel(owner.Name).
		Build()
	err = directClient.Create(t.Context(), machine)
	require.NoError(t, err)

	err = directClient.Delete(t.Context(), obj)
	require.NoError(t, err)

	r := &controllers.ByoClusterReconciler{Client: directClient}
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)}

	result, err := r.Reconcile(t.Context(), request)
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{RequeueAfter: 10 * time.Second}, result)

	stored := &infrastructurev1beta1.ByoCluster{}
	err = directClient.Get(t.Context(), request.NamespacedName, stored)
	require.NoError(t, err)
	assert.Equal(t, []string{infrastructurev1beta1.ClusterFinalizer}, stored.Finalizers)

	err = directClient.Delete(t.Context(), machine)
	require.NoError(t, err)

	result, err = r.Reconcile(t.Context(), request)
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)

	err = directClient.Get(t.Context(), request.NamespacedName, &infrastructurev1beta1.ByoCluster{})
	isNotFound := apierrors.IsNotFound(err)
	assert.True(t, isNotFound, "want NotFound, got %v", err)
}
