// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	v1beta1conditions "sigs.k8s.io/cluster-api/util/conditions/deprecated/v1beta1"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

// setByoMachineReady mirrors the legacy BYOHostReady condition into the v1beta2 Ready condition,
// which Cluster API copies into the Machine's InfrastructureReady. Once the machine is provisioned,
// Ready stays True so a later BYOHostReady change, such as after a clusterctl move, does not take
// the Machine out of service; the BYOHostReady state is kept in the message instead.
func setByoMachineReady(m *infrav1.ByoMachine) {
	legacy := v1beta1conditions.Get(m, infrav1.BYOHostReady)

	if m.Status.Initialization != nil && m.Status.Initialization.Provisioned {
		cond := metav1.Condition{
			Type:   clusterv1.ReadyCondition,
			Status: metav1.ConditionTrue,
			Reason: infrav1.ByoMachineReadyReason,
		}
		switch {
		case legacy == nil:
			cond.Message = fmt.Sprintf("%s is not reported", infrav1.BYOHostReady)
		case legacy.Status != corev1.ConditionTrue:
			cond.Message = legacyConditionSummary(legacy)
		}
		conditions.Set(m, cond)
		return
	}

	cond := metav1.Condition{
		Type:   clusterv1.ReadyCondition,
		Status: metav1.ConditionUnknown,
		Reason: infrav1.ByoMachineReadyNotYetReportedReason,
	}

	if legacy != nil {
		// The API server rejects any other status, which a legacy condition does not enforce.
		switch status := metav1.ConditionStatus(legacy.Status); status {
		case metav1.ConditionTrue, metav1.ConditionFalse:
			cond.Status = status
		default:
			cond.Status = metav1.ConditionUnknown
		}
		cond.Message = legacy.Message
		cond.Reason = legacy.Reason
		if cond.Reason == "" {
			cond.Reason = infrav1.ByoMachineNotReadyReason
			if cond.Status == metav1.ConditionTrue {
				cond.Reason = infrav1.ByoMachineReadyReason
			}
		}
	}

	conditions.Set(m, cond)
}

// legacyConditionSummary renders a legacy condition as "<Type> is <Status> (<Reason>): <Message>",
// leaving out the reason and message when they are empty.
func legacyConditionSummary(c *clusterv1.Condition) string {
	status := string(c.Status)
	if status == "" {
		status = string(corev1.ConditionUnknown)
	}
	summary := fmt.Sprintf("%s is %s", c.Type, status)
	if c.Reason != "" {
		summary += fmt.Sprintf(" (%s)", c.Reason)
	}
	if c.Message != "" {
		summary += ": " + c.Message
	}
	return summary
}

func setByoClusterReady(c *infrav1.ByoCluster) {
	cond := metav1.Condition{
		Type:   clusterv1.ReadyCondition,
		Status: metav1.ConditionFalse,
		Reason: infrav1.ByoClusterNotProvisionedReason,
	}
	if c.Status.Initialization != nil && c.Status.Initialization.Provisioned {
		cond.Status = metav1.ConditionTrue
		cond.Reason = infrav1.ByoClusterProvisionedReason
	}

	conditions.Set(c, cond)
}
