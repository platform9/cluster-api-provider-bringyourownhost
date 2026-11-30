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

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	authorizationclient "k8s.io/client-go/kubernetes/typed/authorization/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/platform9/cluster-api-provider-bringyourownhost/common/hostname"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
)

// log is for logging in this package.
var bootstrapkubeconfiglog = logf.Log.WithName("bootstrapkubeconfig-resource")

// APIServerURLScheme is the url scheme for the APIServer
const APIServerURLScheme = "https"

// DefaultTokenExpiry is how long a bootstrap token is valid after it is issued.
const DefaultTokenExpiry = 30 * time.Minute

// ReissueVerb is the verb a requester needs on bootstrapkubeconfigs to set
// spec.reissueIdentity.
const ReissueVerb = "reissue"

// ErrReissueDenied is the error for a requester that does not hold the reissue
// verb.
var ErrReissueDenied = errors.New("reissue denied")

// errStatusWriteDenied is the error for a requester that may not write the
// status of a BootstrapKubeconfig.
var errStatusWriteDenied = errors.New("status write denied")

// SetupWebhookWithManager registers the webhooks. The validator uses reviews to
// check whether a requester may reissue.
func (r *BootstrapKubeconfig) SetupWebhookWithManager(mgr ctrl.Manager, reviews authorizationclient.SubjectAccessReviewInterface) error {
	return ctrl.NewWebhookManagedBy(mgr).
		For(r).
		WithValidator(&BootstrapKubeconfigValidator{Reviews: reviews}).
		WithDefaulter(&BootstrapKubeconfigDefaulter{}).
		Complete()
}

//+kubebuilder:rbac:groups=authorization.k8s.io,resources=subjectaccessreviews,verbs=create

//+kubebuilder:webhook:path=/mutate-infrastructure-cluster-x-k8s-io-v1beta1-bootstrapkubeconfig,mutating=true,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=bootstrapkubeconfigs,verbs=create,versions=v1beta1,name=mbootstrapkubeconfig.kb.io,admissionReviewVersions=v1
//+kubebuilder:webhook:path=/validate-infrastructure-cluster-x-k8s-io-v1beta1-bootstrapkubeconfig,mutating=false,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=bootstrapkubeconfigs;bootstrapkubeconfigs/status,verbs=create;update,versions=v1beta1,name=vbootstrapkubeconfig.kb.io,admissionReviewVersions=v1

var _ admission.CustomValidator = &BootstrapKubeconfigValidator{}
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

// +k8s:deepcopy-gen=false
// BootstrapKubeconfigValidator runs the BootstrapKubeconfig checks, then denies
// a requester who sets ReissueIdentity without the reissue verb. It runs after
// every mutating webhook, so no later mutation can set the field unchecked.
type BootstrapKubeconfigValidator struct {
	// Reviews asks the API server whether the requester holds the reissue verb.
	Reviews authorizationclient.SubjectAccessReviewInterface
}

// ValidateCreate implements admission.CustomValidator.
func (v *BootstrapKubeconfigValidator) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	bootstrapKubeconfig, ok := obj.(*BootstrapKubeconfig)
	if !ok {
		return nil, fmt.Errorf("expected a BootstrapKubeconfig but got a %T", obj)
	}

	warnings, err := bootstrapKubeconfig.ValidateCreate(ctx, obj)
	if err != nil {
		return warnings, err
	}

	if bootstrapKubeconfig.Spec.ReissueIdentity == "" {
		return nil, nil
	}

	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the admission request for BootstrapKubeconfig %q: %w", bootstrapKubeconfig.Name, err)
	}

	extra := make(map[string]authv1.ExtraValue, len(req.UserInfo.Extra))
	for key, values := range req.UserInfo.Extra {
		extra[key] = authv1.ExtraValue(values)
	}

	review := &authv1.SubjectAccessReview{
		Spec: authv1.SubjectAccessReviewSpec{
			User:   req.UserInfo.Username,
			UID:    req.UserInfo.UID,
			Groups: req.UserInfo.Groups,
			Extra:  extra,
			ResourceAttributes: &authv1.ResourceAttributes{
				Verb:      ReissueVerb,
				Group:     GroupVersion.Group,
				Resource:  "bootstrapkubeconfigs",
				Namespace: bootstrapKubeconfig.Namespace,
			},
		},
	}
	result, err := v.Reviews.Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("review whether %q may reissue in namespace %q: %w", req.UserInfo.Username, bootstrapKubeconfig.Namespace, err)
	}
	if !result.Status.Allowed {
		return nil, fmt.Errorf("user %q is not allowed to %s bootstrapkubeconfigs in namespace %q: %w", req.UserInfo.Username, ReissueVerb, bootstrapKubeconfig.Namespace, ErrReissueDenied)
	}

	return nil, nil
}

// ValidateUpdate implements admission.CustomValidator.
func (v *BootstrapKubeconfigValidator) ValidateUpdate(ctx context.Context, oldObj, newObj runtime.Object) (admission.Warnings, error) {
	bootstrapKubeconfig, ok := newObj.(*BootstrapKubeconfig)
	if !ok {
		return nil, fmt.Errorf("expected a BootstrapKubeconfig but got a %T", newObj)
	}

	return bootstrapKubeconfig.ValidateUpdate(ctx, oldObj, newObj)
}

// ValidateDelete implements admission.CustomValidator.
func (v *BootstrapKubeconfigValidator) ValidateDelete(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	bootstrapKubeconfig, ok := obj.(*BootstrapKubeconfig)
	if !ok {
		return nil, fmt.Errorf("expected a BootstrapKubeconfig but got a %T", obj)
	}

	return bootstrapKubeconfig.ValidateDelete(ctx, obj)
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

	if err := bootstrapKubeconfig.validateReissueTenant(); err != nil {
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

// validateReissueTenant requires the tenant of ReissueIdentity to be the
// namespace of this object. The CRD cannot read the namespace.
func (r *BootstrapKubeconfig) validateReissueTenant() error {
	if r.Spec.ReissueIdentity == "" {
		return nil
	}

	path := field.NewPath("spec").Child("reissueIdentity")

	parsed, err := identity.Parse(r.Spec.ReissueIdentity)
	if err != nil {
		return field.Invalid(path, r.Spec.ReissueIdentity, err.Error())
	}

	if parsed.TenantNamespace != r.Namespace {
		detail := fmt.Sprintf("tenant %q is not the namespace %q of this object", parsed.TenantNamespace, r.Namespace)
		return field.Invalid(path, r.Spec.ReissueIdentity, detail)
	}

	return nil
}
