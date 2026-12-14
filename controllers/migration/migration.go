// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// Package migration moves BYOH objects stored as v1beta1 to v1beta2 storage
// and then drops v1beta1 from each CRD's status.storedVersions.
package migration

import (
	"context"
	"fmt"
	"slices"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	infrav1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta2"
)

// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get,resourceNames=bootstrapkubeconfigs.infrastructure.cluster.x-k8s.io;byoclusters.infrastructure.cluster.x-k8s.io;byoclustertemplates.infrastructure.cluster.x-k8s.io;byohostagentupgrades.infrastructure.cluster.x-k8s.io;byohosts.infrastructure.cluster.x-k8s.io;byomachines.infrastructure.cluster.x-k8s.io;byomachinetemplates.infrastructure.cluster.x-k8s.io;k8sinstallerconfigs.infrastructure.cluster.x-k8s.io;k8sinstallerconfigtemplates.infrastructure.cluster.x-k8s.io
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions/status,verbs=patch,resourceNames=bootstrapkubeconfigs.infrastructure.cluster.x-k8s.io;byoclusters.infrastructure.cluster.x-k8s.io;byoclustertemplates.infrastructure.cluster.x-k8s.io;byohostagentupgrades.infrastructure.cluster.x-k8s.io;byohosts.infrastructure.cluster.x-k8s.io;byomachines.infrastructure.cluster.x-k8s.io;byomachinetemplates.infrastructure.cluster.x-k8s.io;k8sinstallerconfigs.infrastructure.cluster.x-k8s.io;k8sinstallerconfigtemplates.infrastructure.cluster.x-k8s.io
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=k8sinstallerconfigtemplates/status,verbs=update

// listPageSize bounds how many objects one list call returns.
const listPageSize = 100

// Kinds that cleanLegacyFields or the tests refer to by name.
const (
	kindByoCluster         = "ByoCluster"
	kindByoClusterTemplate = "ByoClusterTemplate"
	kindByoHost            = "ByoHost"
	kindByoMachine         = "ByoMachine"
)

// CRD is a BYOH CustomResourceDefinition the Migrator moves to v1beta2
// storage.
type CRD struct {
	// Name is the CRD's metadata.name.
	Name string
	// Kind is the kind the CRD serves.
	Kind string
	// HasStatus is true when the CRD has a status subresource.
	HasStatus bool
}

// BYOHCRDs lists every BYOH CRD.
var BYOHCRDs = []CRD{
	{Name: "bootstrapkubeconfigs.infrastructure.cluster.x-k8s.io", Kind: "BootstrapKubeconfig", HasStatus: true},
	{Name: "byoclusters.infrastructure.cluster.x-k8s.io", Kind: kindByoCluster, HasStatus: true},
	{Name: "byoclustertemplates.infrastructure.cluster.x-k8s.io", Kind: kindByoClusterTemplate, HasStatus: false},
	{Name: "byohostagentupgrades.infrastructure.cluster.x-k8s.io", Kind: "ByoHostAgentUpgrade", HasStatus: true},
	{Name: "byohosts.infrastructure.cluster.x-k8s.io", Kind: kindByoHost, HasStatus: true},
	{Name: "byomachines.infrastructure.cluster.x-k8s.io", Kind: kindByoMachine, HasStatus: true},
	{Name: "byomachinetemplates.infrastructure.cluster.x-k8s.io", Kind: "ByoMachineTemplate", HasStatus: true},
	{Name: "k8sinstallerconfigs.infrastructure.cluster.x-k8s.io", Kind: "K8sInstallerConfig", HasStatus: true},
	{Name: "k8sinstallerconfigtemplates.infrastructure.cluster.x-k8s.io", Kind: "K8sInstallerConfigTemplate", HasStatus: true},
}

// Migrator rewrites every object of each CRD so that it is stored as
// v1beta2, then sets the CRD's status.storedVersions to [v1beta2]. It is a
// manager.Runnable that needs leader election, and it runs after the webhook
// server is up because ByoHost writes go through this manager's webhook.
type Migrator struct {
	// Reader lists objects and reads CRDs. It must not be a cache.
	Reader client.Reader
	// Client writes objects and CRD status.
	Client client.Client
	// CRDs are the CRDs to migrate.
	CRDs []CRD
}

// Start migrates each CRD in turn. It is idempotent, so after an error the
// manager exits and the next run finishes the job.
func (m *Migrator) Start(ctx context.Context) error {
	for _, crd := range m.CRDs {
		if err := m.migrateCRD(ctx, crd); err != nil {
			return fmt.Errorf("migrate %s to %s storage: %w", crd.Name, infrav1.GroupVersion.Version, err)
		}
	}
	return nil
}

func (m *Migrator) migrateCRD(ctx context.Context, crd CRD) error {
	logger := log.FromContext(ctx).WithValues("crd", crd.Name)

	def := &apiextensionsv1.CustomResourceDefinition{}
	if err := m.Reader.Get(ctx, client.ObjectKey{Name: crd.Name}, def); err != nil {
		if apierrors.IsNotFound(err) {
			logger.Info("CRD not installed, skipping storage migration")
			return nil
		}
		return fmt.Errorf("get CRD: %w", err)
	}
	if slices.Equal(def.Status.StoredVersions, []string{infrav1.GroupVersion.Version}) {
		return nil
	}

	logger.Info("migrating objects to new storage version", "storedVersions", def.Status.StoredVersions)
	migrated := 0
	for page := ""; ; {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(infrav1.GroupVersion.WithKind(crd.Kind + "List"))
		if err := m.Reader.List(ctx, list, client.Limit(listPageSize), client.Continue(page)); err != nil {
			return fmt.Errorf("list %s: %w", crd.Kind, err)
		}
		for i := range list.Items {
			if err := m.migrateObject(ctx, crd, &list.Items[i]); err != nil {
				return err
			}
		}
		migrated += len(list.Items)
		page = list.GetContinue()
		if page == "" {
			break
		}
	}

	// The optimistic lock fails the patch if the API server recorded another
	// stored version since the get.
	patch := client.MergeFromWithOptions(def.DeepCopy(), client.MergeFromWithOptimisticLock{})
	def.Status.StoredVersions = []string{infrav1.GroupVersion.Version}
	if err := m.Client.Status().Patch(ctx, def, patch); err != nil {
		return fmt.Errorf("set storedVersions: %w", err)
	}
	logger.Info("storage migration done", "objects", migrated)
	return nil
}

// migrateObject writes obj back with its legacy fields removed. The
// write re-encodes the object at the storage version even when nothing
// changed. An object deleted since it was listed is skipped.
func (m *Migrator) migrateObject(ctx context.Context, crd CRD, obj *unstructured.Unstructured) error {
	key := client.ObjectKeyFromObject(obj)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cleanLegacyFields(obj)
		var err error
		if crd.HasStatus {
			err = m.Client.Status().Update(ctx, obj)
		} else {
			err = m.Client.Update(ctx, obj)
		}
		if !apierrors.IsConflict(err) {
			return err
		}
		// Another writer changed the object since it was read, so read it
		// again before the retry.
		fresh := &unstructured.Unstructured{}
		fresh.SetGroupVersionKind(obj.GroupVersionKind())
		if getErr := m.Reader.Get(ctx, key, fresh); getErr != nil {
			return getErr
		}
		*obj = *fresh
		return err
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("update %s %s: %w", crd.Kind, key, err)
	}
	return nil
}

// cleanLegacyFields removes fields that the v1beta2 schema rejects or no
// longer has, and reports whether it changed obj.
//
// Legacy conditions have no reason, so conditions without one are dropped;
// conditions a controller has already written in the v1beta2 format are
// kept. A kept condition gets the empty message v1beta2 requires.
func cleanLegacyFields(obj *unstructured.Unstructured) bool {
	changed := false

	// v1beta2 requires a ByoClusterTemplate's template metadata to have at
	// least one property, and typed v1beta1 clients wrote an unset one as {}.
	if obj.GetKind() == kindByoClusterTemplate {
		spec, _ := obj.Object["spec"].(map[string]any)
		template, _ := spec["template"].(map[string]any)
		if metadata, ok := template["metadata"].(map[string]any); ok && len(metadata) == 0 {
			delete(template, "metadata")
			changed = true
		}
	}

	status, ok := obj.Object["status"].(map[string]any)
	if !ok {
		return changed
	}

	if conditions, ok := status["conditions"].([]any); ok {
		kept := make([]any, 0, len(conditions))
		for _, c := range conditions {
			condition, ok := c.(map[string]any)
			if !ok {
				kept = append(kept, c)
				continue
			}
			if reason, _ := condition["reason"].(string); reason == "" {
				changed = true
				continue
			}
			if _, ok := condition["message"]; !ok {
				condition["message"] = ""
				changed = true
			}
			kept = append(kept, condition)
		}
		if len(kept) == 0 && len(conditions) > 0 {
			delete(status, "conditions")
		} else {
			status["conditions"] = kept
		}
	}

	// K8sInstallerConfig keeps status.ready in v1beta2.
	switch obj.GetKind() {
	case kindByoMachine, kindByoCluster:
		if _, ok := status["ready"]; ok {
			delete(status, "ready")
			changed = true
		}
	}

	if _, ok := status["failureDomains"].(map[string]any); ok {
		delete(status, "failureDomains")
		changed = true
	}
	return changed
}
