// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta2

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestByoMachine_StatusHasNoReadyField(t *testing.T) {
	byoMachine := &ByoMachine{
		Status: ByoMachineStatus{
			Initialization: &ByoMachineInitialization{
				Provisioned: true,
			},
		},
	}

	raw, err := json.Marshal(byoMachine)
	require.NoError(t, err)

	var decoded struct {
		Status map[string]any `json:"status"`
	}
	err = json.Unmarshal(raw, &decoded)
	require.NoError(t, err)

	assert.NotContains(t, decoded.Status, "ready")
	assert.Equal(t, map[string]any{"provisioned": true}, decoded.Status["initialization"])
}

func TestByoMachine_EmptyStatusJSON(t *testing.T) {
	raw, err := json.Marshal(&ByoMachine{})
	require.NoError(t, err)

	var decoded struct {
		Status map[string]any `json:"status"`
	}
	err = json.Unmarshal(raw, &decoded)
	require.NoError(t, err)

	// HostInfo is a struct, so omitempty keeps it; no other status field is set.
	assert.Equal(t, map[string]any{"hostinfo": map[string]any{}}, decoded.Status)
}
