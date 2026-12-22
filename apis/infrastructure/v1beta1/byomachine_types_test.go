// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

var testTransitionTime = metav1.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func marshalStatus(t *testing.T, obj any) map[string]any {
	t.Helper()

	data, err := json.Marshal(obj)
	require.NoError(t, err)

	var got map[string]any
	err = json.Unmarshal(data, &got)
	require.NoError(t, err)

	status, ok := got["status"].(map[string]any)
	require.True(t, ok, "status is not an object: %v", got["status"])
	return status
}

func TestByoMachine_StatusJSON(t *testing.T) {
	t.Parallel()

	machine := &infrav1.ByoMachine{
		Status: infrav1.ByoMachineStatus{
			Ready:          true,
			Initialization: &infrav1.ByoMachineInitialization{Provisioned: true},
			Conditions: clusterv1.Conditions{{
				Type:               infrav1.BYOHostReady,
				Status:             corev1.ConditionTrue,
				Severity:           clusterv1.ConditionSeverityNone,
				LastTransitionTime: testTransitionTime,
			}},
		},
	}
	machine.SetConditions([]metav1.Condition{{
		Type:               clusterv1.ReadyCondition,
		Status:             metav1.ConditionTrue,
		Reason:             infrav1.ByoMachineReadyReason,
		LastTransitionTime: testTransitionTime,
	}})

	status := marshalStatus(t, machine)

	want := map[string]any{
		"hostinfo":       map[string]any{},
		"ready":          true,
		"initialization": map[string]any{"provisioned": true},
		"conditions": []any{map[string]any{
			"type":               "BYOHostReady",
			"status":             "True",
			"lastTransitionTime": "2026-01-02T03:04:05Z",
		}},
		"v1beta2": map[string]any{"conditions": []any{map[string]any{
			"type":               "Ready",
			"status":             "True",
			"reason":             "Ready",
			"message":            "",
			"lastTransitionTime": "2026-01-02T03:04:05Z",
		}}},
	}
	assert.Equal(t, want, status)
}

func TestByoMachine_Conditions(t *testing.T) {
	t.Parallel()

	machine := &infrav1.ByoMachine{}
	assert.Nil(t, machine.GetConditions())

	conds := []metav1.Condition{{
		Type:   clusterv1.PausedCondition,
		Status: metav1.ConditionFalse,
		Reason: clusterv1.NotPausedReason,
	}}
	machine.SetConditions(conds)

	assert.Equal(t, conds, machine.GetConditions())
	assert.Equal(t, conds, machine.Status.V1Beta2.Conditions)
	assert.Empty(t, machine.GetV1Beta1Conditions())
}
