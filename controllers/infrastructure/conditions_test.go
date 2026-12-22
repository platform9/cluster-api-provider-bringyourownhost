// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

// readyCondition returns the Ready condition of obj without its LastTransitionTime.
func readyCondition(t *testing.T, obj conditions.Getter) metav1.Condition {
	t.Helper()

	got := conditions.Get(obj, clusterv1.ReadyCondition)
	require.NotNil(t, got, "Ready condition is not set")
	cond := *got
	cond.LastTransitionTime = metav1.Time{}
	return cond
}

func TestSetByoMachineReady(t *testing.T) {
	t.Parallel()

	const generation = 3

	provisioned := &infrav1.ByoMachineInitialization{Provisioned: true}

	testCases := []struct {
		name           string
		initialization *infrav1.ByoMachineInitialization
		legacy         clusterv1.Conditions
		want           metav1.Condition
	}{
		{
			name: "BYOHostReady True",
			legacy: clusterv1.Conditions{{
				Type:   infrav1.BYOHostReady,
				Status: corev1.ConditionTrue,
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionTrue,
				Reason:             infrav1.ByoMachineReadyReason,
				ObservedGeneration: generation,
			},
		},
		{
			name: "BYOHostReady False with reason and message",
			legacy: clusterv1.Conditions{{
				Type:     infrav1.BYOHostReady,
				Status:   corev1.ConditionFalse,
				Severity: clusterv1.ConditionSeverityInfo,
				Reason:   infrav1.BYOHostsUnavailableReason,
				Message:  "no hosts",
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionFalse,
				Reason:             infrav1.BYOHostsUnavailableReason,
				Message:            "no hosts",
				ObservedGeneration: generation,
			},
		},
		{
			name: "BYOHostReady False without reason",
			legacy: clusterv1.Conditions{{
				Type:   infrav1.BYOHostReady,
				Status: corev1.ConditionFalse,
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionFalse,
				Reason:             infrav1.ByoMachineNotReadyReason,
				ObservedGeneration: generation,
			},
		},
		{
			name: "BYOHostReady Unknown without reason",
			legacy: clusterv1.Conditions{{
				Type:   infrav1.BYOHostReady,
				Status: corev1.ConditionUnknown,
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionUnknown,
				Reason:             infrav1.ByoMachineNotReadyReason,
				ObservedGeneration: generation,
			},
		},
		{
			name: "BYOHostReady with empty status",
			legacy: clusterv1.Conditions{{
				Type:   infrav1.BYOHostReady,
				Reason: infrav1.InstallationSecretNotAvailableReason,
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionUnknown,
				Reason:             infrav1.InstallationSecretNotAvailableReason,
				ObservedGeneration: generation,
			},
		},
		{
			name:           "not provisioned with BYOHostReady False",
			initialization: &infrav1.ByoMachineInitialization{Provisioned: false},
			legacy: clusterv1.Conditions{{
				Type:   infrav1.BYOHostReady,
				Status: corev1.ConditionFalse,
				Reason: infrav1.InstallationSecretNotAvailableReason,
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionFalse,
				Reason:             infrav1.InstallationSecretNotAvailableReason,
				ObservedGeneration: generation,
			},
		},
		{
			name:           "provisioned with BYOHostReady True",
			initialization: provisioned,
			legacy: clusterv1.Conditions{{
				Type:   infrav1.BYOHostReady,
				Status: corev1.ConditionTrue,
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionTrue,
				Reason:             infrav1.ByoMachineReadyReason,
				ObservedGeneration: generation,
			},
		},
		{
			name:           "provisioned with BYOHostReady False keeps Ready True",
			initialization: provisioned,
			legacy: clusterv1.Conditions{{
				Type:     infrav1.BYOHostReady,
				Status:   corev1.ConditionFalse,
				Severity: clusterv1.ConditionSeverityInfo,
				Reason:   infrav1.InstallationSecretNotAvailableReason,
				Message:  "waiting for the installer",
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionTrue,
				Reason:             infrav1.ByoMachineReadyReason,
				Message:            "BYOHostReady is False (InstallationSecretNotAvailable): waiting for the installer",
				ObservedGeneration: generation,
			},
		},
		{
			name:           "provisioned with BYOHostReady False without reason or message",
			initialization: provisioned,
			legacy: clusterv1.Conditions{{
				Type:   infrav1.BYOHostReady,
				Status: corev1.ConditionFalse,
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionTrue,
				Reason:             infrav1.ByoMachineReadyReason,
				Message:            "BYOHostReady is False",
				ObservedGeneration: generation,
			},
		},
		{
			name:           "provisioned with BYOHostReady empty status",
			initialization: provisioned,
			legacy: clusterv1.Conditions{{
				Type:   infrav1.BYOHostReady,
				Reason: infrav1.InstallationSecretNotAvailableReason,
			}},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionTrue,
				Reason:             infrav1.ByoMachineReadyReason,
				Message:            "BYOHostReady is Unknown (InstallationSecretNotAvailable)",
				ObservedGeneration: generation,
			},
		},
		{
			name:           "provisioned with BYOHostReady missing",
			initialization: provisioned,
			legacy:         nil,
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionTrue,
				Reason:             infrav1.ByoMachineReadyReason,
				Message:            "BYOHostReady is not reported",
				ObservedGeneration: generation,
			},
		},
		{
			name:   "BYOHostReady missing",
			legacy: nil,
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionUnknown,
				Reason:             infrav1.ByoMachineReadyNotYetReportedReason,
				ObservedGeneration: generation,
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			machine := &infrav1.ByoMachine{
				ObjectMeta: metav1.ObjectMeta{Generation: generation},
				Status: infrav1.ByoMachineStatus{
					Initialization: tc.initialization,
					Conditions:     tc.legacy,
				},
			}

			setByoMachineReady(machine)

			assert.Equal(t, tc.want, readyCondition(t, machine))
			assert.Equal(t, tc.legacy, machine.Status.Conditions, "legacy conditions must not change")
		})
	}
}

func TestSetByoClusterReady(t *testing.T) {
	t.Parallel()

	const generation = 2

	testCases := []struct {
		name           string
		initialization *infrav1.ByoClusterInitialization
		want           metav1.Condition
	}{
		{
			name:           "provisioned",
			initialization: &infrav1.ByoClusterInitialization{Provisioned: true},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionTrue,
				Reason:             infrav1.ByoClusterProvisionedReason,
				ObservedGeneration: generation,
			},
		},
		{
			name:           "initialization not provisioned",
			initialization: &infrav1.ByoClusterInitialization{Provisioned: false},
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionFalse,
				Reason:             infrav1.ByoClusterNotProvisionedReason,
				ObservedGeneration: generation,
			},
		},
		{
			name:           "initialization unset",
			initialization: nil,
			want: metav1.Condition{
				Type:               clusterv1.ReadyCondition,
				Status:             metav1.ConditionFalse,
				Reason:             infrav1.ByoClusterNotProvisionedReason,
				ObservedGeneration: generation,
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cluster := &infrav1.ByoCluster{
				ObjectMeta: metav1.ObjectMeta{Generation: generation},
				Status:     infrav1.ByoClusterStatus{Initialization: tc.initialization},
			}

			setByoClusterReady(cluster)

			assert.Equal(t, tc.want, readyCondition(t, cluster))
		})
	}
}
