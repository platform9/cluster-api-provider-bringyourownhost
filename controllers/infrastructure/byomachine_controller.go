// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/cluster-api/controllers/clustercache"
	"sigs.k8s.io/cluster-api/controllers/external"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/collections"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/patch"
	"sigs.k8s.io/cluster-api/util/predicates"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/go-logr/logr"
	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/annotations"
	"sigs.k8s.io/cluster-api/util/paused"
)

const (
	// ProviderIDPrefix prefix for provider id
	ProviderIDPrefix = "byoh://"
	// ProviderIDSuffixLength length of provider id suffix
	ProviderIDSuffixLength = 6
	// RequeueForbyohost requeue delay for byoh host
	RequeueForbyohost = 10 * time.Second
	// RequeueInstallerConfigTime requeue delay for installer config
	RequeueInstallerConfigTime = 10 * time.Second
)

var (
	// ErrMultipleByoHostsAttached is the error for a ByoMachine that more than one
	// ByoHost is attached to.
	ErrMultipleByoHostsAttached = errors.New("more than one ByoHost is attached")
)

// ByoMachineReconciler reconciles a ByoMachine object
type ByoMachineReconciler struct {
	client.Client
	Scheme       *runtime.Scheme
	ClusterCache clustercache.ClusterCache
	Recorder     record.EventRecorder

	// APIReader reads host-scoped Roles straight from the API server. A cached
	// client would start an informer on every Role in the cluster.
	APIReader client.Reader
}

//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byomachines,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byomachines/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byomachines/finalizers,verbs=update
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byohosts,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byohosts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=*,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters;machines,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines;machines/status,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machinesets;machinedeployments,verbs=get
// +kubebuilder:rbac:groups=controlplane.cluster.x-k8s.io,resources=kubeadmcontrolplanes,verbs=get
// +kubebuilder:rbac:groups="",resources=events,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// TODO(user): Modify the Reconcile function to compare the state specified by
// the ByoMachine object against the actual cluster state, and then
// perform operations to make the cluster state reflect the state specified by
// the user.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.8.3/pkg/reconcile

// Reconcile handles ByoMachine events
// nolint: gocyclo, funlen
func (r *ByoMachineReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconcile request received")

	// Fetch the ByoMachine instance
	byoMachine := &infrav1.ByoMachine{}
	err := r.Get(ctx, req.NamespacedName, byoMachine)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Fetch the Machine
	machine, err := util.GetOwnerMachine(ctx, r.Client, byoMachine.ObjectMeta)
	if err != nil {
		logger.Error(err, "failed to get Owner Machine")
		return ctrl.Result{}, err
	}

	if machine == nil {
		logger.Info("Waiting for Machine Controller to set OwnerRef on ByoMachine")
		return ctrl.Result{}, nil
	}

	// Fetch the Cluster
	cluster, err := util.GetClusterFromMetadata(ctx, r.Client, byoMachine.ObjectMeta)
	if err != nil {
		logger.Error(err, "ByoMachine owner Machine is missing cluster label or cluster does not exist")
		return ctrl.Result{}, err
	}

	if cluster == nil {
		logger.Info(fmt.Sprintf("Please associate this machine with a cluster using the label %s: <name of cluster>", clusterv1.ClusterNameLabel))
		return ctrl.Result{}, nil
	}
	logger = logger.WithValues("cluster", cluster.Name)

	byoCluster := &infrav1.ByoCluster{}
	infraClusterName := client.ObjectKey{
		Namespace: byoMachine.Namespace,
		Name:      cluster.Spec.InfrastructureRef.Name,
	}

	if err = r.Get(ctx, infraClusterName, byoCluster); err != nil {
		logger.Error(err, "failed to get infra cluster")
		return ctrl.Result{}, nil
	}

	// EnsurePausedCondition patches the object itself, so it runs before the deferred
	// patch helper takes its snapshot. Otherwise the two patches would diff against each other.
	// The returned requeue flag is ignored: the call updates byoMachine in place, so this
	// reconcile can proceed instead of waiting for the event its own patch produces.
	isPaused, _, err := paused.EnsurePausedCondition(ctx, r.Client, cluster, byoMachine)
	if err != nil {
		return ctrl.Result{}, err
	}

	helper, err := patch.NewHelper(byoMachine, r.Client)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("init patch helper for ByoMachine %s/%s: %w", byoMachine.Namespace, byoMachine.Name, err)
	}
	defer func() {
		errs := []error{reterr}
		// A paused machine keeps the Ready it had before it was paused.
		if !isPaused {
			if readyErr := setByoMachineReady(byoMachine); readyErr != nil {
				errs = append(errs, readyErr)
			}
		}
		ownedConditions := []string{infrav1.BYOHostReady, clusterv1.ReadyCondition, clusterv1.PausedCondition}
		if patchErr := helper.Patch(ctx, byoMachine, patch.WithOwnedConditions{Conditions: ownedConditions}); patchErr != nil {
			errs = append(errs, fmt.Errorf("patch ByoMachine %s/%s: %w", byoMachine.Namespace, byoMachine.Name, patchErr))
		}
		reterr = kerrors.NewAggregate(errs)
	}()

	// Fetch the BYOHosts which are attached to this machine, if any
	attachedHosts, err := r.FetchAttachedByoHosts(ctx, byoMachine.Name, byoMachine.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	deleting := !byoMachine.DeletionTimestamp.IsZero()
	if len(attachedHosts) > 1 && !deleting {
		return ctrl.Result{}, r.multipleAttachedError(byoMachine, attachedHosts)
	}
	var refByoHost *infrav1.ByoHost
	if len(attachedHosts) > 0 {
		refByoHost = attachedHosts[0]
	}
	if refByoHost != nil {
		logger = logger.WithValues("BYOHost", refByoHost.Name)
	}

	// Create the machine scope
	machineScope, err := newByoMachineScope(byoMachineScopeParams{
		Client:     r.Client,
		Cluster:    cluster,
		Machine:    machine,
		ByoCluster: byoCluster,
		ByoMachine: byoMachine,
		ByoHost:    refByoHost,
	})
	if err != nil {
		return ctrl.Result{}, err
	}

	// Return early if the object or Cluster is paused
	if isPaused {
		logger.Info("byoMachine or linked Cluster is marked as paused. Won't reconcile")
		if machineScope.ByoHost != nil {
			if err = r.setPausedConditionForByoHost(ctx, machineScope, true); err != nil {
				logger.Error(err, "cannot set paused annotation for byohost")
			}
		}
		return ctrl.Result{}, nil
	}

	// Handle deleted machines
	if deleting {
		return r.reconcileDelete(ctx, machineScope, attachedHosts)
	}

	// Handle non-deleted machines
	return r.reconcileNormal(ctx, machineScope)
}

// FetchAttachedByoHosts returns the ByoHosts in the machine's namespace that
// have its attached label. Attaching writes the label and the status machine
// reference separately, so a host whose status write failed still belongs to
// the machine.
func (r *ByoMachineReconciler) FetchAttachedByoHosts(ctx context.Context, byomachineName, byomachineNamespace string) ([]*infrav1.ByoHost, error) {
	logger := log.FromContext(ctx)
	logger.Info("Fetching the attached ByoHosts")

	selector := labels.NewSelector()
	byohostLabels, _ := labels.NewRequirement(infrav1.AttachedByoMachineLabel, selection.Equals, []string{generateSafeLabelValue(byomachineNamespace, byomachineName)})
	selector = selector.Add(*byohostLabels)
	hostsList := &infrav1.ByoHostList{}
	err := r.List(
		ctx,
		hostsList,
		&client.ListOptions{LabelSelector: selector, Namespace: byomachineNamespace},
	)
	if err != nil {
		return nil, fmt.Errorf("list ByoHosts attached to ByoMachine %s/%s: %w", byomachineNamespace, byomachineName, err)
	}

	attached := make([]*infrav1.ByoHost, 0, len(hostsList.Items))
	for i := range hostsList.Items {
		attached = append(attached, &hostsList.Items[i])
	}

	return attached, nil
}

func (r *ByoMachineReconciler) reconcileDelete(ctx context.Context, machineScope *byoMachineScope, attachedHosts []*infrav1.ByoHost) (reconcile.Result, error) {
	logger := log.FromContext(ctx).WithValues("cluster", machineScope.Cluster.Name)
	logger.Info("Deleting ByoMachine")
	for _, host := range attachedHosts {
		// Add annotation to trigger host cleanup
		logger.Info("Releasing ByoHost", "byohost", host.Name)
		machineScope.ByoHost = host
		if err := r.markHostForCleanup(ctx, machineScope); err != nil {
			return ctrl.Result{}, err
		}
		r.Recorder.Eventf(host, corev1.EventTypeNormal, "ByoHostReleaseSucceeded", "ByoHost Released by %s", machineScope.ByoMachine.Name)
		r.Recorder.Eventf(machineScope.ByoMachine, corev1.EventTypeNormal, "ByoHostReleaseSucceeded", "Released ByoHost %s", host.Name)
	}

	controllerutil.RemoveFinalizer(machineScope.ByoMachine, infrav1.MachineFinalizer)
	return reconcile.Result{}, nil
}

//nolint:gocyclo // sequential early-return steps, one per condition of the machine
func (r *ByoMachineReconciler) reconcileNormal(ctx context.Context, machineScope *byoMachineScope) (reconcile.Result, error) {
	logger := log.FromContext(ctx).WithValues("cluster", machineScope.Cluster.Name)
	logger.Info("Reconciling ByoMachine")

	controllerutil.AddFinalizer(machineScope.ByoMachine, infrav1.MachineFinalizer)

	if machineScope.ByoHost != nil {
		// if there is already byohost associated with it, make sure the paused status of byohost is false
		if err := r.resumeByoHost(ctx, machineScope); err != nil {
			logger.Error(err, "Resume byohost failed")
			return ctrl.Result{}, err
		}
	}

	if machineScope.ByoMachine.Spec.InstallerRef != nil {
		if err := r.createInstallerConfig(ctx, machineScope); err != nil {
			logger.Error(err, "create installer config failed")
			return ctrl.Result{}, err
		}
	}

	if !ptr.Deref(machineScope.Cluster.Status.Initialization.InfrastructureProvisioned, false) {
		logger.Info("Cluster infrastructure is not ready yet")
		conditions.Set(machineScope.ByoMachine, metav1.Condition{
			Type:   infrav1.BYOHostReady,
			Status: metav1.ConditionFalse,
			Reason: infrav1.WaitingForClusterInfrastructureReason,
		})
		return reconcile.Result{}, nil
	}

	if machineScope.Machine.Spec.Bootstrap.DataSecretName == nil {
		logger.Info("Bootstrap Data Secret not available yet")
		conditions.Set(machineScope.ByoMachine, metav1.Condition{
			Type:   infrav1.BYOHostReady,
			Status: metav1.ConditionFalse,
			Reason: infrav1.WaitingForBootstrapDataSecretReason,
		})
		return reconcile.Result{}, nil
	}

	// If there is not yet an byoHost for this byoMachine,
	// then pick one from the host capacity pool
	if machineScope.ByoHost == nil {
		logger.Info("Attempting host reservation")
		if res, err := r.attachByoHost(ctx, machineScope); err != nil {
			return res, err
		}
		conditions.Set(machineScope.ByoMachine, metav1.Condition{
			Type:   infrav1.BYOHostReady,
			Status: metav1.ConditionFalse,
			Reason: infrav1.InstallationSecretNotAvailableReason,
		})
		r.Recorder.Eventf(machineScope.ByoHost, corev1.EventTypeNormal, "ByoHostAttachSucceeded", "Attached to ByoMachine %s", machineScope.ByoMachine.Name)
		r.Recorder.Eventf(machineScope.ByoMachine, corev1.EventTypeNormal, "ByoHostAttachSucceeded", "Attached ByoHost %s", machineScope.ByoHost.Name)
	}

	// The Role names the Secrets before the ByoHost spec does, so the agent never
	// reads a name it may not get. Running on every reconcile restores a rule that
	// someone removed.
	if err := r.grantHostSecrets(ctx, machineScope, machineScope.ByoHost); err != nil {
		return ctrl.Result{}, err
	}

	if machineScope.ByoMachine.Status.HostInfo == (infrav1.HostInfo{}) {
		machineScope.ByoMachine.Status.HostInfo = machineScope.ByoHost.Status.HostDetails
	}

	if machineScope.ByoMachine.Spec.InstallerRef != nil && machineScope.ByoHost.Spec.InstallationSecret == nil {
		res, err := r.setInstallationSecretForByoHost(ctx, machineScope)
		if err != nil {
			logger.Error(err, "failed to set installation secret on byohost")
			return res, err
		}
		if res.RequeueAfter > 0 {
			return res, nil
		}
	}

	if machineScope.ByoMachine.Spec.InstallerRef != nil && machineScope.ByoHost.Spec.UninstallationSecret == nil {
		res, err := r.setUninstallationSecretForByoHost(ctx, machineScope)
		if err != nil {
			logger.Error(err, "failed to set uninstallation secret on byohost")
			return res, err
		}
		if res.RequeueAfter > 0 {
			return res, nil
		}
	}

	logger.Info("Updating Node with ProviderID")
	return r.updateNodeProviderID(ctx, machineScope)
}

func (r *ByoMachineReconciler) updateNodeProviderID(ctx context.Context, machineScope *byoMachineScope) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("cluster", machineScope.Cluster.Name)
	remoteClient, err := r.getRemoteClient(ctx, machineScope.ByoMachine)
	if err != nil {
		logger.Error(err, "failed to get remote client")
		return ctrl.Result{}, err
	}

	providerID, err := r.setNodeProviderID(ctx, remoteClient, machineScope.ByoHost)
	if err != nil {
		logger.Error(err, "failed to set node providerID")
		r.Recorder.Eventf(machineScope.ByoMachine, corev1.EventTypeWarning, "SetNodeProviderFailed", "Node %s does not exist", machineScope.ByoHost.Name)
		return ctrl.Result{}, err
	}

	machineScope.ByoMachine.Spec.ProviderID = providerID
	machineScope.ByoMachine.Status.Initialization = &infrav1.ByoMachineInitialization{Provisioned: true}
	conditions.Set(machineScope.ByoMachine, metav1.Condition{
		Type:   infrav1.BYOHostReady,
		Status: metav1.ConditionTrue,
		Reason: infrav1.BYOHostReadyReason,
	})
	r.Recorder.Eventf(machineScope.ByoMachine, corev1.EventTypeNormal, "NodeProvisionedSucceeded", "Provisioned Node %s", machineScope.ByoHost.Name)
	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *ByoMachineReconciler) SetupWithManager(ctx context.Context, mgr ctrl.Manager) error {
	var (
		controlledType     = &infrav1.ByoMachine{}
		controlledTypeName = reflect.TypeOf(controlledType).Elem().Name()
		controlledTypeGVK  = infrav1.GroupVersion.WithKind(controlledTypeName)
	)
	logger := ctrl.LoggerFrom(ctx)
	ClusterToByoMachines := r.ClusterToByoMachines(logger)

	return ctrl.NewControllerManagedBy(mgr).
		For(controlledType).
		Watches(
			&infrav1.ByoHost{},
			handler.EnqueueRequestsFromMapFunc(ByoHostToByoMachineMapFunc(controlledTypeGVK)),
		).
		// Watch the CAPI resource that owns this infrastructure resource
		Watches(
			&clusterv1.Machine{},
			handler.EnqueueRequestsFromMapFunc(util.MachineToInfrastructureMapFunc(controlledTypeGVK)),
		).
		Watches(
			&clusterv1.Cluster{},
			handler.EnqueueRequestsFromMapFunc(ClusterToByoMachines),
			// ClusterUnpausedAndInfrastructureProvisioned is deprecated in favor of
			// ClusterPausedTransitionsOrInfrastructureProvisioned, but the two differ on Create events
			// (this one requires infra to already be provisioned at creation) -- swapping needs its
			// own behavioral verification, so it's deferred rather than done in a dependency bump.
			builder.WithPredicates(predicates.ClusterUnpausedAndInfrastructureProvisioned(mgr.GetScheme(), ctrl.LoggerFrom(ctx))), //nolint:staticcheck
		).
		Complete(r)
}

// ClusterToByoMachines is a handler.ToRequestsFunc to be used to enqeue requests for reconciliation
// of ByoMachines
func (r *ByoMachineReconciler) ClusterToByoMachines(logger logr.Logger) handler.MapFunc {
	return func(ctx context.Context, o client.Object) []ctrl.Request {
		c, ok := o.(*clusterv1.Cluster)
		if !ok {
			errMsg := fmt.Sprintf("Expected a Cluster but got a %T", o)
			logger.Error(errors.New(errMsg), errMsg)
			return nil
		}

		logger = logger.WithValues("objectMapper", "ClusterToByoMachines", "namespace", c.Namespace, "Cluster", c.Name)

		// Don't handle deleted clusters
		if !c.DeletionTimestamp.IsZero() {
			logger.Info("Cluster has a deletion timestamp, skipping mapping.")
			return nil
		}

		clusterLabels := map[string]string{clusterv1.ClusterNameLabel: c.Name}
		byoMachineList := &infrav1.ByoMachineList{}
		if err := r.List(ctx, byoMachineList, client.InNamespace(c.Namespace), client.MatchingLabels(clusterLabels)); err != nil {
			logger.Error(err, "Failed to get ByoMachine, skipping mapping.")
			return nil
		}

		result := make([]ctrl.Request, 0, len(byoMachineList.Items))
		for i := range byoMachineList.Items {
			logger.WithValues("byoMachine", byoMachineList.Items[i].Name)
			logger.Info("Adding ByoMachine to reconciliation request.")
			result = append(result, ctrl.Request{NamespacedName: client.ObjectKey{Namespace: byoMachineList.Items[i].Namespace, Name: byoMachineList.Items[i].Name}})
		}
		return result
	}
}

// setNodeProviderID patches the provider id to the node using
// client pointing to workload cluster
func (r *ByoMachineReconciler) setNodeProviderID(ctx context.Context, remoteClient client.Client, host *infrav1.ByoHost) (string, error) {
	// The bootstrap templates register the Node under the ByoHost name.
	node := &corev1.Node{}
	key := client.ObjectKey{Name: host.Name}
	err := remoteClient.Get(ctx, key, node)
	if err != nil {
		return "", err
	}

	if node.Spec.ProviderID != "" {
		var match bool
		match, err = regexp.MatchString(fmt.Sprintf("%s%s/.+", ProviderIDPrefix, host.Name), node.Spec.ProviderID)
		if err != nil {
			return "", err
		}
		if match {
			return node.Spec.ProviderID, nil
		}
		return "", errors.New("invalid format for node.Spec.ProviderID")
	}

	helper, err := patch.NewHelper(node, remoteClient)
	if err != nil {
		return "", err
	}

	node.Spec.ProviderID = fmt.Sprintf("%s%s/%s", ProviderIDPrefix, host.Name, util.RandomString(ProviderIDSuffixLength))

	return node.Spec.ProviderID, helper.Patch(ctx, node)
}

func (r *ByoMachineReconciler) getRemoteClient(ctx context.Context, byoMachine *infrav1.ByoMachine) (client.Client, error) {
	cluster, err := util.GetClusterFromMetadata(ctx, r.Client, byoMachine.ObjectMeta)
	if err != nil {
		return nil, err
	}
	remoteClient, err := r.ClusterCache.GetClient(ctx, util.ObjectKey(cluster))
	if err != nil {
		return nil, err
	}

	return remoteClient, nil
}

func (r *ByoMachineReconciler) setPausedConditionForByoHost(ctx context.Context, machineScope *byoMachineScope, isPaused bool) error {
	helper, err := patch.NewHelper(machineScope.ByoHost, r.Client)
	if err != nil {
		return err
	}

	if isPaused {
		desired := map[string]string{
			clusterv1.PausedAnnotation: "",
		}
		annotations.AddAnnotations(machineScope.ByoHost, desired)
	} else {
		delete(machineScope.ByoHost.Annotations, clusterv1.PausedAnnotation)
	}

	return helper.Patch(ctx, machineScope.ByoHost)
}

func (r *ByoMachineReconciler) resumeByoHost(ctx context.Context, machineScope *byoMachineScope) error {
	if err := r.setPausedConditionForByoHost(ctx, machineScope, false); err != nil {
		return err
	}
	return r.restoreMachineRef(ctx, machineScope)
}

// restoreMachineRef sets status.machineRef again after clusterctl move dropped it.
// Hosts without a matching bootstrap annotation are skipped, with a machineRef
// the agent would install k8s again on a live node.
func (r *ByoMachineReconciler) restoreMachineRef(ctx context.Context, machineScope *byoMachineScope) error {
	byoHost := machineScope.ByoHost
	if byoHost.Status.MachineRef != nil {
		return nil
	}
	if byoHost.Annotations[infrav1.K8sBootstrappedForAnnotation] != byoHost.Labels[infrav1.AttachedByoMachineLabel] {
		r.Recorder.Eventf(machineScope.ByoMachine, corev1.EventTypeWarning, "MachineRefNotRestored", "ByoHost %s has no matching %s annotation", byoHost.Name, infrav1.K8sBootstrappedForAnnotation)
		return nil
	}
	helper, err := patch.NewHelper(machineScope.ByoHost, r.Client)
	if err != nil {
		return err
	}
	machineScope.ByoHost.Status.MachineRef = &corev1.ObjectReference{
		APIVersion: machineScope.ByoMachine.APIVersion,
		Kind:       machineScope.ByoMachine.Kind,
		Namespace:  machineScope.ByoMachine.Namespace,
		Name:       machineScope.ByoMachine.Name,
		UID:        machineScope.ByoMachine.UID,
	}
	// clusterctl doesn't move this secret, reconcileNormal sets it again
	byoHost.Spec.UninstallationSecret = nil
	log.FromContext(ctx).Info("Restored machine reference on byohost", "byohost", machineScope.ByoHost.Name)
	return helper.Patch(ctx, machineScope.ByoHost)
}

func (r *ByoMachineReconciler) getInstallerConfigAndHelper(ctx context.Context, machineScope *byoMachineScope) (*unstructured.Unstructured, *patch.Helper, ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("cluster", machineScope.Cluster.Name)
	installerConfig, ready, err := r.getInstallerConfigAndStatus(ctx, machineScope)
	if err != nil {
		return installerConfig, nil, ctrl.Result{}, err
	}
	if !ready {
		logger.Info("Installer config is not ready, requeuing")
		// installer config controller waits for this reason, after a move nothing else sets it
		conditions.Set(machineScope.ByoMachine, metav1.Condition{
			Type:   infrav1.BYOHostReady,
			Status: metav1.ConditionFalse,
			Reason: infrav1.InstallationSecretNotAvailableReason,
		})
		return installerConfig, nil, ctrl.Result{RequeueAfter: RequeueInstallerConfigTime}, nil
	}

	helper, err := patch.NewHelper(machineScope.ByoHost, r.Client)
	if err != nil {
		return installerConfig, nil, ctrl.Result{}, err
	}
	return installerConfig, helper, ctrl.Result{}, nil
}

// multipleAttachedError returns ErrMultipleByoHostsAttached for byoMachine. The
// reconcile cannot pick a host and retries with backoff, so it also records a
// warning event on the machine that names the hosts and the remedy.
func (r *ByoMachineReconciler) multipleAttachedError(byoMachine *infrav1.ByoMachine, hosts []*infrav1.ByoHost) error {
	names := make([]string, 0, len(hosts))
	for _, host := range hosts {
		names = append(names, host.Name)
	}

	r.Recorder.Eventf(byoMachine, corev1.EventTypeWarning, "MultipleByoHostsAttached",
		"ByoHosts %s are attached to this ByoMachine. Remove the label %s from all but one",
		strings.Join(names, ", "), infrav1.AttachedByoMachineLabel)

	return fmt.Errorf("%w to ByoMachine %s/%s: %s", ErrMultipleByoHostsAttached, byoMachine.Namespace, byoMachine.Name, strings.Join(names, ", "))
}

// grantHostSecrets lets host read the Secrets of machineScope and no others: the
// Machine bootstrap Secret and the installation and uninstallation Secrets in
// the installer config status. It never takes names from the ByoHost spec,
// because the host can write it.
func (r *ByoMachineReconciler) grantHostSecrets(ctx context.Context, machineScope *byoMachineScope, host *infrav1.ByoHost) error {
	names := []string{*machineScope.Machine.Spec.Bootstrap.DataSecretName}
	if machineScope.ByoMachine.Spec.InstallerRef != nil {
		installerConfig, err := r.getInstallerConfig(ctx, machineScope.ByoMachine)
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("list Secrets of ByoMachine %q for ByoHost %q: get installer config: %w", machineScope.ByoMachine.Name, host.Name, err)
		}
		if err == nil {
			for _, field := range []string{"installationSecret", "uninstallationSecret"} {
				name, found, fieldErr := unstructured.NestedString(installerConfig.Object, "status", field, "name")
				if fieldErr != nil {
					return fmt.Errorf("list Secrets of ByoMachine %q for ByoHost %q: read status.%s of installer config %s: %w", machineScope.ByoMachine.Name, host.Name, field, installerConfig.GetName(), fieldErr)
				}
				if found {
					names = append(names, name)
				}
			}
		}
	}

	err := setHostSecretAccess(ctx, r.APIReader, r.Client, host, names, nil)
	if err != nil {
		return fmt.Errorf("set Secret access of ByoHost %q: %w", host.Name, err)
	}

	return nil
}

func (r *ByoMachineReconciler) setInstallationSecretForByoHost(ctx context.Context, machineScope *byoMachineScope) (ctrl.Result, error) {
	installerConfig, helper, result, err := r.getInstallerConfigAndHelper(ctx, machineScope)
	if (err != nil || result != ctrl.Result{}) {
		return result, err
	}
	secret, found, err := unstructured.NestedFieldNoCopy(installerConfig.Object, "status", "installationSecret")
	if err != nil {
		return ctrl.Result{}, err
	}
	if !found {
		return ctrl.Result{}, fmt.Errorf("installation secret not set on ready installerconfig %s %s", installerConfig.GetKind(), installerConfig.GetName())
	}
	secretRef := &corev1.ObjectReference{}
	if err = runtime.DefaultUnstructuredConverter.FromUnstructured(secret.(map[string]interface{}), secretRef); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to convert unstructured field, %s", err.Error())
	}
	machineScope.ByoHost.Spec.InstallationSecret = secretRef
	return ctrl.Result{}, helper.Patch(ctx, machineScope.ByoHost)
}

func (r *ByoMachineReconciler) setUninstallationSecretForByoHost(ctx context.Context, machineScope *byoMachineScope) (ctrl.Result, error) {
	// the ByoHost controller deletes the secret of a host without a machineRef
	if machineScope.ByoHost.Status.MachineRef == nil {
		return ctrl.Result{}, nil
	}
	installerConfig, helper, result, err := r.getInstallerConfigAndHelper(ctx, machineScope)
	if (err != nil || result != ctrl.Result{}) {
		return result, err
	}
	secret, found, err := unstructured.NestedFieldNoCopy(installerConfig.Object, "status", "uninstallationSecret")
	if err != nil {
		return ctrl.Result{}, err
	}
	if !found {
		return ctrl.Result{}, fmt.Errorf("uninstallation secret not set on ready installerconfig %s %s", installerConfig.GetKind(), installerConfig.GetName())
	}
	secretRef := &corev1.ObjectReference{}
	if err = runtime.DefaultUnstructuredConverter.FromUnstructured(secret.(map[string]interface{}), secretRef); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to convert unstructured uninstallationSecret, %s", err.Error())
	}
	machineScope.ByoHost.Spec.UninstallationSecret = secretRef
	return ctrl.Result{}, helper.Patch(ctx, machineScope.ByoHost)
}

func (r *ByoMachineReconciler) getInstallerConfigAndStatus(ctx context.Context, machineScope *byoMachineScope) (*unstructured.Unstructured, bool, error) {
	installerConfig, err := r.getInstallerConfig(ctx, machineScope.ByoMachine)
	if err != nil {
		return nil, false, err
	}
	ready, err := external.IsReady(installerConfig)
	if err != nil {
		return installerConfig, false, err
	}
	return installerConfig, ready, nil
}

func (r *ByoMachineReconciler) attachByoHost(ctx context.Context, machineScope *byoMachineScope) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("cluster", machineScope.Cluster.Name)
	var selector labels.Selector
	var err error
	if machineScope.ByoHost != nil {
		return ctrl.Result{}, nil
	}

	hostsList := &infrav1.ByoHostList{}
	// LabelSelector filter for byohosts
	if machineScope.ByoMachine.Spec.Selector != nil {
		selector, err = metav1.LabelSelectorAsSelector(machineScope.ByoMachine.Spec.Selector)
		if err != nil {
			logger.Error(err, "Label Selector as selector failed")
			return ctrl.Result{}, err
		}
	} else {
		selector = labels.NewSelector()
	}

	byohostLabels, _ := labels.NewRequirement(clusterv1.ClusterNameLabel, selection.DoesNotExist, nil)
	selector = selector.Add(*byohostLabels)

	err = r.List(ctx, hostsList, &client.ListOptions{
		LabelSelector: selector,
		Namespace:     machineScope.ByoMachine.Namespace,
	})
	if err != nil {
		logger.Error(err, "failed to list byohosts")
		return ctrl.Result{RequeueAfter: RequeueForbyohost}, err
	}
	if len(hostsList.Items) == 0 {
		logger.Info("No hosts found, waiting..")
		r.Recorder.Eventf(machineScope.ByoMachine, corev1.EventTypeWarning, "ByoHostSelectionFailed", "No available ByoHost")
		conditions.Set(machineScope.ByoMachine, metav1.Condition{
			Type:   infrav1.BYOHostReady,
			Status: metav1.ConditionFalse,
			Reason: infrav1.BYOHostsUnavailableReason,
		})
		return ctrl.Result{RequeueAfter: RequeueForbyohost}, errors.New("no hosts found")
	}
	// TODO- Needs smarter logic
	host := hostsList.Items[0]

	byohostHelper, err := patch.NewHelper(&host, r.Client)
	if err != nil {
		logger.Error(err, "Creating patch helper failed")
	}

	host.Status.MachineRef = &corev1.ObjectReference{
		APIVersion: machineScope.ByoMachine.APIVersion,
		Kind:       machineScope.ByoMachine.Kind,
		Namespace:  machineScope.ByoMachine.Namespace,
		Name:       machineScope.ByoMachine.Name,
		UID:        machineScope.ByoMachine.UID,
	}
	// Set the cluster Label
	hostLabels := host.Labels
	if hostLabels == nil {
		hostLabels = make(map[string]string)
	}
	hostLabels[clusterv1.ClusterNameLabel] = machineScope.ByoMachine.Labels[clusterv1.ClusterNameLabel]
	attachedByoMachineLabelValue := generateSafeLabelValue(machineScope.ByoMachine.Namespace, machineScope.ByoMachine.Name)
	hostLabels[infrav1.AttachedByoMachineLabel] = attachedByoMachineLabelValue
	host.Labels = hostLabels

	host.Spec.BootstrapSecret = &corev1.ObjectReference{
		Kind:      "Secret",
		Namespace: machineScope.ByoMachine.Namespace,
		Name:      *machineScope.Machine.Spec.Bootstrap.DataSecretName,
	}
	if host.Annotations == nil {
		host.Annotations = make(map[string]string)
	}
	host.Annotations[infrav1.EndPointIPAnnotation] = machineScope.Cluster.Spec.ControlPlaneEndpoint.Host
	host.Annotations[infrav1.K8sVersionAnnotation] = strings.Split(machineScope.Machine.Spec.Version, "+")[0]
	host.Annotations[infrav1.BundleLookupBaseRegistryAnnotation] = machineScope.ByoCluster.Spec.BundleLookupBaseRegistry

	err = byohostHelper.Patch(ctx, &host)
	if err != nil {
		logger.Error(err, "failed to patch byohost")
		return ctrl.Result{}, err
	}

	// A failed patch must not leave a grant behind, so the grant follows it.
	err = r.grantHostSecrets(ctx, machineScope, &host)
	if err != nil {
		return ctrl.Result{}, err
	}
	logger.Info("Successfully attached Byohost", "byohost", host.Name)
	machineScope.ByoHost = &host
	return ctrl.Result{}, nil
}

// ByoHostToByoMachineMapFunc returns a handler.ToRequestsFunc that watches for
// Machine events and returns reconciliation requests for an infrastructure provider object
func ByoHostToByoMachineMapFunc(gvk schema.GroupVersionKind) handler.MapFunc {
	return func(_ context.Context, o client.Object) []reconcile.Request {
		h, ok := o.(*infrav1.ByoHost)
		if !ok {
			return nil
		}
		if h.Status.MachineRef == nil {
			// TODO, we can enqueue byomachine which providerID is nil to get better performance than requeue
			return nil
		}

		gk := gvk.GroupKind()
		// Return early if the GroupKind doesn't match what we expect
		byomachineGK := h.Status.MachineRef.GroupVersionKind().GroupKind()
		if gk != byomachineGK {
			return nil
		}

		return []reconcile.Request{
			{
				NamespacedName: client.ObjectKey{
					Namespace: h.Status.MachineRef.Namespace,
					Name:      h.Status.MachineRef.Name,
				},
			},
		}
	}
}

// hostDecision says whether a deleted Machine's ByoHost keeps its cluster
// reservation label, so the Machine replacing it can reuse the host, or is
// released from the cluster. reason is logged to show which signal decided.
type hostDecision struct {
	keep   bool
	reason string
}

func keepHost(reason string) hostDecision    { return hostDecision{keep: true, reason: reason} }
func releaseHost(reason string) hostDecision { return hostDecision{reason: reason} }

const (
	reasonClusterDeleting          = "ClusterDeleting"
	reasonMachineDeploymentDeleted = "MachineDeploymentDeleted"
	reasonNoControllingOwner       = "NoControllingOwner"
	reasonOwnerDeleted             = "OwnerDeleted"
	reasonOwnerScaledDown          = "OwnerScaledDown"
	reasonRemediation              = "Remediation"
	reasonNotUpToDate              = "NotUpToDate"
	reasonOldMachineSetRevision    = "OldMachineSetRevision"
	reasonOwnerReplicasUnset       = "OwnerReplicasUnset"
	reasonReplacementCreated       = "ReplacementCreated"
	reasonBelowDesiredReplicas     = "BelowDesiredReplicas"
)

func (r *ByoMachineReconciler) markHostForCleanup(ctx context.Context, machineScope *byoMachineScope) error {
	logger := log.FromContext(ctx).WithValues("cluster", machineScope.Cluster.Name)
	helper, _ := patch.NewHelper(machineScope.ByoHost, r.Client)

	decision, err := r.decideHost(ctx, machineScope)
	if err != nil {
		return fmt.Errorf("failed to determine whether the machine is being replaced or released: %w", err)
	}

	if machineScope.ByoHost.Annotations == nil {
		machineScope.ByoHost.Annotations = map[string]string{}
	}
	machineScope.ByoHost.Annotations[infrav1.HostCleanupAnnotation] = ""

	if decision.keep {
		logger.Info("Machine is being replaced, keeping cluster reservation label on ByoHost", "byohost", machineScope.ByoHost.Name, "reason", decision.reason)
	} else {
		logger.Info("Releasing ByoHost from cluster", "byohost", machineScope.ByoHost.Name, "reason", decision.reason)
		delete(machineScope.ByoHost.Labels, infrav1.ClusterLabel)
		delete(machineScope.ByoHost.Labels, infrav1.ClusterLabelCP)
	}

	return helper.Patch(ctx, machineScope.ByoHost)
}

// decideHost keeps the ByoHost's cluster reservation label when the Machine is
// being deleted so that its owner can replace it (rollout, upgrade,
// remediation, manual delete), and releases the host for a real release:
// cluster or node pool deleted, owner scaled down, or no owner to recreate it.
// It uses only CAPI state, never maxSurge or upgrade annotations. See KAAP-2639.
func (r *ByoMachineReconciler) decideHost(ctx context.Context, machineScope *byoMachineScope) (hostDecision, error) {
	machine := machineScope.Machine

	if !machineScope.Cluster.DeletionTimestamp.IsZero() {
		return releaseHost(reasonClusterDeleting), nil
	}
	var md *unstructured.Unstructured
	if mdName, ok := machine.Labels[clusterv1.MachineDeploymentNameLabel]; ok {
		var err error
		md, err = r.getUnstructured(ctx, clusterv1.GroupVersion.WithKind("MachineDeployment"), machine.Namespace, mdName)
		if apierrors.IsNotFound(err) {
			return releaseHost(reasonMachineDeploymentDeleted), nil
		}
		if err != nil {
			return hostDecision{}, err
		}
		if md.GetDeletionTimestamp() != nil {
			return releaseHost(reasonMachineDeploymentDeleted), nil
		}
	}

	if collections.IsUnhealthyAndOwnerRemediated(machine) {
		return keepHost(reasonRemediation), nil
	}
	// Set by KCP and, for MachineDeployment workers, by the Machine controller
	// on every Machine a rollout will replace, whatever the maxSurge.
	if conditions.IsFalse(machine, clusterv1.MachineUpToDateCondition) {
		return keepHost(reasonNotUpToDate), nil
	}
	return r.decideFromOwner(ctx, machineScope, md)
}

// decideFromOwner checks whether the Machine's controlling owner (MachineSet
// or control plane) will recreate it. md is the Machine's MachineDeployment,
// or nil if it has none.
func (r *ByoMachineReconciler) decideFromOwner(ctx context.Context, machineScope *byoMachineScope, md *unstructured.Unstructured) (hostDecision, error) {
	machine := machineScope.Machine
	ownerRef := metav1.GetControllerOf(machine)
	if ownerRef == nil {
		return releaseHost(reasonNoControllingOwner), nil
	}
	gv, err := schema.ParseGroupVersion(ownerRef.APIVersion)
	if err != nil {
		return hostDecision{}, err
	}
	owner, err := r.getUnstructured(ctx, gv.WithKind(ownerRef.Kind), machine.Namespace, ownerRef.Name)
	if apierrors.IsNotFound(err) {
		return releaseHost(reasonOwnerDeleted), nil
	}
	if err != nil {
		return hostDecision{}, err
	}
	if owner.GetDeletionTimestamp() != nil {
		return releaseHost(reasonOwnerDeleted), nil
	}

	// Backs up a stale UpToDate condition: a MachineSet whose revision is not
	// the MachineDeployment's current one is being rolled out.
	if md != nil && ownerRef.Kind == "MachineSet" {
		msRevision := owner.GetAnnotations()[clusterv1.RevisionAnnotation]
		mdRevision := md.GetAnnotations()[clusterv1.RevisionAnnotation]
		if msRevision != "" && mdRevision != "" && msRevision != mdRevision {
			return keepHost(reasonOldMachineSetRevision), nil
		}
	}

	replicas, found, err := unstructured.NestedInt64(owner.Object, "spec", "replicas")
	if err != nil {
		return hostDecision{}, err
	}
	if !found {
		return keepHost(reasonOwnerReplicasUnset), nil
	}
	return r.decideFromSiblings(ctx, machineScope, ownerRef.UID, replicas)
}

// decideFromSiblings tells an owner replacing the Machine apart from one that
// scaled down. A scale-down lowers replicas before deleting and never creates
// a Machine, so a sibling created after this delete started, or fewer live
// Machines than desired, means a replacement.
func (r *ByoMachineReconciler) decideFromSiblings(ctx context.Context, machineScope *byoMachineScope, ownerUID types.UID, replicas int64) (hostDecision, error) {
	machine := machineScope.Machine
	machines := &clusterv1.MachineList{}
	if err := r.List(ctx, machines, client.InNamespace(machine.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: machineScope.Cluster.Name}); err != nil {
		return hostDecision{}, err
	}
	var alive int64
	for i := range machines.Items {
		m := &machines.Items[i]
		if controller := metav1.GetControllerOf(m); controller == nil || controller.UID != ownerUID {
			continue
		}
		if !m.DeletionTimestamp.IsZero() {
			continue
		}
		if machine.DeletionTimestamp != nil && m.CreationTimestamp.After(machine.DeletionTimestamp.Time) {
			return keepHost(reasonReplacementCreated), nil
		}
		alive++
	}
	if alive < replicas {
		return keepHost(reasonBelowDesiredReplicas), nil
	}
	return releaseHost(reasonOwnerScaledDown), nil
}

func (r *ByoMachineReconciler) getUnstructured(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string) (*unstructured.Unstructured, error) {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, obj); err != nil {
		return nil, err
	}
	return obj, nil
}

// installerRefGVK returns the GVK to read the object an installer ref points at.
// A ref in the BYOH group may record an API version that is no longer served, so it
// resolves to the served version. Refs in other groups are used as written.
func installerRefGVK(ref *corev1.ObjectReference) schema.GroupVersionKind {
	gvk := ref.GroupVersionKind()
	if gvk.Group == infrav1.GroupVersion.Group {
		gvk.Version = infrav1.GroupVersion.Version
	}
	return gvk
}

func (r *ByoMachineReconciler) getInstallerConfig(ctx context.Context, byoMachine *infrav1.ByoMachine) (*unstructured.Unstructured, error) {
	installerConfig := &unstructured.Unstructured{}
	gvk := installerRefGVK(byoMachine.Spec.InstallerRef)
	gvk.Kind = strings.ReplaceAll(gvk.Kind, "Template", "")
	installerConfig.SetGroupVersionKind(gvk)
	installerConfigName := client.ObjectKey{
		Namespace: byoMachine.Namespace,
		Name:      byoMachine.Name,
	}
	if err := r.Get(ctx, installerConfigName, installerConfig); err != nil {
		return nil, err
	}
	return installerConfig, nil
}

func (r *ByoMachineReconciler) createInstallerConfig(ctx context.Context, machineScope *byoMachineScope) error {
	logger := log.FromContext(ctx).WithValues("cluster", machineScope.Cluster.Name)
	var (
		installerConfig *unstructured.Unstructured
		err             error
	)
	_, err = r.getInstallerConfig(ctx, machineScope.ByoMachine)
	if err != nil && apierrors.IsNotFound(err) {
		template := &unstructured.Unstructured{}
		template.SetGroupVersionKind(installerRefGVK(machineScope.ByoMachine.Spec.InstallerRef))
		installerTemplateName := client.ObjectKey{
			Namespace: machineScope.ByoMachine.Spec.InstallerRef.Namespace,
			Name:      machineScope.ByoMachine.Spec.InstallerRef.Name,
		}
		if err = r.Get(ctx, installerTemplateName, template); err != nil {
			logger.Error(err, "failed to get installer config template")
			return err
		}
		installerAnnotations := map[string]string{
			infrav1.K8sVersionAnnotation: strings.Split(machineScope.Machine.Spec.Version, "+")[0],
		}
		installerConfig, err = external.GenerateTemplate(&external.GenerateTemplateInput{
			Template:    template,
			TemplateRef: machineScope.ByoMachine.Spec.InstallerRef,
			Namespace:   machineScope.ByoMachine.Namespace,
			Annotations: installerAnnotations,
			ClusterName: machineScope.Cluster.Name,
			OwnerRef:    metav1.NewControllerRef(machineScope.ByoMachine, machineScope.ByoMachine.GroupVersionKind()),
		})
		if err != nil {
			return err
		} else {
			installerConfig.SetName(machineScope.ByoMachine.Name)
			if err = r.Create(ctx, installerConfig); err != nil {
				logger.Error(err, "failed to create installer config")
				return err
			}
		}
	} else if err != nil {
		logger.Error(err, "failed to get installer config")
		return err
	}
	return nil
}

func generateSafeLabelValue(namespace, name string) string {
	originalValue := namespace + "." + name

	if len(originalValue) <= infrav1.MaxK8sLabelValueLength {
		return originalValue
	}

	// Calculate SHA256 hash of the original full value
	hasher := sha256.New()
	hasher.Write([]byte(originalValue))
	hashBytes := hasher.Sum(nil)
	hashSuffix := hex.EncodeToString(hashBytes)[:infrav1.LabelHashLength]

	// Truncate the originalValue to fit with the hash and separator
	prefixToUse := originalValue[:infrav1.MaxLabelPrefixLength]

	return prefixToUse + infrav1.LabelSeparator + hashSuffix
}
