// Copyright 2022 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package v1beta1

import (
	"context"
	b64 "encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/platform9/cluster-api-provider-bringyourownhost/common/hostname"
)

var (
	// errStatusWriteDenied is the error for a requester that may not write the
	// status of a BootstrapKubeconfig.
	errStatusWriteDenied = errors.New("status write denied")
)

// log is for logging in this package.
var bootstrapkubeconfiglog = logf.Log.WithName("bootstrapkubeconfig-resource")

// APIServerURLScheme is the url scheme for the APIServer
const APIServerURLScheme = "https"

// DefaultTokenExpiry is how long a bootstrap token is valid after it is issued.
const DefaultTokenExpiry = 30 * time.Minute

// SetupWebhookWithManager registers the webhooks.
func (r *BootstrapKubeconfig) SetupWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).
		For(r).
		WithValidator(r).
		WithDefaulter(&BootstrapKubeconfigDefaulter{}).
		Complete()
}

//+kubebuilder:webhook:path=/mutate-infrastructure-cluster-x-k8s-io-v1beta1-bootstrapkubeconfig,mutating=true,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=bootstrapkubeconfigs,verbs=create,versions=v1beta1,name=mbootstrapkubeconfig.kb.io,admissionReviewVersions=v1
//+kubebuilder:webhook:path=/validate-infrastructure-cluster-x-k8s-io-v1beta1-bootstrapkubeconfig,mutating=false,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=bootstrapkubeconfigs;bootstrapkubeconfigs/status,verbs=create;update,versions=v1beta1,name=vbootstrapkubeconfig.kb.io,admissionReviewVersions=v1

var _ admission.CustomValidator = &BootstrapKubeconfig{}
var _ admission.CustomDefaulter = &BootstrapKubeconfigDefaulter{}

// +k8s:deepcopy-gen=false
// BootstrapKubeconfigDefaulter fills in the field a caller must not own: who
// created the object. It is taken from the admission request rather than the
// object body, so a caller cannot claim an identity it was not given.
type BootstrapKubeconfigDefaulter struct{}

// Default implements admission.CustomDefaulter.
func (d *BootstrapKubeconfigDefaulter) Default(ctx context.Context, obj runtime.Object) error {
	bootstrapKubeconfig, ok := obj.(*BootstrapKubeconfig)
	if !ok {
		return fmt.Errorf("expected a BootstrapKubeconfig but got a %T", obj)
	}
	bootstrapkubeconfiglog.Info("default", "name", bootstrapKubeconfig.Name)

	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return fmt.Errorf("read the admission request for BootstrapKubeconfig %q: %w", bootstrapKubeconfig.Name, err)
	}

	// Always overwrite so that callers have no control over the CreatedBy field
	// and instead it accurately captures the user from the request.
	bootstrapKubeconfig.Spec.CreatedBy = req.UserInfo.Username

	return nil
}

func (r *BootstrapKubeconfig) ValidateCreate(_ context.Context, obj runtime.Object) (admission.Warnings, error) {
	bootstrapKubeconfig, ok := obj.(*BootstrapKubeconfig)
	if !ok {
		return nil, fmt.Errorf("expected a BootstrapKubeconfig but got a %T", obj)
	}
	bootstrapkubeconfiglog.Info("validate create", "name", bootstrapKubeconfig.Name)

	if err := bootstrapKubeconfig.validateAPIServer(); err != nil {
		return nil, err
	}

	if err := bootstrapKubeconfig.validateCAData(); err != nil {
		return nil, err
	}

	if err := bootstrapKubeconfig.validateHostName(); err != nil {
		return nil, err
	}

	return nil, nil
}

// ValidateUpdate implements admission.CustomValidator. Only the manager and
// cluster admins may write the status: the approver decides from it which
// request a token may get approved.
func (r *BootstrapKubeconfig) ValidateUpdate(ctx context.Context, oldObj, newObj runtime.Object) (admission.Warnings, error) {
	bootstrapKubeconfig, ok := newObj.(*BootstrapKubeconfig)
	if !ok {
		return nil, fmt.Errorf("expected a BootstrapKubeconfig but got a %T", newObj)
	}
	if _, ok := oldObj.(*BootstrapKubeconfig); !ok {
		return nil, fmt.Errorf("expected a BootstrapKubeconfig but got a %T", oldObj)
	}
	bootstrapkubeconfiglog.Info("validate update", "name", bootstrapKubeconfig.Name)

	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the admission request for BootstrapKubeconfig %q: %w", bootstrapKubeconfig.Name, err)
	}

	_, isManager := managerServiceAccounts()[req.UserInfo.Username]
	isClusterAdmin := slices.Contains(req.UserInfo.Groups, clusterAdminGroup)
	if req.SubResource == "status" && !isManager && !isClusterAdmin {
		return nil, fmt.Errorf("user %q cannot write the status of BootstrapKubeconfig %q: %w", req.UserInfo.Username, bootstrapKubeconfig.Name, errStatusWriteDenied)
	}

	if err := bootstrapKubeconfig.validateAPIServer(); err != nil {
		return nil, err
	}

	if err := bootstrapKubeconfig.validateCAData(); err != nil {
		return nil, err
	}

	return nil, nil
}

func (r *BootstrapKubeconfig) ValidateDelete(_ context.Context, obj runtime.Object) (admission.Warnings, error) {
	bootstrapKubeconfig, ok := obj.(*BootstrapKubeconfig)
	if !ok {
		return nil, fmt.Errorf("expected a BootstrapKubeconfig but got a %T", obj)
	}
	bootstrapkubeconfiglog.Info("validate delete", "name", bootstrapKubeconfig.Name)

	return nil, nil
}

// validateAPIServer checks the format of APIServer when it is set.
func (r *BootstrapKubeconfig) validateAPIServer() error {
	if r.Spec.APIServer == "" {
		return nil
	}

	apiserverField := field.NewPath("spec").Child("apiserver")

	parsedURL, err := url.Parse(r.Spec.APIServer)
	if err != nil {
		return field.Invalid(apiserverField, r.Spec.APIServer, "APIServer URL is not valid")
	}
	if parsedURL.Host == "" || parsedURL.Scheme != APIServerURLScheme || parsedURL.Port() == "" {
		return field.Invalid(apiserverField, r.Spec.APIServer, "APIServer is not of the format https://hostname:port")
	}
	return nil
}

// validateCAData checks the encoding of CertificateAuthorityData when it is set.
func (r *BootstrapKubeconfig) validateCAData() error {
	if r.Spec.CertificateAuthorityData == "" {
		return nil
	}

	caDataField := field.NewPath("spec").Child("caData")

	decodedCAData, err := b64.StdEncoding.DecodeString(r.Spec.CertificateAuthorityData)
	if err != nil {
		return field.Invalid(caDataField, r.Spec.CertificateAuthorityData, "cannot base64 decode CertificateAuthorityData")
	}

	block, _ := pem.Decode(decodedCAData)
	if block == nil {
		return field.Invalid(caDataField, r.Spec.CertificateAuthorityData, "CertificateAuthorityData is not PEM encoded")
	}

	return nil
}

// validateHostName requires the host name to already be normalized.
func (r *BootstrapKubeconfig) validateHostName() error {
	path := field.NewPath("spec").Child("hostName")

	if r.Spec.HostName == "" {
		return field.Invalid(path, r.Spec.HostName, "hostName field cannot be empty")
	}

	normalized, err := hostname.Normalize(r.Spec.HostName)
	if err != nil {
		return field.Invalid(path, r.Spec.HostName, err.Error())
	}

	if normalized != r.Spec.HostName {
		detail := fmt.Sprintf("host name is not normalized, use %q", normalized)
		return field.Invalid(path, r.Spec.HostName, detail)
	}

	return nil
}
