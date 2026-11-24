// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

func TestByoMachineReconciler_FetchAttachedByoHosts(t *testing.T) {
	const machineName = "m1"

	// attachedHost returns a ByoHost that the manager attached to the machine
	// named machine in namespace: labeled and referenced from its status.
	attachedHost := func(name, namespace, machine string) *infrav1.ByoHost {
		return &infrav1.ByoHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
				Labels:    map[string]string{infrav1.AttachedByoMachineLabel: generateSafeLabelValue(namespace, machine)},
			},
			Status: infrav1.ByoHostStatus{
				MachineRef: &corev1.ObjectReference{
					Kind:      byoMachineKind,
					Namespace: namespace,
					Name:      machine,
				},
			},
		}
	}
	// strandedHost is a host whose status patch failed after the label was set.
	strandedHost := attachedHost("stranded", hostSecretsNamespace, machineName)
	strandedHost.Status.MachineRef = nil
	otherNamespaceHost := attachedHost("h1", "tenant-b", machineName)
	otherNamespaceHost.Labels[infrav1.AttachedByoMachineLabel] = generateSafeLabelValue(hostSecretsNamespace, machineName)

	testCases := []struct {
		name      string
		hosts     []client.Object
		wantHosts []string
	}{
		{
			name:      "labeled host referenced by the machine",
			hosts:     []client.Object{attachedHost("h1", hostSecretsNamespace, machineName)},
			wantHosts: []string{"h1"},
		},
		{
			name:      "labeled host in another namespace",
			hosts:     []client.Object{otherNamespaceHost},
			wantHosts: []string{},
		},
		{
			name:      "host labeled for another machine",
			hosts:     []client.Object{attachedHost("h1", hostSecretsNamespace, "m2")},
			wantHosts: []string{},
		},
		{
			name:      "labeled host without a machine reference",
			hosts:     []client.Object{strandedHost},
			wantHosts: []string{"stranded"},
		},
		{
			name: "two labeled hosts",
			hosts: []client.Object{
				attachedHost("h1", hostSecretsNamespace, machineName),
				attachedHost("h2", hostSecretsNamespace, machineName),
			},
			wantHosts: []string{"h1", "h2"},
		},
		{
			name: "a host of another machine does not hide the right one",
			hosts: []client.Object{
				attachedHost("h1", hostSecretsNamespace, "m2"),
				attachedHost("h2", hostSecretsNamespace, machineName),
			},
			wantHosts: []string{"h2"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, clientgoscheme.AddToScheme(scheme))
			require.NoError(t, infrav1.AddToScheme(scheme))
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.hosts...).Build()
			r := &ByoMachineReconciler{Client: c, APIReader: c, Scheme: scheme}

			got, err := r.FetchAttachedByoHosts(t.Context(), machineName, hostSecretsNamespace)
			require.NoError(t, err)

			gotNames := make([]string, 0, len(got))
			for _, host := range got {
				gotNames = append(gotNames, host.Name)
			}
			assert.ElementsMatch(t, tc.wantHosts, gotNames)
		})
	}
}
