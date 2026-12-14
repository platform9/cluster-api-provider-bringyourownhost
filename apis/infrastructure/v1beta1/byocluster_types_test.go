// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

func TestByoCluster_StatusJSON(t *testing.T) {
	t.Parallel()

	cluster := &infrav1.ByoCluster{
		Status: infrav1.ByoClusterStatus{
			Ready:          true,
			Initialization: &infrav1.ByoClusterInitialization{Provisioned: true},
			Conditions: clusterv1.Conditions{{
				Type:               clusterv1.ReadyV1Beta1Condition,
				Status:             corev1.ConditionTrue,
				LastTransitionTime: testTransitionTime,
			}},
		},
	}
	cluster.SetConditions([]metav1.Condition{{
		Type:               clusterv1.ReadyCondition,
		Status:             metav1.ConditionTrue,
		Reason:             infrav1.ByoClusterProvisionedReason,
		LastTransitionTime: testTransitionTime,
	}})

	status := marshalStatus(t, cluster)

	want := map[string]any{
		"ready":          true,
		"initialization": map[string]any{"provisioned": true},
		"conditions": []any{map[string]any{
			"type":               "Ready",
			"status":             "True",
			"lastTransitionTime": "2026-01-02T03:04:05Z",
		}},
		"v1beta2": map[string]any{"conditions": []any{map[string]any{
			"type":               "Ready",
			"status":             "True",
			"reason":             "Provisioned",
			"message":            "",
			"lastTransitionTime": "2026-01-02T03:04:05Z",
		}}},
	}
	assert.Equal(t, want, status)
}

func TestByoCluster_Conditions(t *testing.T) {
	t.Parallel()

	cluster := &infrav1.ByoCluster{}
	assert.Nil(t, cluster.GetConditions())

	conds := []metav1.Condition{{
		Type:   clusterv1.PausedCondition,
		Status: metav1.ConditionTrue,
		Reason: clusterv1.PausedReason,
	}}
	cluster.SetConditions(conds)

	assert.Equal(t, conds, cluster.GetConditions())
	assert.Equal(t, conds, cluster.Status.V1Beta2.Conditions)
	assert.Empty(t, cluster.GetV1Beta1Conditions())
}
