// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta2"
)

func TestSetByoMachineReady(t *testing.T) {
	testCases := []struct {
		name       string
		hostReady  *metav1.Condition
		wantStatus metav1.ConditionStatus
	}{
		{
			name: "BYOHostReady true",
			hostReady: &metav1.Condition{
				Type:   infrav1.BYOHostReady,
				Status: metav1.ConditionTrue,
				Reason: infrav1.BYOHostReadyReason,
			},
			wantStatus: metav1.ConditionTrue,
		},
		{
			name: "BYOHostReady false",
			hostReady: &metav1.Condition{
				Type:   infrav1.BYOHostReady,
				Status: metav1.ConditionFalse,
				Reason: infrav1.BYOHostsUnavailableReason,
			},
			wantStatus: metav1.ConditionFalse,
		},
		{
			name:       "BYOHostReady missing",
			wantStatus: metav1.ConditionUnknown,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			m := &infrav1.ByoMachine{}
			if tc.hostReady != nil {
				conditions.Set(m, *tc.hostReady)
			}

			err := setByoMachineReady(m)
			require.NoError(t, err)

			got := conditions.Get(m, clusterv1.ReadyCondition)
			require.NotNil(t, got)
			assert.Equal(t, tc.wantStatus, got.Status)
		})
	}
}

func TestSetByoClusterReady(t *testing.T) {
	testCases := []struct {
		name       string
		init       *infrav1.ByoClusterInitialization
		wantStatus metav1.ConditionStatus
		wantReason string
	}{
		{
			name:       "provisioned",
			init:       &infrav1.ByoClusterInitialization{Provisioned: true},
			wantStatus: metav1.ConditionTrue,
			wantReason: infrav1.ByoClusterProvisionedReason,
		},
		{
			name:       "initialization nil",
			wantStatus: metav1.ConditionFalse,
			wantReason: infrav1.ByoClusterNotProvisionedReason,
		},
		{
			name:       "provisioned false",
			init:       &infrav1.ByoClusterInitialization{},
			wantStatus: metav1.ConditionFalse,
			wantReason: infrav1.ByoClusterNotProvisionedReason,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c := &infrav1.ByoCluster{}
			c.Status.Initialization = tc.init

			setByoClusterReady(c)

			got := conditions.Get(c, clusterv1.ReadyCondition)
			require.NotNil(t, got)
			assert.Equal(t, tc.wantStatus, got.Status)
			assert.Equal(t, tc.wantReason, got.Reason)
		})
	}
}
