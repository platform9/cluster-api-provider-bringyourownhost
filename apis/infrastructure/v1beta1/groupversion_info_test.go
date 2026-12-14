// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1_test

import (
	"bufio"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
)

const chartWorkloadPath = "../../../charts/templates/workload.yaml"

// chartCRDs returns the CustomResourceDefinitions in the generated helm chart.
func chartCRDs(t *testing.T) []apiextensionsv1.CustomResourceDefinition {
	t.Helper()

	f, err := os.Open(chartWorkloadPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })

	var crds []apiextensionsv1.CustomResourceDefinition
	reader := utilyaml.NewYAMLReader(bufio.NewReader(f))
	for {
		doc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)

		var typeMeta metav1.TypeMeta
		err = yaml.Unmarshal(doc, &typeMeta)
		require.NoError(t, err)
		if typeMeta.Kind != "CustomResourceDefinition" {
			continue
		}

		var crd apiextensionsv1.CustomResourceDefinition
		err = yaml.Unmarshal(doc, &crd)
		require.NoError(t, err)
		crds = append(crds, crd)
	}
	return crds
}

// TestGroupVersion_ContractLabels checks that every BYOH CRD declares the Cluster API v1beta1 and
// v1beta2 contracts for the v1beta1 API, which is the only version it serves and stores.
func TestGroupVersion_ContractLabels(t *testing.T) {
	t.Parallel()

	wantCRDs := []string{
		"bootstrapkubeconfigs.infrastructure.cluster.x-k8s.io",
		"byoclusters.infrastructure.cluster.x-k8s.io",
		"byoclustertemplates.infrastructure.cluster.x-k8s.io",
		"byohostagentupgrades.infrastructure.cluster.x-k8s.io",
		"byohosts.infrastructure.cluster.x-k8s.io",
		"byomachines.infrastructure.cluster.x-k8s.io",
		"byomachinetemplates.infrastructure.cluster.x-k8s.io",
		"k8sinstallerconfigs.infrastructure.cluster.x-k8s.io",
		"k8sinstallerconfigtemplates.infrastructure.cluster.x-k8s.io",
	}
	wantLabels := map[string]string{
		"cluster.x-k8s.io/v1beta1": infrav1.GroupVersion.Version,
		"cluster.x-k8s.io/v1beta2": infrav1.GroupVersion.Version,
	}
	wantVersions := []string{infrav1.GroupVersion.Version}

	crds := chartCRDs(t)

	names := make([]string, 0, len(crds))
	for _, crd := range crds {
		names = append(names, crd.Name)
	}
	require.ElementsMatch(t, wantCRDs, names)

	for _, crd := range crds {
		t.Run(crd.Name, func(t *testing.T) {
			t.Parallel()

			var served, stored []string
			for _, v := range crd.Spec.Versions {
				if v.Served {
					served = append(served, v.Name)
				}
				if v.Storage {
					stored = append(stored, v.Name)
				}
			}

			for key, want := range wantLabels {
				assert.Equal(t, want, crd.Labels[key], "label %s", key)
			}
			assert.Equal(t, wantVersions, served, "served versions")
			assert.Equal(t, wantVersions, stored, "storage versions")
		})
	}
}
