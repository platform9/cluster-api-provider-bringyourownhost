// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta2"
)

// ByoHostReconciler reconciles a ByoHost object
type ByoHostReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// HeartbeatTimeoutPeriod defines the duration after which the agent is
	// considered to be disconnected.  Its value can be overridden at start-up
	// via the --byohostagent-heartbeat-timeout flag in main.go.
	HeartbeatTimeoutPeriod time.Duration
	Recorder               record.EventRecorder

	// APIReader reads host-scoped Roles straight from the API server.
	APIReader client.Reader
}

//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byohosts,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byohosts/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=byohosts/finalizers,verbs=update
//+kubebuilder:rbac:groups=certificates.k8s.io,resources=certificatesigningrequests,verbs=create;get;watch
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;delete
//+kubebuilder:rbac:groups="",resources=events,verbs=create;patch

func (r *ByoHostReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	byoHost := &infrastructurev1beta1.ByoHost{}
	if err := r.Get(ctx, req.NamespacedName, byoHost); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	helper, err := patch.NewHelper(byoHost, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	defer func() {
		if patchErr := helper.Patch(ctx, byoHost); patchErr != nil && reterr == nil {
			reterr = patchErr
		}
	}()

	// Delete the uninstall secret once the agent has completed cleanup.
	// The agent removes the cleanup annotation as its final step, so absence of
	// the annotation combined with no machineRef means the host is fully cleaned up.
	// The uninstall secret has no ownerReference (by design, to survive K8sInstallerConfig
	// deletion), so it must be explicitly deleted here by the manager.
	_, hasCleanupAnnotation := byoHost.GetAnnotations()[infrastructurev1beta1.HostCleanupAnnotation]
	if byoHost.Spec.UninstallationSecret != nil &&
		byoHost.Status.MachineRef == nil &&
		!hasCleanupAnnotation {
		secret := &corev1.Secret{}
		err := r.Get(ctx, types.NamespacedName{
			Name: byoHost.Spec.UninstallationSecret.Name,
			// The host can write this reference, so only its name is used. The
			// Secret is looked up in the ByoHost namespace.
			Namespace: byoHost.Namespace,
		}, secret)
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		if err == nil {
			if delErr := r.Delete(ctx, secret); delErr != nil && !apierrors.IsNotFound(delErr) {
				return ctrl.Result{}, fmt.Errorf("failed to delete uninstallation secret %s: %w", secret.Name, delErr)
			}
			logger.Info("deleted uninstallation secret", "secret", secret.Name)
		}

		// The host is released, so it may no longer read the Secrets of its binding.
		err = r.revokeSecretAccessIfReleased(ctx, byoHost)
		if err != nil {
			return ctrl.Result{}, err
		}

		byoHost.Spec.UninstallationSecret = nil
		logger.Info("cleared uninstallationSecret reference on ByoHost")
	}

	// A host without an installer config has no uninstallation Secret, so the
	// branch above skips it. A released host has no machine reference and no
	// bootstrap Secret reference.
	if byoHost.Status.MachineRef == nil && byoHost.Spec.BootstrapSecret == nil && !hasCleanupAnnotation {
		revokeErr := r.revokeSecretAccessIfReleased(ctx, byoHost)
		if revokeErr != nil {
			return ctrl.Result{}, revokeErr
		}
	}

	r.reconcileHeartbeat(ctx, byoHost)

	logger.Info("Reconcile request received")
	return ctrl.Result{RequeueAfter: r.HeartbeatTimeoutPeriod / 2}, nil
}

// revokeSecretAccessIfReleased removes the Secret rule from the Role of byoHost
// once the host is released. The cached host can predate an attach, so the
// check reads the host from the API server right before the Role write. An
// attach patches the host before it grants the rule, so a grant that lands
// between the read and the write fails the write on a stale Role, and the retry
// reads the attached host and leaves the Role alone.
func (r *ByoHostReconciler) revokeSecretAccessIfReleased(ctx context.Context, byoHost *infrastructurev1beta1.ByoHost) error {
	released := func(ctx context.Context) (bool, error) {
		current := &infrastructurev1beta1.ByoHost{}
		err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(byoHost), current)
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("get ByoHost %q: %w", byoHost.Name, err)
		}

		_, hasCleanupAnnotation := current.GetAnnotations()[infrastructurev1beta1.HostCleanupAnnotation]

		return current.Status.MachineRef == nil && current.Spec.BootstrapSecret == nil && !hasCleanupAnnotation, nil
	}

	err := setHostSecretAccess(ctx, r.APIReader, r.Client, byoHost, nil, released)
	if err != nil {
		return fmt.Errorf("revoke Secret access of ByoHost %q: %w", byoHost.Name, err)
	}

	return nil
}

// lastHeartbeatWriteTime scans for whichever managedFields entry owns the
// status.lastHeartbeatTime field path, since server-side field tracking
// transfers ownership of a field to its most recent writer -- rather than
// matching a specific manager name, so this doesn't depend on knowing the
// agent's client identity in advance.
func lastHeartbeatWriteTime(byoHost *infrastructurev1beta1.ByoHost) *metav1.Time {
	for i := range byoHost.ManagedFields {
		entry := &byoHost.ManagedFields[i]
		if entry.Subresource != "status" || entry.FieldsV1 == nil {
			continue
		}
		var fields struct {
			Status struct {
				LastHeartbeatTime json.RawMessage `json:"f:lastHeartbeatTime"`
			} `json:"f:status"`
		}
		if err := json.Unmarshal(entry.FieldsV1.GetRawBytes(), &fields); err != nil {
			continue
		}
		if fields.Status.LastHeartbeatTime != nil {
			return entry.Time
		}
	}
	return nil
}

// clockSkewWarningThreshold is the minimum |skew| worth logging about.
// Diagnostic only -- liveness no longer depends on clock accuracy (ADR 0001).
const clockSkewWarningThreshold = time.Minute

// clockSkew returns |writeTime - lastHeartbeatTime| and whether it exceeds
// clockSkewWarningThreshold. exceedsThreshold is false if either timestamp
// is unavailable.
func clockSkew(writeTime, lastHeartbeatTime *metav1.Time) (skew time.Duration, exceedsThreshold bool) {
	if writeTime == nil || lastHeartbeatTime == nil {
		return 0, false
	}
	skew = writeTime.Sub(lastHeartbeatTime.Time)
	if skew < 0 {
		skew = -skew
	}
	return skew, skew > clockSkewWarningThreshold
}

// reconcileHeartbeat evaluates whether the host agent's last heartbeat is
// within HeartbeatTimeoutPeriod, sets AgentConnected accordingly, and emits
// an Event only on an actual connect/disconnect transition.
func (r *ByoHostReconciler) reconcileHeartbeat(ctx context.Context, byoHost *infrastructurev1beta1.ByoHost) {
	logger := log.FromContext(ctx)

	wasConnected := conditions.IsTrue(byoHost, infrastructurev1beta1.AgentConnected)
	writeTime := lastHeartbeatWriteTime(byoHost)
	if writeTime != nil && time.Since(writeTime.Time) < r.HeartbeatTimeoutPeriod {
		conditions.Set(byoHost, metav1.Condition{
			Type:   infrastructurev1beta1.AgentConnected,
			Status: metav1.ConditionTrue,
			Reason: infrastructurev1beta1.AgentConnectedReason,
		})
	} else {
		logger.Info("Heartbeat timeout detected", "HeartbeatTimeoutPeriod", r.HeartbeatTimeoutPeriod)
		conditions.Set(byoHost, metav1.Condition{
			Type:    infrastructurev1beta1.AgentConnected,
			Status:  metav1.ConditionFalse,
			Reason:  infrastructurev1beta1.HeartbeatTimeoutReason,
			Message: "Heartbeat timeout detected",
		})
	}

	if skew, exceeds := clockSkew(writeTime, byoHost.Status.LastHeartbeatTime); exceeds {
		logger.Info("clock skew detected between host and management cluster", "skew", skew)
	}

	if r.Recorder == nil {
		return
	}
	isConnectedNow := conditions.IsTrue(byoHost, infrastructurev1beta1.AgentConnected)
	switch {
	case isConnectedNow && !wasConnected:
		r.Recorder.Event(byoHost, corev1.EventTypeNormal, "AgentConnected", "agent heartbeat received")
	case !isConnectedNow && wasConnected:
		r.Recorder.Event(byoHost, corev1.EventTypeWarning, "AgentDisconnected", "agent heartbeat not received within timeout period")
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *ByoHostReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrastructurev1beta1.ByoHost{}).
		Complete(r)
}
