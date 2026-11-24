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

func TestByoMachineReconciler_FetchAttachedByoHost(t *testing.T) {
	const machineName = "m1"
	labelValue := generateSafeLabelValue(hostSecretsNamespace, machineName)

	// attachedHost returns a ByoHost that the manager attached to the machine
	// named machine in namespace: labeled and referenced from its status.
	attachedHost := func(name, namespace, machine string) *infrav1.ByoHost {
		return &infrav1.ByoHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
				Labels:    map[string]string{infrav1.AttachedByoMachineLabel: labelValue},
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
	labelOnly := attachedHost("labeled-only", hostSecretsNamespace, machineName)
	labelOnly.Status.MachineRef = nil

	testCases := []struct {
		name     string
		hosts    []client.Object
		wantHost string
		wantErr  bool
	}{
		{
			name:     "labeled host referenced by the machine",
			hosts:    []client.Object{attachedHost("h1", hostSecretsNamespace, machineName)},
			wantHost: "h1",
			wantErr:  false,
		},
		{
			name:     "labeled host in another namespace",
			hosts:    []client.Object{attachedHost("h1", "tenant-b", machineName)},
			wantHost: "",
			wantErr:  false,
		},
		{
			name:     "labeled host referenced by another machine",
			hosts:    []client.Object{attachedHost("h1", hostSecretsNamespace, "m2")},
			wantHost: "",
			wantErr:  false,
		},
		{
			name:     "labeled host without a machine reference",
			hosts:    []client.Object{labelOnly},
			wantHost: "",
			wantErr:  false,
		},
		{
			name: "two hosts reference the machine",
			hosts: []client.Object{
				attachedHost("h1", hostSecretsNamespace, machineName),
				attachedHost("h2", hostSecretsNamespace, machineName),
			},
			wantHost: "",
			wantErr:  true,
		},
		{
			name: "a host of another machine does not hide the right one",
			hosts: []client.Object{
				attachedHost("h1", hostSecretsNamespace, "m2"),
				attachedHost("h2", hostSecretsNamespace, machineName),
			},
			wantHost: "h2",
			wantErr:  false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, clientgoscheme.AddToScheme(scheme))
			require.NoError(t, infrav1.AddToScheme(scheme))
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.hosts...).Build()
			r := &ByoMachineReconciler{Client: c, APIReader: c, Scheme: scheme}

			got, err := r.FetchAttachedByoHost(t.Context(), machineName, hostSecretsNamespace)

			if tc.wantErr {
				require.Error(t, err)
				assert.Nil(t, got)

				return
			}
			require.NoError(t, err)
			if tc.wantHost == "" {
				assert.Nil(t, got)

				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tc.wantHost, got.Name)
		})
	}
}
