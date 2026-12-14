// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	controlplanev1 "sigs.k8s.io/cluster-api/api/controlplane/kubeadm/v1beta2"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta2"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
)

func TestByoMachineReconciler_setNodeProviderID(t *testing.T) {
	const (
		// The fake client looks Nodes up by the namespace in the key, but a
		// Node is cluster-scoped and stored with none, so the host must have
		// no namespace for the lookup to succeed here.
		namespace = ""
		hostName  = "byohost-ewjv98-qp4fx"
		// otherNodeName is the normalized hostname without the ByoHost suffix.
		otherNodeName = "byohost-ewjv98"
		hostIDRegex   = ProviderIDPrefix + hostName + "/.+"
	)

	newHost := func(name string) *infrav1.ByoHost {
		return &infrav1.ByoHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
			},
		}
	}
	newNode := func(name, providerID string) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       corev1.NodeSpec{ProviderID: providerID},
		}
	}

	// newRemoteClient returns a workload cluster client holding the given Nodes.
	newRemoteClient := func(nodes ...*corev1.Node) client.Client {
		builder := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme)
		for _, node := range nodes {
			builder = builder.WithObjects(node)
		}
		return builder.Build()
	}
	// storedProviderID returns the ProviderID of the named Node as stored in
	// the workload cluster.
	storedProviderID := func(t *testing.T, remoteClient client.Client, name string) string {
		t.Helper()
		stored := &corev1.Node{}
		err := remoteClient.Get(context.Background(), client.ObjectKey{Name: name}, stored)
		require.NoError(t, err)
		return stored.Spec.ProviderID
	}

	t.Run("sets a new provider id on the Node named after the host", func(t *testing.T) {
		remoteClient := newRemoteClient(newNode(hostName, ""))
		reconciler := &ByoMachineReconciler{}

		got, err := reconciler.setNodeProviderID(context.Background(), remoteClient, newHost(hostName))

		require.NoError(t, err)
		stored := storedProviderID(t, remoteClient, hostName)
		assert.Regexp(t, hostIDRegex, stored)
		assert.Equal(t, stored, got)
	})

	t.Run("Node already has a provider id", func(t *testing.T) {
		t.Run("bound to this host returns the existing provider id", func(t *testing.T) {
			existingID := ProviderIDPrefix + hostName + "/abcde"
			remoteClient := newRemoteClient(newNode(hostName, existingID))
			reconciler := &ByoMachineReconciler{}

			got, err := reconciler.setNodeProviderID(context.Background(), remoteClient, newHost(hostName))

			require.NoError(t, err)
			assert.Equal(t, existingID, got)
			assert.Equal(t, existingID, storedProviderID(t, remoteClient, hostName))
		})

		t.Run("bound to another host returns an error and is not modified", func(t *testing.T) {
			existingID := ProviderIDPrefix + "another-host/abcde"
			remoteClient := newRemoteClient(newNode(hostName, existingID))
			reconciler := &ByoMachineReconciler{}

			got, err := reconciler.setNodeProviderID(context.Background(), remoteClient, newHost(hostName))

			require.EqualError(t, err, "invalid format for node.Spec.ProviderID")
			assert.Empty(t, got)
			assert.Equal(t, existingID, storedProviderID(t, remoteClient, hostName))
		})
	})

	t.Run("Node is not found", func(t *testing.T) {
		testCases := []struct {
			name  string
			nodes []*corev1.Node
		}{
			{
				name:  "node missing in the workload cluster",
				nodes: nil,
			},
			{
				name:  "only a node named after the hostname without the suffix exists",
				nodes: []*corev1.Node{newNode(otherNodeName, "")},
			},
		}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				remoteClient := newRemoteClient(tc.nodes...)
				reconciler := &ByoMachineReconciler{}

				got, err := reconciler.setNodeProviderID(context.Background(), remoteClient, newHost(hostName))

				require.Error(t, err)
				assert.True(t, apierrors.IsNotFound(err), "expected not found, got %v", err)
				assert.Empty(t, got)
			})
		}
	})

	t.Run("two ByoHosts reporting the same hostname never claim the same Node", func(t *testing.T) {
		const (
			firstHostName  = "worker-1-aaaaa"
			secondHostName = "worker-1-bbbbb"
		)
		remoteClient := newRemoteClient(newNode(firstHostName, ""), newNode(secondHostName, ""))
		reconciler := &ByoMachineReconciler{}

		firstID, err := reconciler.setNodeProviderID(context.Background(), remoteClient, newHost(firstHostName))
		require.NoError(t, err)
		secondID, err := reconciler.setNodeProviderID(context.Background(), remoteClient, newHost(secondHostName))
		require.NoError(t, err)

		assert.Regexp(t, ProviderIDPrefix+firstHostName+"/.+", firstID)
		assert.Regexp(t, ProviderIDPrefix+secondHostName+"/.+", secondID)
		assert.Equal(t, firstID, storedProviderID(t, remoteClient, firstHostName))
		assert.Equal(t, secondID, storedProviderID(t, remoteClient, secondHostName))
	})

	t.Run("stale Node of an old ByoHost does not block a re-onboarded host", func(t *testing.T) {
		const (
			oldHostName = "worker-1-old01"
			newHostName = "worker-1-new02"
		)
		staleID := ProviderIDPrefix + oldHostName + "/abcde"
		remoteClient := newRemoteClient(newNode(oldHostName, staleID))
		reconciler := &ByoMachineReconciler{}

		// The new host registered no Node yet, so it must not take the stale one.
		got, err := reconciler.setNodeProviderID(context.Background(), remoteClient, newHost(newHostName))
		require.Error(t, err)
		assert.True(t, apierrors.IsNotFound(err), "expected not found, got %v", err)
		assert.Empty(t, got)
		assert.Equal(t, staleID, storedProviderID(t, remoteClient, oldHostName))

		// Once the new host registers its own Node, it gets its own provider id.
		err = remoteClient.Create(context.Background(), newNode(newHostName, ""))
		require.NoError(t, err)

		got, err = reconciler.setNodeProviderID(context.Background(), remoteClient, newHost(newHostName))
		require.NoError(t, err)
		assert.Regexp(t, ProviderIDPrefix+newHostName+"/.+", got)
		assert.Equal(t, got, storedProviderID(t, remoteClient, newHostName))
		assert.Equal(t, staleID, storedProviderID(t, remoteClient, oldHostName))
	})
}

const (
	hcNamespace   = "default"
	hcClusterName = "test-cluster"
	hcMDName      = "md-0"

	hostSecretsNamespace = "tenant-a"
	secretKind           = "Secret"
	byoMachineKind       = "ByoMachine"
)

// hostCleanupFixture builds the Cluster/owner/Machine graphs that
// markHostForCleanup inspects to decide whether a ByoMachine delete keeps the
// host's kaapi.pf9.io/cluster-name(-cp) reservation label. Rollout cases are
// modeled for both maxSurge=0 and maxSurge>=1 object states, since the
// decision must not depend on the surge value. See KAAP-2639.
type hostCleanupFixture struct {
	scheme    *runtime.Scheme
	t0        time.Time
	deletedAt time.Time
}

func newHostCleanupFixture(t *testing.T) *hostCleanupFixture {
	s := runtime.NewScheme()
	require.NoError(t, infrav1.AddToScheme(s))
	require.NoError(t, clusterv1.AddToScheme(s))
	require.NoError(t, controlplanev1.AddToScheme(s))
	t0 := time.Now().Add(-time.Hour)
	return &hostCleanupFixture{scheme: s, t0: t0, deletedAt: t0.Add(30 * time.Minute)}
}

func (f *hostCleanupFixture) at(offset time.Duration) time.Time { return f.t0.Add(offset) }

func (f *hostCleanupFixture) cluster(deleting bool) *clusterv1.Cluster {
	c := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: hcClusterName, Namespace: hcNamespace}}
	if deleting {
		f.markDeleting(c)
	}
	return c
}

func (f *hostCleanupFixture) byoMachine(annotations map[string]string) *infrav1.ByoMachine {
	return &infrav1.ByoMachine{ObjectMeta: metav1.ObjectMeta{Name: "bm", Namespace: hcNamespace, Annotations: annotations}}
}

// leftoverUpgradeMarker is the annotation barista's upgrade flow puts on
// ByoMachines. The controller ignores it, so a marker left behind by a failed
// or still-running upgrade must not keep a released host reserved.
func (f *hostCleanupFixture) leftoverUpgradeMarker() map[string]string {
	return map[string]string{"barista.platform9.io/upgrade-in-progress": "true"}
}

func (f *hostCleanupFixture) markDeleting(obj client.Object) {
	obj.SetDeletionTimestamp(&metav1.Time{Time: f.deletedAt})
	obj.SetFinalizers([]string{"keep-for-test"})
}

func (f *hostCleanupFixture) kcp(replicas int32) *controlplanev1.KubeadmControlPlane {
	return &controlplanev1.KubeadmControlPlane{
		ObjectMeta: metav1.ObjectMeta{Name: "kcp", Namespace: hcNamespace, UID: types.UID("kcp-uid")},
		Spec:       controlplanev1.KubeadmControlPlaneSpec{Replicas: ptr.To(replicas)},
	}
}

func (f *hostCleanupFixture) md(revision string) *clusterv1.MachineDeployment {
	return &clusterv1.MachineDeployment{ObjectMeta: metav1.ObjectMeta{
		Name: hcMDName, Namespace: hcNamespace, UID: types.UID("md-uid"),
		Annotations: map[string]string{clusterv1.RevisionAnnotation: revision},
	}}
}

func (f *hostCleanupFixture) ms(name, revision string, replicas int32) *clusterv1.MachineSet {
	return &clusterv1.MachineSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: hcNamespace, UID: types.UID(name + "-uid"),
			Annotations: map[string]string{clusterv1.RevisionAnnotation: revision},
		},
		Spec: clusterv1.MachineSetSpec{Replicas: ptr.To(replicas)},
	}
}

// machine builds a Machine controlled by owner (a MachineSet or a
// KubeadmControlPlane), or a standalone Machine when owner is nil. An empty
// upToDate leaves the UpToDate condition unset.
func (f *hostCleanupFixture) machine(name string, created time.Time, owner client.Object, upToDate metav1.ConditionStatus) *clusterv1.Machine {
	m := &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: hcNamespace, CreationTimestamp: metav1.NewTime(created),
		Labels: map[string]string{clusterv1.ClusterNameLabel: hcClusterName},
	}}
	switch o := owner.(type) {
	case *clusterv1.MachineSet:
		m.Labels[clusterv1.MachineDeploymentNameLabel] = hcMDName
		m.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: clusterv1.GroupVersion.String(), Kind: "MachineSet",
			Name: o.Name, UID: o.UID, Controller: ptr.To(true),
		}}
	case *controlplanev1.KubeadmControlPlane:
		m.Labels[clusterv1.MachineControlPlaneLabel] = ""
		m.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: controlplanev1.GroupVersion.String(), Kind: "KubeadmControlPlane",
			Name: o.Name, UID: o.UID, Controller: ptr.To(true),
		}}
	}
	if upToDate != "" {
		m.Status.Conditions = []metav1.Condition{{
			Type: clusterv1.MachineUpToDateCondition, Status: upToDate, Reason: "Test", LastTransitionTime: metav1.Now(),
		}}
	}
	return m
}

// deletingMachine is the Machine whose ByoMachine is being deleted.
func (f *hostCleanupFixture) deletingMachine(owner client.Object, upToDate metav1.ConditionStatus) *clusterv1.Machine {
	m := f.machine("m-deleting", f.t0, owner, upToDate)
	f.markDeleting(m)
	return m
}

// expect checks the decision for machine, then runs markHostForCleanup and
// checks the persisted ByoHost kept or lost its cluster reservation label(s)
// to match.
func (f *hostCleanupFixture) expect(t *testing.T, want hostDecision, cluster *clusterv1.Cluster, byoMachine *infrav1.ByoMachine, machine *clusterv1.Machine, others ...client.Object) {
	t.Helper()
	_, cp := machine.Labels[clusterv1.MachineControlPlaneLabel]
	hostLabels := map[string]string{infrav1.ClusterLabel: hcClusterName}
	if cp {
		hostLabels[infrav1.ClusterLabelCP] = hcClusterName
	}
	host := &infrav1.ByoHost{ObjectMeta: metav1.ObjectMeta{Name: "host", Namespace: hcNamespace, Labels: hostLabels}}

	objs := append([]client.Object{host, cluster, byoMachine, machine}, others...)
	fakeClient := fake.NewClientBuilder().WithScheme(f.scheme).WithObjects(objs...).Build()
	r := &ByoMachineReconciler{Client: fakeClient}
	scope, err := newByoMachineScope(byoMachineScopeParams{
		Client: fakeClient, Cluster: cluster, Machine: machine,
		ByoCluster: &infrav1.ByoCluster{}, ByoMachine: byoMachine, ByoHost: host,
	})
	require.NoError(t, err)

	got, err := r.decideHost(context.Background(), scope)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	require.NoError(t, r.markHostForCleanup(context.Background(), scope))

	updated := &infrav1.ByoHost{}
	require.NoError(t, fakeClient.Get(context.Background(), client.ObjectKey{Name: host.Name, Namespace: hcNamespace}, updated))
	assert.Contains(t, updated.Annotations, infrav1.HostCleanupAnnotation)
	_, hasLabel := updated.Labels[infrav1.ClusterLabel]
	assert.Equal(t, want.keep, hasLabel, "cluster-name label kept")
	if cp {
		_, hasCPLabel := updated.Labels[infrav1.ClusterLabelCP]
		assert.Equal(t, hasLabel, hasCPLabel, "cluster-name and cluster-name-cp labels must be kept or stripped together")
	}
}

func TestByoMachineReconciler_markHostForCleanup_releasesHost(t *testing.T) {
	f := newHostCleanupFixture(t)

	t.Run("cluster delete strips the label even mid-upgrade with an outdated machine", func(t *testing.T) {
		kcp := f.kcp(3)
		machine := f.deletingMachine(kcp, metav1.ConditionFalse)

		f.expect(t, releaseHost(reasonClusterDeleting), f.cluster(true), f.byoMachine(f.leftoverUpgradeMarker()), machine, kcp)
	})

	t.Run("MachineDeployment delete strips the label", func(t *testing.T) {
		md, ms := f.md("1"), f.ms("ms-1", "1", 2)
		f.markDeleting(md)
		machine := f.deletingMachine(ms, metav1.ConditionTrue)

		f.expect(t, releaseHost(reasonMachineDeploymentDeleted), f.cluster(false), f.byoMachine(nil), machine, md, ms)
	})

	t.Run("MachineDeployment already gone strips the label", func(t *testing.T) {
		ms := f.ms("ms-1", "1", 2)
		machine := f.deletingMachine(ms, metav1.ConditionTrue)

		f.expect(t, releaseHost(reasonMachineDeploymentDeleted), f.cluster(false), f.byoMachine(nil), machine, ms)
	})

	t.Run("worker scale-down strips the label even when a newer sibling exists", func(t *testing.T) {
		md, ms := f.md("1"), f.ms("ms-1", "1", 2)
		machine := f.deletingMachine(ms, metav1.ConditionTrue)
		older := f.machine("m-older", f.at(-time.Minute), ms, metav1.ConditionTrue)
		newer := f.machine("m-newer", f.at(time.Minute), ms, metav1.ConditionTrue)

		f.expect(t, releaseHost(reasonOwnerScaledDown), f.cluster(false), f.byoMachine(nil), machine, md, ms, older, newer)
	})

	t.Run("control-plane scale-down strips the label when KCP deletes the oldest machine", func(t *testing.T) {
		kcp := f.kcp(1)
		machine := f.deletingMachine(kcp, metav1.ConditionTrue)
		newer := f.machine("m-newer", f.at(time.Minute), kcp, metav1.ConditionTrue)

		f.expect(t, releaseHost(reasonOwnerScaledDown), f.cluster(false), f.byoMachine(nil), machine, kcp, newer)
	})

	t.Run("leftover upgrade marker does not stop a scale-down release", func(t *testing.T) {
		md, ms := f.md("1"), f.ms("ms-1", "1", 1)
		machine := f.deletingMachine(ms, metav1.ConditionTrue)
		other := f.machine("m-other", f.at(time.Minute), ms, metav1.ConditionTrue)

		f.expect(t, releaseHost(reasonOwnerScaledDown), f.cluster(false), f.byoMachine(f.leftoverUpgradeMarker()), machine, md, ms, other)
	})

	t.Run("standalone machine with no owner strips the label", func(t *testing.T) {
		machine := f.deletingMachine(nil, "")

		f.expect(t, releaseHost(reasonNoControllingOwner), f.cluster(false), f.byoMachine(nil), machine)
	})

	t.Run("owning MachineSet deleted strips the label", func(t *testing.T) {
		md, ms := f.md("1"), f.ms("ms-1", "1", 2)
		f.markDeleting(ms)
		machine := f.deletingMachine(ms, metav1.ConditionTrue)

		f.expect(t, releaseHost(reasonOwnerDeleted), f.cluster(false), f.byoMachine(nil), machine, md, ms)
	})
}

func TestByoMachineReconciler_markHostForCleanup_keepsHostOnReplacement(t *testing.T) {
	f := newHostCleanupFixture(t)

	t.Run("KCP rollout with maxSurge=1", func(t *testing.T) {
		kcp := f.kcp(1)
		machine := f.deletingMachine(kcp, metav1.ConditionFalse)
		surged := f.machine("m-new", f.at(10*time.Minute), kcp, metav1.ConditionTrue)

		f.expect(t, keepHost(reasonNotUpToDate), f.cluster(false), f.byoMachine(nil), machine, kcp, surged)
	})

	t.Run("KCP rollout with maxSurge=0", func(t *testing.T) {
		kcp := f.kcp(3)
		machine := f.deletingMachine(kcp, metav1.ConditionFalse)
		old1 := f.machine("m-old-1", f.at(time.Minute), kcp, metav1.ConditionFalse)
		old2 := f.machine("m-old-2", f.at(2*time.Minute), kcp, metav1.ConditionFalse)

		f.expect(t, keepHost(reasonNotUpToDate), f.cluster(false), f.byoMachine(nil), machine, kcp, old1, old2)
	})

	t.Run("MachineDeployment rollout with maxSurge>=1", func(t *testing.T) {
		md, oldMS, newMS := f.md("2"), f.ms("ms-old", "1", 0), f.ms("ms-new", "2", 1)
		machine := f.deletingMachine(oldMS, metav1.ConditionFalse)
		surged := f.machine("m-new", f.at(10*time.Minute), newMS, metav1.ConditionTrue)

		f.expect(t, keepHost(reasonNotUpToDate), f.cluster(false), f.byoMachine(nil), machine, md, oldMS, newMS, surged)
	})

	t.Run("MachineDeployment rollout with maxSurge=0", func(t *testing.T) {
		// replicas=1, maxUnavailable=1: the old machine goes first, nothing else exists yet.
		md, oldMS, newMS := f.md("2"), f.ms("ms-old", "1", 0), f.ms("ms-new", "2", 0)
		machine := f.deletingMachine(oldMS, metav1.ConditionFalse)

		f.expect(t, keepHost(reasonNotUpToDate), f.cluster(false), f.byoMachine(nil), machine, md, oldMS, newMS)
	})

	t.Run("MachineDeployment rollout with a stale UpToDate condition", func(t *testing.T) {
		md, oldMS := f.md("2"), f.ms("ms-old", "1", 1)
		machine := f.deletingMachine(oldMS, metav1.ConditionTrue)
		remaining := f.machine("m-old-2", f.at(time.Minute), oldMS, metav1.ConditionTrue)

		f.expect(t, keepHost(reasonOldMachineSetRevision), f.cluster(false), f.byoMachine(nil), machine, md, oldMS, remaining)
	})

	t.Run("MachineHealthCheck remediation", func(t *testing.T) {
		md, ms := f.md("1"), f.ms("ms-1", "1", 1)
		machine := f.deletingMachine(ms, metav1.ConditionTrue)
		machine.Status.Conditions = append(machine.Status.Conditions,
			metav1.Condition{Type: clusterv1.MachineHealthCheckSucceededCondition, Status: metav1.ConditionFalse, Reason: "Unhealthy", LastTransitionTime: metav1.Now()},
			metav1.Condition{Type: clusterv1.MachineOwnerRemediatedCondition, Status: metav1.ConditionFalse, Reason: "RemediationInProgress", LastTransitionTime: metav1.Now()},
		)
		// Without the MHC signal, one live sibling at replicas=1 would read as a scale-down.
		other := f.machine("m-other", f.at(time.Minute), ms, metav1.ConditionTrue)

		f.expect(t, keepHost(reasonRemediation), f.cluster(false), f.byoMachine(nil), machine, md, ms, other)
	})

	t.Run("manual worker machine delete before the replacement exists", func(t *testing.T) {
		md, ms := f.md("1"), f.ms("ms-1", "1", 2)
		machine := f.deletingMachine(ms, metav1.ConditionTrue)
		other := f.machine("m-other", f.at(-time.Minute), ms, metav1.ConditionTrue)

		f.expect(t, keepHost(reasonBelowDesiredReplicas), f.cluster(false), f.byoMachine(nil), machine, md, ms, other)
	})

	t.Run("manual worker machine delete after the replacement exists", func(t *testing.T) {
		md, ms := f.md("1"), f.ms("ms-1", "1", 2)
		machine := f.deletingMachine(ms, metav1.ConditionTrue)
		other := f.machine("m-other", f.at(time.Minute), ms, metav1.ConditionTrue)
		replacement := f.machine("m-replacement", f.deletedAt.Add(time.Second), ms, metav1.ConditionTrue)

		f.expect(t, keepHost(reasonReplacementCreated), f.cluster(false), f.byoMachine(nil), machine, md, ms, other, replacement)
	})

	t.Run("manual control-plane machine delete", func(t *testing.T) {
		kcp := f.kcp(3)
		machine := f.deletingMachine(kcp, metav1.ConditionTrue)
		other1 := f.machine("m-other-1", f.at(-2*time.Minute), kcp, metav1.ConditionTrue)
		other2 := f.machine("m-other-2", f.at(-time.Minute), kcp, metav1.ConditionTrue)

		f.expect(t, keepHost(reasonBelowDesiredReplicas), f.cluster(false), f.byoMachine(nil), machine, kcp, other1, other2)
	})
}

func TestByoMachineReconciler_reconcileNormal_restoresMachineRef(t *testing.T) {
	const attached = "default.machine-1"

	for name, tc := range map[string]struct {
		bootstrappedFor string
		restored        bool
	}{
		"bootstrapped for this machine":    {attached, true},
		"bootstrapped for another machine": {"default.old-machine", false},
		"installed by an older agent":      {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHostCleanupFixture(t)
			byoMachine := f.byoMachine(nil)
			host := &infrav1.ByoHost{ObjectMeta: metav1.ObjectMeta{
				Name:      "host",
				Namespace: hcNamespace,
				Labels:    map[string]string{infrav1.AttachedByoMachineLabel: attached},
			}}
			if tc.bootstrappedFor != "" {
				host.Annotations = map[string]string{infrav1.K8sBootstrappedForAnnotation: tc.bootstrappedFor}
			}
			host.Spec.UninstallationSecret = &corev1.ObjectReference{Name: "not-moved", Namespace: hcNamespace}
			fakeClient := fake.NewClientBuilder().WithScheme(f.scheme).
				WithObjects(host, byoMachine).WithStatusSubresource(host).Build()
			recorder := record.NewFakeRecorder(1)
			r := &ByoMachineReconciler{Client: fakeClient, Recorder: recorder}

			_, err := r.reconcileNormal(t.Context(), &byoMachineScope{
				Cluster: f.cluster(false), ByoMachine: byoMachine, ByoHost: host,
			})
			require.NoError(t, err)

			updated := &infrav1.ByoHost{}
			require.NoError(t, fakeClient.Get(t.Context(), client.ObjectKeyFromObject(host), updated))
			if !tc.restored {
				require.Nil(t, updated.Status.MachineRef)
				assert.Contains(t, <-recorder.Events, "MachineRefNotRestored")
				return
			}
			require.NotNil(t, updated.Status.MachineRef)
			assert.Equal(t, byoMachine.Name, updated.Status.MachineRef.Name)
			assert.Equal(t, byoMachine.UID, updated.Status.MachineRef.UID)
			assert.Nil(t, updated.Spec.UninstallationSecret)
			assert.Empty(t, recorder.Events)
		})
	}
}

func TestByoMachineReconciler_setUninstallationSecretForByoHost_withoutMachineRef(t *testing.T) {
	host := &infrav1.ByoHost{}

	// no client, so any lookup or patch panics
	_, err := (&ByoMachineReconciler{}).setUninstallationSecretForByoHost(t.Context(), &byoMachineScope{ByoHost: host})

	require.NoError(t, err)
	assert.Nil(t, host.Spec.UninstallationSecret)
}

func TestByoMachineReconciler_Reconcile_severalAttachedHosts(t *testing.T) {
	const machineName = "m1"
	labelValue := generateSafeLabelValue(hostSecretsNamespace, machineName)

	testCases := []struct {
		name        string
		deleting    bool
		wantErr     bool
		wantCleanup bool
	}{
		{
			name:        "machine in use",
			deleting:    false,
			wantErr:     true,
			wantCleanup: false,
		},
		{
			name:        "machine being deleted",
			deleting:    true,
			wantErr:     false,
			wantCleanup: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, clientgoscheme.AddToScheme(scheme))
			require.NoError(t, infrav1.AddToScheme(scheme))
			require.NoError(t, clusterv1.AddToScheme(scheme))

			machine := &clusterv1.Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name:      machineName,
					Namespace: hostSecretsNamespace,
					Labels:    map[string]string{clusterv1.ClusterNameLabel: "c1"},
				},
			}
			cluster := &clusterv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: hostSecretsNamespace},
				Spec: clusterv1.ClusterSpec{
					InfrastructureRef: clusterv1.ContractVersionedObjectReference{Name: "bc1"},
				},
			}
			byoCluster := &infrav1.ByoCluster{ObjectMeta: metav1.ObjectMeta{Name: "bc1", Namespace: hostSecretsNamespace}}
			byoMachine := &infrav1.ByoMachine{
				ObjectMeta: metav1.ObjectMeta{
					Name:       machineName,
					Namespace:  hostSecretsNamespace,
					Labels:     map[string]string{clusterv1.ClusterNameLabel: "c1"},
					Finalizers: []string{infrav1.MachineFinalizer},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: clusterv1.GroupVersion.String(),
						Kind:       "Machine",
						Name:       machineName,
					}},
				},
			}
			if tc.deleting {
				byoMachine.DeletionTimestamp = &metav1.Time{Time: time.Now()}
			}
			objects := []client.Object{machine, cluster, byoCluster, byoMachine}
			for _, name := range []string{"h1", "h2"} {
				objects = append(objects, &infrav1.ByoHost{
					ObjectMeta: metav1.ObjectMeta{
						Name:      name,
						Namespace: hostSecretsNamespace,
						Labels:    map[string]string{infrav1.AttachedByoMachineLabel: labelValue},
					},
				})
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithStatusSubresource(&infrav1.ByoMachine{}).Build()
			r := &ByoMachineReconciler{
				Client:    c,
				APIReader: c,
				Scheme:    scheme,
				Recorder:  record.NewFakeRecorder(8),
			}

			_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(byoMachine)})

			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			for _, name := range []string{"h1", "h2"} {
				host := &infrav1.ByoHost{}
				err = c.Get(t.Context(), client.ObjectKey{Namespace: hostSecretsNamespace, Name: name}, host)
				require.NoError(t, err)
				_, hasCleanup := host.Annotations[infrav1.HostCleanupAnnotation]
				assert.Equal(t, tc.wantCleanup, hasCleanup, name)
			}
		})
	}
}

func TestByoMachineReconciler_FetchAttachedByoHosts(t *testing.T) {
	const machineName = "m1"

	// attachedHost returns a ByoHost that the manager attached to the machine
	// named machine in namespace: labeled and referenced from its status.
	attachedHost := func(name, namespace, machine string) *infrav1.ByoHost {
		return &infrav1.ByoHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
				Labels:    map[string]string{infrav1.AttachedByoMachineLabel: generateSafeLabelValue(namespace, machine)},
			},
			Status: infrav1.ByoHostStatus{
				MachineRef: &corev1.ObjectReference{
					Kind:      byoMachineKind,
					Namespace: namespace,
					Name:      machine,
				},
			},
		}
	}
	// strandedHost is a host whose status patch failed after the label was set.
	strandedHost := attachedHost("stranded", hostSecretsNamespace, machineName)
	strandedHost.Status.MachineRef = nil
	otherNamespaceHost := attachedHost("h1", "tenant-b", machineName)
	otherNamespaceHost.Labels[infrav1.AttachedByoMachineLabel] = generateSafeLabelValue(hostSecretsNamespace, machineName)

	testCases := []struct {
		name      string
		hosts     []client.Object
		wantHosts []string
	}{
		{
			name:      "labeled host referenced by the machine",
			hosts:     []client.Object{attachedHost("h1", hostSecretsNamespace, machineName)},
			wantHosts: []string{"h1"},
		},
		{
			name:      "labeled host in another namespace",
			hosts:     []client.Object{otherNamespaceHost},
			wantHosts: []string{},
		},
		{
			name:      "host labeled for another machine",
			hosts:     []client.Object{attachedHost("h1", hostSecretsNamespace, "m2")},
			wantHosts: []string{},
		},
		{
			name:      "labeled host without a machine reference",
			hosts:     []client.Object{strandedHost},
			wantHosts: []string{"stranded"},
		},
		{
			name: "two labeled hosts",
			hosts: []client.Object{
				attachedHost("h1", hostSecretsNamespace, machineName),
				attachedHost("h2", hostSecretsNamespace, machineName),
			},
			wantHosts: []string{"h1", "h2"},
		},
		{
			name: "a host of another machine does not hide the right one",
			hosts: []client.Object{
				attachedHost("h1", hostSecretsNamespace, "m2"),
				attachedHost("h2", hostSecretsNamespace, machineName),
			},
			wantHosts: []string{"h2"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, clientgoscheme.AddToScheme(scheme))
			require.NoError(t, infrav1.AddToScheme(scheme))
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.hosts...).Build()
			r := &ByoMachineReconciler{
				Client:    c,
				APIReader: c,
				Scheme:    scheme,
			}

			got, err := r.FetchAttachedByoHosts(t.Context(), machineName, hostSecretsNamespace)
			require.NoError(t, err)

			gotNames := make([]string, 0, len(got))
			for _, host := range got {
				gotNames = append(gotNames, host.Name)
			}
			assert.ElementsMatch(t, tc.wantHosts, gotNames)
		})
	}
}

func TestByoMachineReconciler_multipleAttachedError(t *testing.T) {
	recorder := record.NewFakeRecorder(1)
	r := &ByoMachineReconciler{Recorder: recorder}
	byoMachine := &infrav1.ByoMachine{ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: hostSecretsNamespace}}
	hosts := []*infrav1.ByoHost{
		{ObjectMeta: metav1.ObjectMeta{Name: "h1"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "h2"}},
	}

	err := r.multipleAttachedError(byoMachine, hosts)

	require.ErrorIs(t, err, ErrMultipleByoHostsAttached)
	event := <-recorder.Events
	assert.Contains(t, event, "Warning MultipleByoHostsAttached")
	assert.Contains(t, event, "h1, h2")
	assert.Contains(t, event, infrav1.AttachedByoMachineLabel)
}

// hostSecretsMachineScope returns the scope of a ByoMachine named machineName
// with the bootstrap Secret bootstrapSecret. With withInstaller it has an
// installer config that reports the installation and uninstallation Secrets.
func hostSecretsMachineScope(machineName, bootstrapSecret string, withInstaller bool, host *infrav1.ByoHost) (*byoMachineScope, []client.Object) {
	byoMachine := &infrav1.ByoMachine{
		TypeMeta:   metav1.TypeMeta{Kind: byoMachineKind, APIVersion: infrav1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: hostSecretsNamespace},
	}
	scope := &byoMachineScope{
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: hostSecretsNamespace}},
		ByoCluster: &infrav1.ByoCluster{},
		ByoMachine: byoMachine,
		ByoHost:    host,
		Machine: &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: hostSecretsNamespace},
			Spec:       clusterv1.MachineSpec{Bootstrap: clusterv1.Bootstrap{DataSecretName: ptr.To(bootstrapSecret)}},
		},
	}

	objects := []client.Object{}
	if withInstaller {
		byoMachine.Spec.InstallerRef = &corev1.ObjectReference{
			APIVersion: infrav1.GroupVersion.String(),
			Kind:       "K8sInstallerConfigTemplate",
			Name:       "template",
		}
		objects = append(objects, &infrav1.K8sInstallerConfig{
			ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: hostSecretsNamespace},
			Status: infrav1.K8sInstallerConfigStatus{
				Ready: true,
				InstallationSecret: &corev1.ObjectReference{
					Kind:      secretKind,
					Namespace: hostSecretsNamespace,
					Name:      "byoh-install-" + machineName,
				},
				UninstallationSecret: &corev1.ObjectReference{
					Kind:      secretKind,
					Namespace: hostSecretsNamespace,
					Name:      "byoh-uninstall-" + machineName,
				},
			},
		})
	}

	return scope, objects
}

// hostSecretsReconciler returns a reconciler over a fake client that holds the
// host-scoped Role and ByoHost of h1-abc12 when withRole is set, and objects.
func hostSecretsReconciler(t *testing.T, withRole bool, objects ...client.Object) (*ByoMachineReconciler, client.WithWatch, *infrav1.ByoHost) {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, infrav1.AddToScheme(scheme))

	host := &infrav1.ByoHost{ObjectMeta: metav1.ObjectMeta{Name: "h1-abc12", Namespace: hostSecretsNamespace}}
	objects = append(objects, host)
	if withRole {
		role, _ := HostScopedRBAC(identity.HostIdentity{
			TenantNamespace:    hostSecretsNamespace,
			NormalizedHostName: "h1",
			Suffix:             "abc12",
		})
		objects = append(objects, role)
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithStatusSubresource(host).Build()

	return &ByoMachineReconciler{
		Client:    c,
		APIReader: c,
		Scheme:    scheme,
		Recorder:  record.NewFakeRecorder(8),
	}, c, host
}

func hostSecretNamesInRole(t *testing.T, c client.Client) []string {
	t.Helper()

	role := &rbacv1.Role{}
	err := c.Get(t.Context(), client.ObjectKey{Namespace: hostSecretsNamespace, Name: "byoh-host-h1-abc12"}, role)
	require.NoError(t, err)

	for i := range role.Rules {
		if slices.Equal(role.Rules[i].APIGroups, []string{""}) && slices.Equal(role.Rules[i].Resources, []string{secretsResource}) {
			return role.Rules[i].ResourceNames
		}
	}

	return nil
}

func TestByoMachineReconciler_GrantHostSecrets(t *testing.T) {
	testCases := []struct {
		name            string
		machineName     string
		bootstrapSecret string
		withInstaller   bool
		hostSpec        infrav1.ByoHostSpec
		want            []string
	}{
		{
			name:            "machine with an installer config",
			machineName:     "m1",
			bootstrapSecret: "m1-bootstrap",
			withInstaller:   true,
			want:            []string{"byoh-install-m1", "byoh-uninstall-m1", "m1-bootstrap"},
		},
		{
			name:            "machine without an installer config",
			machineName:     "m1",
			bootstrapSecret: "m1-bootstrap",
			want:            []string{"m1-bootstrap"},
		},
		{
			name:            "second machine replaces the names of the first",
			machineName:     "m2",
			bootstrapSecret: "m2-bootstrap",
			withInstaller:   true,
			want:            []string{"byoh-install-m2", "byoh-uninstall-m2", "m2-bootstrap"},
		},
		{
			name:            "Secret references the host wrote in its spec are ignored",
			machineName:     "m1",
			bootstrapSecret: "m1-bootstrap",
			withInstaller:   true,
			hostSpec: infrav1.ByoHostSpec{
				BootstrapSecret: &corev1.ObjectReference{
					Kind:      secretKind,
					Namespace: hostSecretsNamespace,
					Name:      "byoh-token",
				},
				InstallationSecret: &corev1.ObjectReference{
					Kind:      secretKind,
					Namespace: hostSecretsNamespace,
					Name:      "byoh-token",
				},
				UninstallationSecret: &corev1.ObjectReference{
					Kind:      secretKind,
					Namespace: hostSecretsNamespace,
					Name:      "h1-cred",
				},
			},
			want: []string{"byoh-install-m1", "byoh-uninstall-m1", "m1-bootstrap"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scope, objects := hostSecretsMachineScope(tc.machineName, tc.bootstrapSecret, tc.withInstaller, nil)
			r, c, host := hostSecretsReconciler(t, true, objects...)
			host.Spec = tc.hostSpec

			err := r.grantHostSecrets(t.Context(), scope, host)
			require.NoError(t, err)

			assert.Equal(t, tc.want, hostSecretNamesInRole(t, c))
		})
	}

	t.Run("a Role rule removed by hand is back", func(t *testing.T) {
		scope, objects := hostSecretsMachineScope("m1", "m1-bootstrap", true, nil)
		r, c, host := hostSecretsReconciler(t, true, objects...)
		require.NoError(t, r.grantHostSecrets(t.Context(), scope, host))

		role := &rbacv1.Role{}
		key := client.ObjectKey{Namespace: hostSecretsNamespace, Name: "byoh-host-h1-abc12"}
		require.NoError(t, c.Get(t.Context(), key, role))
		role.Rules = HostSecretRules(role.Rules, nil)
		require.NoError(t, c.Update(t.Context(), role))
		require.Empty(t, hostSecretNamesInRole(t, c))

		err := r.grantHostSecrets(t.Context(), scope, host)
		require.NoError(t, err)
		assert.Equal(t, []string{"byoh-install-m1", "byoh-uninstall-m1", "m1-bootstrap"}, hostSecretNamesInRole(t, c))
	})

	t.Run("a host with no Role binds without error and no Role is created", func(t *testing.T) {
		scope, objects := hostSecretsMachineScope("m1", "m1-bootstrap", true, nil)
		r, c, host := hostSecretsReconciler(t, false, objects...)

		err := r.grantHostSecrets(t.Context(), scope, host)
		require.NoError(t, err)

		err = c.Get(t.Context(), client.ObjectKey{Namespace: hostSecretsNamespace, Name: "byoh-host-h1-abc12"}, &rbacv1.Role{})
		assert.True(t, apierrors.IsNotFound(err), "want not found, got %v", err)
	})
}

func TestByoMachineReconciler_AttachByoHost(t *testing.T) {
	t.Run("the Role names the bootstrap Secret and the spec holds it", func(t *testing.T) {
		scope, objects := hostSecretsMachineScope("m1", "m1-bootstrap", false, nil)
		r, c, _ := hostSecretsReconciler(t, true, objects...)

		_, err := r.attachByoHost(t.Context(), scope)
		require.NoError(t, err)

		assert.Equal(t, []string{"m1-bootstrap"}, hostSecretNamesInRole(t, c))
		stored := &infrav1.ByoHost{}
		require.NoError(t, c.Get(t.Context(), client.ObjectKey{Namespace: hostSecretsNamespace, Name: "h1-abc12"}, stored))
		assert.Equal(t, "m1-bootstrap", stored.Spec.BootstrapSecret.Name)
	})

	t.Run("a failed Role update after the patch leaves the host attached", func(t *testing.T) {
		scope, objects := hostSecretsMachineScope("m1", "m1-bootstrap", false, nil)
		r, c, _ := hostSecretsReconciler(t, true, objects...)
		errRoleUpdate := errors.New("role update refused")
		failing := interceptor.NewClient(c, interceptor.Funcs{
			Update: func(ctx context.Context, w client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if _, isRole := obj.(*rbacv1.Role); isRole {
					return errRoleUpdate
				}
				return w.Update(ctx, obj, opts...)
			},
		})
		r.Client = failing

		_, err := r.attachByoHost(t.Context(), scope)
		require.ErrorIs(t, err, errRoleUpdate)

		stored := &infrav1.ByoHost{}
		require.NoError(t, c.Get(t.Context(), client.ObjectKey{Namespace: hostSecretsNamespace, Name: "h1-abc12"}, stored))
		assert.Equal(t, "m1-bootstrap", stored.Spec.BootstrapSecret.Name)
		assert.NotNil(t, stored.Status.MachineRef)
		assert.Nil(t, hostSecretNamesInRole(t, c))
	})

	t.Run("a failed patch grants nothing", func(t *testing.T) {
		scope, objects := hostSecretsMachineScope("m1", "m1-bootstrap", false, nil)
		r, c, _ := hostSecretsReconciler(t, true, objects...)
		errPatch := errors.New("host patch refused")
		failing := interceptor.NewClient(c, interceptor.Funcs{
			Patch: func(ctx context.Context, w client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, isHost := obj.(*infrav1.ByoHost); isHost {
					return errPatch
				}
				return w.Patch(ctx, obj, patch, opts...)
			},
		})
		r.Client = failing

		_, err := r.attachByoHost(t.Context(), scope)
		require.ErrorIs(t, err, errPatch)

		assert.Nil(t, hostSecretNamesInRole(t, c))
	})
}

func TestInstallerRefGVK(t *testing.T) {
	testCases := []struct {
		name string
		ref  *corev1.ObjectReference
		want schema.GroupVersionKind
	}{
		{
			name: "BYOH ref at v1beta1",
			ref: &corev1.ObjectReference{
				APIVersion: infrav1.GroupVersion.Group + "/v1beta1",
				Kind:       "K8sInstallerConfigTemplate",
			},
			want: infrav1.GroupVersion.WithKind("K8sInstallerConfigTemplate"),
		},
		{
			name: "BYOH ref at v1beta2",
			ref: &corev1.ObjectReference{
				APIVersion: infrav1.GroupVersion.String(),
				Kind:       "K8sInstallerConfigTemplate",
			},
			want: infrav1.GroupVersion.WithKind("K8sInstallerConfigTemplate"),
		},
		{
			name: "ref in another group",
			ref: &corev1.ObjectReference{
				APIVersion: "example.com/v1alpha1",
				Kind:       "OtherInstallerTemplate",
			},
			want: schema.GroupVersionKind{
				Group:   "example.com",
				Version: "v1alpha1",
				Kind:    "OtherInstallerTemplate",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := installerRefGVK(tc.ref)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestByoMachineReconciler_createInstallerConfig_legacyRefVersion(t *testing.T) {
	template := &infrav1.K8sInstallerConfigTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "template", Namespace: hostSecretsNamespace},
		Spec: infrav1.K8sInstallerConfigTemplateSpec{
			Template: infrav1.K8sInstallerConfigTemplateResource{
				Spec: infrav1.K8sInstallerConfigSpec{
					BundleRepo: "example.com/bundles",
					BundleType: "k8s",
				},
			},
		},
	}
	r, c, _ := hostSecretsReconciler(t, false, template)
	scope, _ := hostSecretsMachineScope("m1", "m1-bootstrap", false, nil)
	scope.Machine.Spec.Version = "v1.33.1"
	scope.ByoMachine.Spec.InstallerRef = &corev1.ObjectReference{
		APIVersion: infrav1.GroupVersion.Group + "/v1beta1",
		Kind:       "K8sInstallerConfigTemplate",
		Namespace:  hostSecretsNamespace,
		Name:       template.Name,
	}

	err := r.createInstallerConfig(t.Context(), scope)
	require.NoError(t, err)

	got, err := r.getInstallerConfig(t.Context(), scope.ByoMachine)
	require.NoError(t, err)
	assert.Equal(t, infrav1.GroupVersion.WithKind("K8sInstallerConfig"), got.GroupVersionKind())

	config := &infrav1.K8sInstallerConfig{}
	err = c.Get(t.Context(), client.ObjectKey{Namespace: hostSecretsNamespace, Name: "m1"}, config)
	require.NoError(t, err)
	assert.Equal(t, template.Spec.Template.Spec, config.Spec)
}
