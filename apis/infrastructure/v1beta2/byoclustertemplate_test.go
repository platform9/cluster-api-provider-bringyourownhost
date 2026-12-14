// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta2

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestByoClusterTemplate_TemplateMetadataJSON(t *testing.T) {
	testCases := []struct {
		name     string
		metadata clusterv1.ObjectMeta
		want     map[string]any
	}{
		{
			name:     "empty template metadata",
			metadata: clusterv1.ObjectMeta{},
			want:     nil,
		},
		{
			name: "template metadata with labels",
			metadata: clusterv1.ObjectMeta{
				Labels: map[string]string{"a": "b"},
			},
			want: map[string]any{
				"labels": map[string]any{"a": "b"},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			template := &ByoClusterTemplate{
				Spec: ByoClusterTemplateSpec{
					Template: ByoClusterTemplateResource{
						ObjectMeta: tc.metadata,
					},
				},
			}

			raw, err := json.Marshal(template)
			require.NoError(t, err)

			var decoded struct {
				Spec struct {
					Template map[string]any `json:"template"`
				} `json:"spec"`
			}
			err = json.Unmarshal(raw, &decoded)
			require.NoError(t, err)

			got, found := decoded.Spec.Template["metadata"]
			if tc.want == nil {
				assert.False(t, found, "spec.template.metadata should be omitted, got %v", got)
				return
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
