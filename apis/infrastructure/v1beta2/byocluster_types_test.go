// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta2

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestByoCluster_StatusJSON(t *testing.T) {
	testCases := []struct {
		name   string
		status ByoClusterStatus
		want   map[string]any
	}{
		{
			name:   "empty status",
			status: ByoClusterStatus{},
			want:   map[string]any{},
		},
		{
			name: "provisioned with a condition",
			status: ByoClusterStatus{
				Initialization: &ByoClusterInitialization{
					Provisioned: true,
				},
				Conditions: []metav1.Condition{
					{
						Type:               "Ready",
						Status:             metav1.ConditionTrue,
						Reason:             "Ready",
						LastTransitionTime: metav1.Unix(0, 0).Rfc3339Copy(),
					},
				},
			},
			want: map[string]any{
				"initialization": map[string]any{"provisioned": true},
				"conditions": []any{
					map[string]any{
						"type":               "Ready",
						"status":             "True",
						"reason":             "Ready",
						"message":            "",
						"lastTransitionTime": "1970-01-01T00:00:00Z",
					},
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(&ByoCluster{Status: tc.status})
			require.NoError(t, err)

			var decoded struct {
				Status map[string]any `json:"status"`
			}
			err = json.Unmarshal(raw, &decoded)
			require.NoError(t, err)

			assert.Equal(t, tc.want, decoded.Status)
		})
	}
}
