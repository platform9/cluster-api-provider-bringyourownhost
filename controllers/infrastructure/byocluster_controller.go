// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"reflect"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pkg/errors"
	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	clusterutilv1 "sigs.k8s.io/cluster-api/util"
	v1beta1conditions "sigs.k8s.io/cluster-api/util/conditions/deprecated/v1beta1"
	"sigs.k8s.io/cluster-api/util/patch"
	"sigs.k8s.io/cluster-api/util/paused"
)

// DefaultAPIEndpointPort default port for the API endpoint
const DefaultAPIEndpointPort int32 = 6443

var (
	clusterControlledType     = &infrav1.ByoCluster{}
	clusterControlledTypeName = reflect.TypeOf(clusterControlledType).Elem().Name()
	clusterControlledTypeGVK  = infrav1.GroupVersion.WithKind(clusterControlledTypeName)
)

// ByoClusterReconciler reconciles a ByoCluster object
type ByoClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byoclusters,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byoclusters/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byoclusters/finalizers,verbs=update
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters;clusters/status,verbs=get;list;watch

// Reconcile handles the byo cluster reconciliations
func (r *ByoClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	// Get the ByoCluster resource for this request.
	byoCluster := &infrav1.ByoCluster{}
	if err := r.Get(ctx, req.NamespacedName, byoCluster); err != nil {
		if apierrors.IsNotFound(err) {
			logger.V(4).Info("ByoCluster not found, won't reconcile", "key", req.NamespacedName)
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, err
	}

	// Fetch the CAPI Cluster.
	cluster, err := clusterutilv1.GetOwnerCluster(ctx, r.Client, byoCluster.ObjectMeta)
	if err != nil {
		return reconcile.Result{}, err
	}
	if cluster == nil {
		logger.Info("Waiting for Cluster Controller to set OwnerRef on ByoCluster")
		return reconcile.Result{}, nil
	}

	// Create the patch helper before EnsurePausedCondition, which may update the
	// Paused condition in memory without patching it.
	patchHelper, err := patch.NewHelper(byoCluster, r.Client)
	if err != nil {
		return reconcile.Result{}, errors.Wrapf(
			err,
			"failed to init patch helper for %s %s/%s",
			byoCluster.GroupVersionKind(),
			byoCluster.Namespace,
			byoCluster.Name)
	}

	// The requeue result is ignored so this reconcile proceeds once unpaused.
	isPaused, _, err := paused.EnsurePausedCondition(ctx, r.Client, cluster, byoCluster)
	if err != nil {
		return reconcile.Result{}, err
	}

	// Always issue a patch when exiting this function so changes to the
	// resource are patched back to the API server.
	defer func() {
		if err := patchByoCluster(ctx, patchHelper, byoCluster, isPaused); err != nil {
			logger.Error(err, "failed to patch ByoCluster")
			if reterr == nil {
				reterr = err
			}
		}
	}()

	if isPaused {
		logger.V(4).Info("ByoCluster or linked Cluster is paused")
		return reconcile.Result{}, nil
	}

	// Handle deleted clusters
	if !byoCluster.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, byoCluster)
	}

	// Handle non-deleted clusters
	return r.reconcileNormal(ctx, byoCluster)
}

func patchByoCluster(ctx context.Context, patchHelper *patch.Helper, byoCluster *infrav1.ByoCluster, isPaused bool) error {
	// A paused ByoCluster keeps the conditions it had before it was paused.
	if !isPaused {
		// Always update the readyCondition by summarizing the state of other conditions.
		// A step counter is added to represent progress during the provisioning process (instead we are hiding it during the deletion process).
		v1beta1conditions.SetSummary(byoCluster,
			v1beta1conditions.WithStepCounterIf(byoCluster.DeletionTimestamp.IsZero()),
		)
		setByoClusterReady(byoCluster)
	}

	// Patch the object, ignoring conflicts on the conditions owned by this controller.
	return patchHelper.Patch(
		ctx,
		byoCluster,
		patch.WithOwnedV1Beta1Conditions{Conditions: []clusterv1.ConditionType{
			clusterv1.ReadyV1Beta1Condition,
		}},
		patch.WithOwnedConditions{Conditions: []string{
			clusterv1.ReadyCondition,
			clusterv1.PausedCondition,
		}},
	)
}

// GetByoMachinesInCluster gets a cluster's ByoMachine resources.
func GetByoMachinesInCluster(
	ctx context.Context,
	controllerClient client.Client,
	namespace, clusterName string) ([]*infrav1.ByoMachine, error) {

	labels := map[string]string{clusterv1.ClusterNameLabel: clusterName}
	machineList := &infrav1.ByoMachineList{}

	if err := controllerClient.List(
		ctx, machineList,
		client.InNamespace(namespace),
		client.MatchingLabels(labels)); err != nil {
		return nil, err
	}

	machines := make([]*infrav1.ByoMachine, len(machineList.Items))
	for i := range machineList.Items {
		machines[i] = &machineList.Items[i]
	}

	return machines, nil
}

func (r ByoClusterReconciler) reconcileDelete(ctx context.Context, byoCluster *infrav1.ByoCluster) (reconcile.Result, error) {
	logger := log.FromContext(ctx)

	byoMachines, err := GetByoMachinesInCluster(ctx, r.Client, byoCluster.Namespace, byoCluster.Name)
	if err != nil {
		return reconcile.Result{}, errors.Wrapf(err,
			"unable to list ByoMachines part of ByoCluster %s/%s", byoCluster.Namespace, byoCluster.Name)
	}

	if len(byoMachines) > 0 {
		logger.Info("Waiting for ByoMachines to be deleted", "count", len(byoMachines))
		return reconcile.Result{RequeueAfter: 10 * time.Second}, nil
	}
	// Cluster is deleted so remove the finalizer.
	controllerutil.RemoveFinalizer(byoCluster, infrav1.ClusterFinalizer)

	return ctrl.Result{}, nil
}

func (r ByoClusterReconciler) reconcileNormal(ctx context.Context, byoCluster *infrav1.ByoCluster) (reconcile.Result, error) {
	// If the ByoCluster doesn't have our finalizer, add it.
	controllerutil.AddFinalizer(byoCluster, infrav1.ClusterFinalizer)

	if byoCluster.Spec.ControlPlaneEndpoint.Port == 0 {
		byoCluster.Spec.ControlPlaneEndpoint.Port = DefaultAPIEndpointPort
	}

	byoCluster.Status.Ready = true //nolint: staticcheck // SA1019: deprecated field, still read by Cluster API under the v1beta1 contract
	byoCluster.Status.Initialization = &infrav1.ByoClusterInitialization{Provisioned: true}

	return reconcile.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *ByoClusterReconciler) SetupWithManager(ctx context.Context, mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		// Watch the controlled, infrastructure resource.
		For(clusterControlledType).
		// Watch the CAPI resource that owns this infrastructure resource.
		Watches(
			&clusterv1.Cluster{},
			handler.EnqueueRequestsFromMapFunc(clusterutilv1.ClusterToInfrastructureMapFunc(ctx, infrav1.GroupVersion.WithKind(clusterControlledTypeGVK.Kind), mgr.GetClient(), &infrav1.ByoCluster{})),
		).
		Complete(r)
}
