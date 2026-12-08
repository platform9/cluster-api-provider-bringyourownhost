// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package reconciler_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	conditions "sigs.k8s.io/cluster-api/util/conditions/deprecated/v1beta1"
	"sigs.k8s.io/cluster-api/util/patch"
	controllerruntime "sigs.k8s.io/controller-runtime"

	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/cloudinit/cloudinitfakes"
	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/reconciler"
	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

const attachedMachine = "default.machine-1"

func getByoHost(t *testing.T, key types.NamespacedName) *infrastructurev1beta1.ByoHost {
	t.Helper()
	byoHost := &infrastructurev1beta1.ByoHost{}
	require.NoError(t, k8sClient.Get(t.Context(), key, byoHost))
	return byoHost
}

func updateByoHost(t *testing.T, key types.NamespacedName, update func(*infrastructurev1beta1.ByoHost)) {
	t.Helper()
	byoHost := getByoHost(t, key)
	helper, err := patch.NewHelper(byoHost, k8sClient)
	require.NoError(t, err)
	update(byoHost)
	require.NoError(t, helper.Patch(t.Context(), byoHost))
}

// newMovedByoHost creates a ByoHost with no conditions, attached to
// attachedMachine and with its install annotations set to recordedFor.
func newMovedByoHost(t *testing.T, name, recordedFor string) types.NamespacedName {
	t.Helper()
	key := newInstallReadyByoHost(t, name)
	updateByoHost(t, key, func(h *infrastructurev1beta1.ByoHost) {
		h.Labels = map[string]string{infrastructurev1beta1.AttachedByoMachineLabel: attachedMachine}
		h.Annotations[infrastructurev1beta1.K8sInstalledForAnnotation] = recordedFor
		h.Annotations[infrastructurev1beta1.K8sBootstrappedForAnnotation] = recordedFor
	})
	return key
}

func TestHostReconciler_AfterMove(t *testing.T) {
	setup := func() (*reconciler.HostReconciler, *cloudinitfakes.FakeICmdRunner, *cloudinitfakes.FakeIFileWriter) {
		cmdRunner := &cloudinitfakes.FakeICmdRunner{}
		fileWriter := &cloudinitfakes.FakeIFileWriter{}
		return &reconciler.HostReconciler{
			Client:         k8sClient,
			CmdRunner:      cmdRunner,
			FileWriter:     fileWriter,
			TemplateParser: &cloudinitfakes.FakeITemplateParser{},
			Recorder:       record.NewFakeRecorder(32),
		}, cmdRunner, fileWriter
	}
	reconcile := func(t *testing.T, r *reconciler.HostReconciler, key types.NamespacedName) error {
		t.Helper()
		_, err := r.Reconcile(t.Context(), controllerruntime.Request{NamespacedName: key})
		return err
	}

	t.Run("does not install again", func(t *testing.T) {
		r, cmdRunner, fileWriter := setup()
		key := newMovedByoHost(t, "move-no-reinstall", attachedMachine)
		var machineRef *corev1.ObjectReference
		updateByoHost(t, key, func(h *infrastructurev1beta1.ByoHost) {
			machineRef = h.Status.MachineRef
			h.Status.MachineRef = nil
		})

		// the agent can reconcile before the controller restores machineRef
		require.NoError(t, reconcile(t, r, key))
		persisted := getByoHost(t, key)
		assert.True(t, conditions.IsTrue(persisted, infrastructurev1beta1.K8sNodeBootstrapSucceeded))
		assert.True(t, conditions.IsTrue(persisted, infrastructurev1beta1.K8sComponentsInstallationSucceeded))
		updateByoHost(t, key, func(h *infrastructurev1beta1.ByoHost) { h.Status.MachineRef = machineRef })
		require.NoError(t, reconcile(t, r, key))

		assert.Zero(t, cmdRunner.RunCmdCallCount())
		assert.Zero(t, fileWriter.WriteToFileCallCount())
		byoHost := getByoHost(t, key)
		assert.True(t, conditions.IsTrue(byoHost, infrastructurev1beta1.K8sComponentsInstallationSucceeded))
		assert.True(t, conditions.IsTrue(byoHost, infrastructurev1beta1.K8sNodeBootstrapSucceeded))
	})

	t.Run("stays idle without annotations and machineRef", func(t *testing.T) {
		r, cmdRunner, fileWriter := setup()
		key := newMovedByoHost(t, "move-old-agent", "")
		updateByoHost(t, key, func(h *infrastructurev1beta1.ByoHost) { h.Status.MachineRef = nil })

		require.NoError(t, reconcile(t, r, key))

		assert.Zero(t, cmdRunner.RunCmdCallCount())
		assert.Zero(t, fileWriter.WriteToFileCallCount())
	})

	t.Run("resets the node only once on cleanup", func(t *testing.T) {
		r, cmdRunner, _ := setup()
		key := newMovedByoHost(t, "move-cleanup", attachedMachine)
		updateByoHost(t, key, func(h *infrastructurev1beta1.ByoHost) {
			h.Spec.UninstallationSecret = h.Spec.InstallationSecret
			h.Annotations[infrastructurev1beta1.HostCleanupAnnotation] = ""
		})
		cmdRunner.RunCmdReturnsOnCall(1, errors.New("uninstall failed"))

		require.Error(t, reconcile(t, r, key))
		require.NoError(t, reconcile(t, r, key))

		// reset, failed uninstall, uninstall
		require.Equal(t, 3, cmdRunner.RunCmdCallCount())
		for i, isReset := range []bool{true, false, false} {
			_, cmd := cmdRunner.RunCmdArgsForCall(i)
			assert.Equal(t, isReset, cmd == reconciler.KubeadmResetCommand, "command %d", i)
		}
		byoHost := getByoHost(t, key)
		assert.NotContains(t, byoHost.Annotations, infrastructurev1beta1.K8sInstalledForAnnotation)
		assert.NotContains(t, byoHost.Annotations, infrastructurev1beta1.K8sBootstrappedForAnnotation)
	})
}

func TestHostReconciler_InstallAnnotations(t *testing.T) {
	// the second host has annotations from another machine, they must not skip the install
	for name, recordedFor := range map[string]string{"install-new": "", "install-reused": "default.old-machine"} {
		t.Run(name, func(t *testing.T) {
			cmdRunner := &cloudinitfakes.FakeICmdRunner{}
			r := &reconciler.HostReconciler{
				Client:         k8sClient,
				CmdRunner:      cmdRunner,
				FileWriter:     &cloudinitfakes.FakeIFileWriter{},
				TemplateParser: &cloudinitfakes.FakeITemplateParser{},
				Recorder:       record.NewFakeRecorder(32),
			}
			key := newMovedByoHost(t, name, recordedFor)

			// install and bootstrap run in separate reconciles
			for range 2 {
				_, err := r.Reconcile(t.Context(), controllerruntime.Request{NamespacedName: key})
				require.NoError(t, err)
			}

			assert.Equal(t, 2, cmdRunner.RunCmdCallCount())
			byoHost := getByoHost(t, key)
			assert.Equal(t, attachedMachine, byoHost.Annotations[infrastructurev1beta1.K8sInstalledForAnnotation])
			assert.Equal(t, attachedMachine, byoHost.Annotations[infrastructurev1beta1.K8sBootstrappedForAnnotation])
		})
	}
}

func TestHostReconciler_BackfillsInstallAnnotations(t *testing.T) {
	testCases := []struct {
		name     string
		hostName string
		labels   map[string]string
		check    func(t *testing.T, annotations map[string]string)
	}{
		{
			name:     "attached host with true conditions",
			hostName: "backfill-attached",
			labels:   map[string]string{infrastructurev1beta1.AttachedByoMachineLabel: attachedMachine},
			check: func(t *testing.T, annotations map[string]string) {
				assert.Equal(t, attachedMachine, annotations[infrastructurev1beta1.K8sInstalledForAnnotation])
				assert.Equal(t, attachedMachine, annotations[infrastructurev1beta1.K8sBootstrappedForAnnotation])
			},
		},
		{
			name:     "host without attached machine label",
			hostName: "backfill-unattached",
			labels:   nil,
			check: func(t *testing.T, annotations map[string]string) {
				assert.NotContains(t, annotations, infrastructurev1beta1.K8sInstalledForAnnotation)
				assert.NotContains(t, annotations, infrastructurev1beta1.K8sBootstrappedForAnnotation)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cmdRunner := &cloudinitfakes.FakeICmdRunner{}
			fileWriter := &cloudinitfakes.FakeIFileWriter{}
			r := &reconciler.HostReconciler{
				Client:         k8sClient,
				CmdRunner:      cmdRunner,
				FileWriter:     fileWriter,
				TemplateParser: &cloudinitfakes.FakeITemplateParser{},
				Recorder:       record.NewFakeRecorder(32),
			}
			key := newInstallReadyByoHost(t, tc.hostName)
			updateByoHost(t, key, func(h *infrastructurev1beta1.ByoHost) {
				h.Labels = tc.labels
				conditions.MarkTrue(h, infrastructurev1beta1.K8sComponentsInstallationSucceeded)
				conditions.MarkTrue(h, infrastructurev1beta1.K8sNodeBootstrapSucceeded)
			})
			byoHost := getByoHost(t, key)
			assert.NotContains(t, byoHost.Annotations, infrastructurev1beta1.K8sInstalledForAnnotation)
			assert.NotContains(t, byoHost.Annotations, infrastructurev1beta1.K8sBootstrappedForAnnotation)

			_, err := r.Reconcile(t.Context(), controllerruntime.Request{NamespacedName: key})
			require.NoError(t, err)

			assert.Zero(t, cmdRunner.RunCmdCallCount())
			assert.Zero(t, fileWriter.WriteToFileCallCount())
			tc.check(t, getByoHost(t, key).Annotations)
		})
	}
}
