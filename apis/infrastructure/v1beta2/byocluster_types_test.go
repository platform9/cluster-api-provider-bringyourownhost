// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta2

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
			name: "provisioned",
			status: ByoClusterStatus{
				Initialization: &ByoClusterInitialization{
					Provisioned: true,
				},
			},
			want: map[string]any{
				"initialization": map[string]any{"provisioned": true},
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
