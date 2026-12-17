// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	conditions "sigs.k8s.io/cluster-api/util/conditions/deprecated/v1beta1"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

const (
	testTargetVersion = "v2.0.0"
	testRolloutUID    = types.UID("this-rollout")
)

func TestClampToInt32(t *testing.T) {
	tests := []struct {
		name  string
		input int
		want  int32
	}{
		{name: "zero", input: 0, want: 0},
		{name: "typical host count", input: 7, want: 7},
		{name: "at upper bound", input: math.MaxInt32, want: math.MaxInt32},
		{name: "above upper bound saturates", input: math.MaxInt32 + 1, want: math.MaxInt32},
		{name: "at lower bound", input: math.MinInt32, want: math.MinInt32},
		{name: "below lower bound saturates", input: math.MinInt32 - 1, want: math.MinInt32},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := clampToInt32(tc.input)
			assert.Equal(t, tc.want, got)
		})
	}
}

// newAssignment returns a testTargetVersion assignment by rollout, made ago ago.
func newAssignment(rollout types.UID, ago time.Duration) *infrastructurev1beta1.DesiredAgentSpec {
	return &infrastructurev1beta1.DesiredAgentSpec{
		Version:    testTargetVersion,
		PackageURL: "registry.example.com/agent:" + testTargetVersion,
		AssignedAt: metav1.NewTime(time.Now().Add(-ago).Truncate(time.Second)),
		RolloutUID: rollout,
	}
}

// newUpgradeHost returns a connected host on v1.0.0 with desired assigned.
func newUpgradeHost(desired *infrastructurev1beta1.DesiredAgentSpec) *infrastructurev1beta1.ByoHost {
	host := &infrastructurev1beta1.ByoHost{
		ObjectMeta: metav1.ObjectMeta{Name: "host"},
		Spec:       infrastructurev1beta1.ByoHostSpec{DesiredAgent: desired},
		Status:     infrastructurev1beta1.ByoHostStatus{AgentVersion: "v1.0.0"},
	}
	conditions.MarkTrue(host, infrastructurev1beta1.AgentConnected)
	return host
}

// markUpgradeFailed sets AgentUpgradeSucceeded False with reason, changed offset after the assignment.
func markUpgradeFailed(host *infrastructurev1beta1.ByoHost, reason string, offset time.Duration) {
	cond := conditions.FalseCondition(infrastructurev1beta1.AgentUpgradeSucceeded, reason, clusterv1.ConditionSeverityWarning, "")
	cond.LastTransitionTime = metav1.NewTime(host.Spec.DesiredAgent.AssignedAt.Add(offset))
	host.Status.Conditions = append(host.Status.Conditions, *cond)
}

// failedHost returns a host whose agent recorded a failure of its assignment by rollout, made ago ago.
func failedHost(rollout types.UID, ago time.Duration) *infrastructurev1beta1.ByoHost {
	host := newUpgradeHost(newAssignment(rollout, ago))
	markUpgradeFailed(host, infrastructurev1beta1.PackageInstallFailedReason, 0)
	host.Status.FailedAgentUpgrade = host.Spec.DesiredAgent.DeepCopy()
	return host
}

func TestAgentUpgradeFailed(t *testing.T) {
	withFailure := func(reason string, offset time.Duration) *infrastructurev1beta1.ByoHost {
		host := newUpgradeHost(newAssignment(testRolloutUID, 0))
		markUpgradeFailed(host, reason, offset)
		return host
	}
	staleRecord := failedHost(testRolloutUID, time.Hour)
	staleRecord.Spec.DesiredAgent = newAssignment(testRolloutUID, 0)
	succeeded := newUpgradeHost(newAssignment(testRolloutUID, 0))
	conditions.MarkTrue(succeeded, infrastructurev1beta1.AgentUpgradeSucceeded)

	testCases := []struct {
		name string
		host *infrastructurev1beta1.ByoHost
		want bool
	}{
		{
			name: "no assignment",
			host: newUpgradeHost(nil),
			want: false,
		},
		{
			name: "no condition",
			host: newUpgradeHost(newAssignment(testRolloutUID, 0)),
			want: false,
		},
		{
			name: "condition true",
			host: succeeded,
			want: false,
		},
		{
			name: "recorded failure of this assignment",
			host: failedHost(testRolloutUID, 0),
			want: true,
		},
		{
			name: "recorded failure of an earlier assignment",
			host: staleRecord,
			want: false,
		},
		{
			name: "older agent, install failure after the assignment",
			host: withFailure(infrastructurev1beta1.PackageInstallFailedReason, time.Second),
			want: true,
		},
		{
			name: "older agent, install failure at the assignment",
			host: withFailure(infrastructurev1beta1.PackageInstallFailedReason, 0),
			want: true,
		},
		{
			name: "older agent, pull failure after the assignment",
			host: withFailure(infrastructurev1beta1.AgentPackagePullFailedReason, time.Second),
			want: false,
		},
		{
			name: "older agent, install failure before the assignment",
			host: withFailure(infrastructurev1beta1.PackageInstallFailedReason, -time.Second),
			want: false,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := agentUpgradeFailed(tc.host)
			assert.Equal(t, tc.want, got)
		})
	}
}

// summaryNames is hostSummary as sorted host names, for comparison.
type summaryNames struct {
	converged      []string
	inFlight       []string
	failed         []string
	notYetUpgraded []string
	unavailable    []string
}

func namesOf(s *hostSummary) summaryNames {
	names := func(hosts []*infrastructurev1beta1.ByoHost) []string {
		var out []string
		for _, h := range hosts {
			out = append(out, h.Name)
		}
		return out
	}
	var unavailable []string
	for name := range s.unavailable {
		unavailable = append(unavailable, name)
	}
	slices.Sort(unavailable)
	return summaryNames{
		converged:      names(s.converged),
		inFlight:       names(s.inFlight),
		failed:         names(s.failed),
		notYetUpgraded: names(s.notYetUpgraded),
		unavailable:    unavailable,
	}
}

func TestSummarizeHosts(t *testing.T) {
	const perHostTimeout = 10 * time.Minute
	host := []string{"host"}

	converged := newUpgradeHost(nil)
	converged.Status.AgentVersion = testTargetVersion
	disconnected := newUpgradeHost(nil)
	conditions.MarkFalse(disconnected, infrastructurev1beta1.AgentConnected, infrastructurev1beta1.HeartbeatTimeoutReason, clusterv1.ConditionSeverityWarning, "")
	otherVersion := newUpgradeHost(newAssignment("other-rollout", 0))
	otherVersion.Spec.DesiredAgent.Version = "v3.0.0"

	testCases := []struct {
		name string
		host *infrastructurev1beta1.ByoHost
		want summaryNames
	}{
		{
			name: "converged",
			host: converged,
			want: summaryNames{converged: host},
		},
		{
			name: "unassigned",
			host: newUpgradeHost(nil),
			want: summaryNames{notYetUpgraded: host},
		},
		{
			name: "unassigned and disconnected",
			host: disconnected,
			want: summaryNames{
				notYetUpgraded: host,
				unavailable:    host,
			},
		},
		{
			name: "this rollout, in flight",
			host: newUpgradeHost(newAssignment(testRolloutUID, 0)),
			want: summaryNames{
				inFlight:    host,
				unavailable: host,
			},
		},
		{
			name: "this rollout, past perHostTimeout",
			host: newUpgradeHost(newAssignment(testRolloutUID, time.Hour)),
			want: summaryNames{
				failed:      host,
				unavailable: host,
			},
		},
		{
			name: "this rollout, recorded failure",
			host: failedHost(testRolloutUID, 0),
			want: summaryNames{
				failed:      host,
				unavailable: host,
			},
		},
		{
			name: "earlier rollout, in flight",
			host: newUpgradeHost(newAssignment("earlier-rollout", 0)),
			want: summaryNames{unavailable: host},
		},
		{
			name: "earlier rollout, past perHostTimeout",
			host: newUpgradeHost(newAssignment("earlier-rollout", time.Hour)),
			want: summaryNames{notYetUpgraded: host},
		},
		{
			name: "earlier rollout, recorded failure",
			host: failedHost("earlier-rollout", 0),
			want: summaryNames{notYetUpgraded: host},
		},
		{
			name: "other target version",
			host: otherVersion,
			want: summaryNames{notYetUpgraded: host},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			summary := summarizeHosts([]infrastructurev1beta1.ByoHost{*tc.host}, testTargetVersion, testRolloutUID, perHostTimeout)
			got := namesOf(&summary)
			assert.Equal(t, tc.want, got)
		})
	}
}
