// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package types

import (
	"encoding/json"
	"testing"
)

func TestTokenResponseUnmarshal(t *testing.T) {
	// Test JSON unmarshaling of TokenResponse
	jsonData := []byte(`{
		"id_token": "test-token"
	}`)

	var tokenResponse TokenResponse
	err := json.Unmarshal(jsonData, &tokenResponse)
	if err != nil {
		t.Fatalf("Failed to unmarshal TokenResponse: %v", err)
	}

	// Verify token
	if tokenResponse.IDToken != "test-token" {
		t.Errorf("Expected IDToken = \"test-token\", got %q", tokenResponse.IDToken)
	}
}
