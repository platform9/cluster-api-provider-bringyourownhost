// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta2"
)

const (
	// ByoClusterProvisionedReason is the Ready reason of a provisioned ByoCluster.
	ByoClusterProvisionedReason = "Provisioned"
	// ByoClusterNotProvisionedReason is the Ready reason of a ByoCluster that is not provisioned yet.
	ByoClusterNotProvisionedReason = "NotProvisioned"
)

// setByoMachineReady summarizes the ByoMachine conditions into Ready. A missing BYOHostReady
// condition yields Ready Unknown.
func setByoMachineReady(m *infrav1.ByoMachine) error {
	err := conditions.SetSummaryCondition(m, m, clusterv1.ReadyCondition,
		conditions.ForConditionTypes{infrav1.BYOHostReady})
	if err != nil {
		return fmt.Errorf("set Ready condition on ByoMachine %s/%s: %w", m.Namespace, m.Name, err)
	}
	return nil
}

// setByoClusterReady sets Ready from whether the ByoCluster reports itself provisioned.
func setByoClusterReady(c *infrav1.ByoCluster) {
	cond := metav1.Condition{
		Type:               clusterv1.ReadyCondition,
		Status:             metav1.ConditionFalse,
		Reason:             ByoClusterNotProvisionedReason,
		ObservedGeneration: c.Generation,
	}
	if c.Status.Initialization != nil && c.Status.Initialization.Provisioned {
		cond.Status = metav1.ConditionTrue
		cond.Reason = ByoClusterProvisionedReason
	}
	conditions.Set(c, cond)
}
