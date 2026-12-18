// Copyright 2022 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientset "k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
)

// ByoAdmissionReconciler reconciles a ByoAdmission object
type ByoAdmissionReconciler struct {
	ClientSet clientset.Interface

	// Client reads the BootstrapKubeconfig of the token a request
	// authenticated with. The approval is decided from that object.
	Client client.Client

	// APIReader reads the holders of a common name and the host Role and
	// RoleBinding without the cache, because the checks must see a write made a
	// moment ago.
	APIReader client.Reader

	// MaxCertificateLifetimeSeconds is the longest certificate lifetime a
	// request may ask for in spec.expirationSeconds. It must be positive: the
	// approver denies every request when it is not.
	MaxCertificateLifetimeSeconds int

	// TenantRevokedAnnotation is the key of the Namespace annotation that
	// marks a revoked tenant. Its value "false" grants, any other value
	// revokes. When empty, the approver does not check the Namespace.
	TenantRevokedAnnotation string
}

const (
	// BootstrapKubeconfigTokenIDIndex is the field index on a
	// BootstrapKubeconfig's status.tokenID. The approver finds the BootstrapKubeconfig
	// of a request through it.
	BootstrapKubeconfigTokenIDIndex = "status.tokenID"

	// bootstrapUserPrefix is what the API server puts in front of a token id
	// in the username of a request that authenticated with a bootstrap token.
	bootstrapUserPrefix = "system:bootstrap:"

	// approvedReason is the reason of the Approved condition this controller sets.
	approvedReason = "ApprovedByByoAdmissionController"

	// deniedReason is the reason of the Denied condition this controller sets.
	deniedReason = "DeniedByByoAdmissionController"

	// bootstrapKubeconfigLookupWindow is how long after its creation a request
	// may wait for the BootstrapKubeconfig of its token to appear in the cache.
	// The informer may not have seen status.tokenID when the agent's request
	// arrives.
	bootstrapKubeconfigLookupWindow = 2 * time.Minute

	// bootstrapKubeconfigLookupRetryDelay is the wait before looking for the BootstrapKubeconfig again.
	bootstrapKubeconfigLookupRetryDelay = 5 * time.Second
)

var (
	// ErrTenantRevoked is the denial for a request of a tenant whose Namespace
	// has the revoke annotation.
	ErrTenantRevoked = errors.New("tenant is revoked")
)

// bootstrapKubeconfigCountError reports that the number of
// BootstrapKubeconfigs holding a token id is not one.
type bootstrapKubeconfigCountError struct {
	tokenID string
	found   int
}

// Error implements the error interface.
func (e *bootstrapKubeconfigCountError) Error() string {
	return fmt.Sprintf("exactly one BootstrapKubeconfig must have token id %q, found %d", e.tokenID, e.found)
}

// lookupError reports that an object the approval depends on could not be read
// or listed. The failure says nothing about the request, so it is retried and
// not denied.
type lookupError struct {
	what string
	err  error
}

// Error implements the error interface.
func (e *lookupError) Error() string {
	return fmt.Sprintf("%s: %v", e.what, e.err)
}

// Unwrap returns the read error.
func (e *lookupError) Unwrap() error {
	return e.err
}

// IndexBootstrapKubeconfigByTokenID returns the token ID of a
// BootstrapKubeconfig for BootstrapKubeconfigTokenIDIndex. An object that has
// no token yet is not indexed.
func IndexBootstrapKubeconfigByTokenID(obj client.Object) []string {
	bootstrapKubeconfig, ok := obj.(*infrastructurev1beta1.BootstrapKubeconfig)
	if !ok || bootstrapKubeconfig.Status.TokenID == "" {
		return nil
	}

	return []string{bootstrapKubeconfig.Status.TokenID}
}

//+kubebuilder:rbac:groups=certificates.k8s.io,resources=certificatesigningrequests,verbs=create;get;list;watch
//+kubebuilder:rbac:groups=certificates.k8s.io,resources=certificatesigningrequests/approval,verbs=update
//+kubebuilder:rbac:groups=certificates.k8s.io,resources=signers,resourceNames=kubernetes.io/kube-apiserver-client,verbs=approve
//+kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=create;delete;get;update

// Reconcile continuosuly checks for CSRs and approves them
func (r *ByoAdmissionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconcile request received", "object", req.NamespacedName)

	// Fetch the CSR from the api-server
	csr, err := r.ClientSet.CertificatesV1().CertificateSigningRequests().Get(ctx, req.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			logger.Error(err, "CertificateSigningRequest not found, won't reconcile")
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, err
	}

	// Check if the CSR is already approved or denied
	if checkCSRCondition(csr.Status.Conditions, certv1.CertificateDenied) {
		logger.Info("CertificateSigningRequest is already denied", "CSR", csr.Name)
		return ctrl.Result{}, nil
	}

	// Read the BootstrapKubeconfigs of the requester's token once. The checks,
	// the claim and the cleanup after the approval all work on this result.
	var bootstrapKubeconfigs []infrastructurev1beta1.BootstrapKubeconfig
	// A prefix without a token id is not a bootstrap user either.
	tokenID, fromBootstrapToken := strings.CutPrefix(csr.Spec.Username, bootstrapUserPrefix)
	fromBootstrapToken = fromBootstrapToken && tokenID != ""
	if fromBootstrapToken {
		list := &infrastructurev1beta1.BootstrapKubeconfigList{}
		err = r.Client.List(ctx, list, client.MatchingFields{BootstrapKubeconfigTokenIDIndex: tokenID})
		if err != nil {
			return reconcile.Result{}, &lookupError{what: fmt.Sprintf("list BootstrapKubeconfigs by token id %q", tokenID), err: err}
		}
		bootstrapKubeconfigs = list.Items
	}

	var bkc *infrastructurev1beta1.BootstrapKubeconfig
	if len(bootstrapKubeconfigs) == 1 {
		bkc = &bootstrapKubeconfigs[0]
	}

	if checkCSRCondition(csr.Status.Conditions, certv1.CertificateApproved) {
		logger.Info("CertificateSigningRequest is already approved", "CSR", csr.Name)
	} else {
		approve, result, reviewErr := r.reviewCSR(ctx, csr, tokenID, fromBootstrapToken, bkc, bootstrapKubeconfigs)
		if !approve {
			return result, reviewErr
		}

		// Update the CSR to the "Approved" condition
		csr.Status.Conditions = append(csr.Status.Conditions, certv1.CertificateSigningRequestCondition{
			Type:   certv1.CertificateApproved,
			Status: corev1.ConditionTrue,
			Reason: approvedReason,
		})

		// Approve the CSR
		logger.Info("Approving CSR", "object", req.NamespacedName)
		_, err = r.ClientSet.CertificatesV1().CertificateSigningRequests().UpdateApproval(ctx, csr.Name, csr, metav1.UpdateOptions{})
		if err != nil {
			return reconcile.Result{}, err
		}
	}

	if bkc == nil || bkc.Status.CSR.Name != csr.Name {
		return ctrl.Result{}, nil
	}

	// The CSR is approved, so the claim of csr becomes an approval. A retry
	// that finds an approved CSR with the claim still in place does the same.
	if bkc.Status.CSR.Approval == infrastructurev1beta1.CSRClaimed {
		err = r.setApprovalState(ctx, bkc, infrastructurev1beta1.CSRApproved)
		if err != nil {
			return reconcile.Result{}, err
		}
	}

	if bkc.Status.CSR.Approval != infrastructurev1beta1.CSRApproved {
		return ctrl.Result{}, nil
	}

	logger.Info("CSR Approved", "object", req.NamespacedName)

	// The credential Secret has no use once the request of its token is
	// approved, so it is deleted. A Secret that is already gone is not an
	// error. The approval stays when the delete fails, and the retry
	// reconciles the approved CSR and deletes the Secret then.
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      bkc.Name + credentialSecretSuffix,
			Namespace: bkc.Namespace,
		},
	}
	err = r.Client.Delete(ctx, secret)
	if err != nil && !apierrors.IsNotFound(err) {
		return reconcile.Result{}, fmt.Errorf("delete credential Secret %q: %w", client.ObjectKeyFromObject(secret), err)
	}

	return ctrl.Result{}, nil
}

// reviewCSR decides whether csr may be approved and claims the token for it.
// It returns approve true when the caller goes on to approve csr. Otherwise
// result and err are the outcome of the reconcile: a retry, or the denial
// written for csr. bkc is the only BootstrapKubeconfig of the token of csr, and
// nil when bkcs does not hold exactly one.
func (r *ByoAdmissionReconciler) reviewCSR(ctx context.Context, csr *certv1.CertificateSigningRequest, tokenID string, fromBootstrapToken bool, bkc *infrastructurev1beta1.BootstrapKubeconfig, bkcs []infrastructurev1beta1.BootstrapKubeconfig) (approve bool, result ctrl.Result, err error) {
	logger := log.FromContext(ctx)

	commonName, denial := r.validateCSR(ctx, csr, tokenID, fromBootstrapToken, bkcs)

	var lookupErr *lookupError
	if errors.As(denial, &lookupErr) {
		return false, reconcile.Result{}, lookupErr
	}

	var countErr *bootstrapKubeconfigCountError
	if errors.As(denial, &countErr) && countErr.found == 0 && time.Since(csr.CreationTimestamp.Time) < bootstrapKubeconfigLookupWindow {
		logger.Info("No BootstrapKubeconfig has the token id yet, retrying", "CSR", csr.Name)
		return false, ctrl.Result{RequeueAfter: bootstrapKubeconfigLookupRetryDelay}, nil
	}

	if denial != nil {
		logger.Info("Denying CSR", "CSR", csr.Name, "reason", denial.Error())

		return false, ctrl.Result{}, r.denyCSR(ctx, csr, bkc, denial)
	}

	// Claim the token for this CSR before approving it. The write fails on a
	// stale resource version, so two CSRs of one token cannot both pass. When
	// the status already names this CSR, an earlier reconcile wrote it and
	// stopped before the approval.
	state := bkc.Status.CSR.Approval
	holdsCSR := (state == infrastructurev1beta1.CSRClaimed || state == infrastructurev1beta1.CSRApproved) && bkc.Status.CSR.Name == csr.Name
	if !holdsCSR {
		bkc.Status.CSR.Name = csr.Name
		bkc.Status.CSR.CommonName = commonName
		err = r.setApprovalState(ctx, bkc, infrastructurev1beta1.CSRClaimed)
		if err != nil {
			return false, reconcile.Result{}, err
		}
	}

	// No approval means no certificate, so a host never holds a certificate
	// without its Role. A failure here leaves the CSR pending for the retry.
	err = r.ensureHostRBAC(ctx, bkc, commonName)
	if err != nil {
		return false, reconcile.Result{}, err
	}

	return true, ctrl.Result{}, nil
}

// denyCSR writes the denial for csr. When bkc holds a claim of csr itself, the
// claim would block the token and the common name for good, so it is released
// first. A failed denial is retried and denies again.
func (r *ByoAdmissionReconciler) denyCSR(ctx context.Context, csr *certv1.CertificateSigningRequest, bkc *infrastructurev1beta1.BootstrapKubeconfig, denial error) error {
	if bkc != nil && bkc.Status.CSR.Approval == infrastructurev1beta1.CSRClaimed && bkc.Status.CSR.Name == csr.Name {
		err := r.setApprovalState(ctx, bkc, infrastructurev1beta1.CSRNotApproved)
		if err != nil {
			return err
		}
	}

	csr.Status.Conditions = append(csr.Status.Conditions, certv1.CertificateSigningRequestCondition{
		Type:    certv1.CertificateDenied,
		Status:  corev1.ConditionTrue,
		Reason:  deniedReason,
		Message: denial.Error(),
	})
	_, err := r.ClientSet.CertificatesV1().CertificateSigningRequests().UpdateApproval(ctx, csr.Name, csr, metav1.UpdateOptions{})

	return err
}

// hostRBACName returns the name of the Role and RoleBinding of the ByoHost.
func hostRBACName(byoHostName string) string {
	return "byoh-host-" + byoHostName
}

// HostScopedRBAC returns the Role and RoleBinding that let the certificate
// user of host act on its own ByoHost and no other. The Role also lets the host
// create its ByoHost and record events. A create request has no object name when
// it is authorized, so those two rules cannot be scoped by name and the ByoHost
// webhook holds the own-name check. The RoleBinding names the user, not the
// tenant group, because every host of the tenant is in that group.
func HostScopedRBAC(host identity.HostIdentity) (*rbacv1.Role, *rbacv1.RoleBinding) {
	name := hostRBACName(host.ByoHostName())
	byoHostName := host.ByoHostName()
	group := infrastructurev1beta1.GroupVersion.Group

	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: host.TenantNamespace,
			Labels:    map[string]string{identity.TenantLabel: host.TenantNamespace},
		},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups:     []string{group},
				Resources:     []string{byoHostsResource},
				ResourceNames: []string{byoHostName},
				Verbs:         []string{verbGet, "list", "watch", "update", verbPatch, "delete"},
			},
			{
				APIGroups:     []string{group},
				Resources:     []string{"byohosts/status"},
				ResourceNames: []string{byoHostName},
				Verbs:         []string{verbGet, verbPatch, "update"},
			},
			{
				APIGroups: []string{group},
				Resources: []string{byoHostsResource},
				Verbs:     []string{"create"},
			},
			{
				APIGroups: []string{""},
				Resources: []string{"events"},
				Verbs:     []string{"create", verbPatch},
			},
		},
	}

	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: host.TenantNamespace,
			Labels:    map[string]string{identity.TenantLabel: host.TenantNamespace},
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:     rbacv1.UserKind,
				APIGroup: rbacv1.GroupName,
				Name:     host.String(),
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     name,
		},
	}

	return role, binding
}

// ensureHostRBAC creates the Role and RoleBinding of the host named by
// commonName in the tenant of bkc. The ByoHost owns them when it exists, so
// deleting bkc cannot delete them. Otherwise bkc owns them. Existing objects
// are left as they are, so rules added by others are kept.
func (r *ByoAdmissionReconciler) ensureHostRBAC(ctx context.Context, bkc *infrastructurev1beta1.BootstrapKubeconfig, commonName string) error {
	host, err := identity.Parse(commonName)
	if err != nil {
		return fmt.Errorf("parse approved common name: %w", err)
	}

	role, binding := HostScopedRBAC(host)

	var owner client.Object = bkc
	byoHost := &infrastructurev1beta1.ByoHost{}
	err = r.APIReader.Get(ctx, client.ObjectKey{Namespace: host.TenantNamespace, Name: host.ByoHostName()}, byoHost)
	if err == nil {
		owner = byoHost
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("get ByoHost %q: %w", host.ByoHostName(), err)
	}

	for _, obj := range []client.Object{role, binding} {
		err = controllerutil.SetOwnerReference(owner, obj, r.Client.Scheme())
		if err != nil {
			return fmt.Errorf("set %T %q as owner of %T %q: %w", owner, owner.GetName(), obj, obj.GetName(), err)
		}

		existing := obj.DeepCopyObject().(client.Object)
		err = r.APIReader.Get(ctx, client.ObjectKeyFromObject(obj), existing)
		if err == nil {
			continue
		}
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("get %T %q: %w", obj, obj.GetName(), err)
		}

		err = r.Client.Create(ctx, obj)
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create %T %q: %w", obj, obj.GetName(), err)
		}
	}

	return nil
}

// validateCSR returns an error when csr must not be approved, and the requested
// common name when it may be approved. The host the request may act as comes
// from the BootstrapKubeconfig of the requester's token, never from what the
// request asks for. bkcs are the BootstrapKubeconfigs that hold that token.
func (r *ByoAdmissionReconciler) validateCSR(ctx context.Context, csr *certv1.CertificateSigningRequest, tokenID string, fromBootstrapToken bool, bkcs []infrastructurev1beta1.BootstrapKubeconfig) (string, error) {
	block, _ := pem.Decode(csr.Spec.Request)
	if block == nil {
		return "", errors.New("certificate request is not PEM encoded")
	}

	certificateRequest, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("parse the certificate request: %w", err)
	}

	if csr.Spec.SignerName != certv1.KubeAPIServerClientSignerName {
		return "", fmt.Errorf("signer must be %s, got %q", certv1.KubeAPIServerClientSignerName, csr.Spec.SignerName)
	}

	if !slices.Equal(csr.Spec.Usages, []certv1.KeyUsage{certv1.UsageClientAuth}) {
		return "", fmt.Errorf("usages must be exactly [%s], got %v", certv1.UsageClientAuth, csr.Spec.Usages)
	}

	// Deny a request without spec.expirationSeconds. The signer would apply its
	// own default lifetime, which MaxCertificateLifetimeSeconds does not limit.
	if csr.Spec.ExpirationSeconds == nil {
		return "", fmt.Errorf("spec.expirationSeconds must be set to at most %d seconds", r.MaxCertificateLifetimeSeconds)
	}

	if int(*csr.Spec.ExpirationSeconds) > r.MaxCertificateLifetimeSeconds {
		return "", fmt.Errorf("requested certificate lifetime %d seconds is above the maximum of %d seconds",
			*csr.Spec.ExpirationSeconds, r.MaxCertificateLifetimeSeconds)
	}

	requested, err := identity.Parse(certificateRequest.Subject.CommonName)
	if err != nil {
		return "", fmt.Errorf("common name is not a host identity: %w", err)
	}

	if !fromBootstrapToken {
		return "", fmt.Errorf("requester %q did not authenticate with a bootstrap token", csr.Spec.Username)
	}

	if !slices.Contains(csr.Spec.Groups, infrastructurev1beta1.BootstrapTokenExtraGroups) {
		return "", fmt.Errorf("requester groups must include %s, got %v", infrastructurev1beta1.BootstrapTokenExtraGroups, csr.Spec.Groups)
	}

	if len(bkcs) != 1 {
		return "", &bootstrapKubeconfigCountError{tokenID: tokenID, found: len(bkcs)}
	}
	bkc := &bkcs[0]

	err = r.checkTenant(ctx, tokenID, bkc.Namespace, requested.TenantNamespace)
	if err != nil {
		return "", err
	}

	// Organizations become groups of the certificate, so the tenant comes from
	// the BootstrapKubeconfig, not from the request.
	if !identity.HasOrganization(certificateRequest.Subject.Organization, bkc.Namespace) {
		return "", fmt.Errorf("organization must be exactly %v in any order, got %v",
			identity.Organization(bkc.Namespace), certificateRequest.Subject.Organization)
	}

	if requested.NormalizedHostName != bkc.Spec.HostName {
		return "", fmt.Errorf("token %q was issued for host %q, but the request asks for host %q",
			tokenID, bkc.Spec.HostName, requested.NormalizedHostName)
	}

	// The token is reserved for another request when its status names one that
	// still holds.
	if bkc.Status.CSR.Name != csr.Name {
		held, holdsErr := r.holdsReservation(ctx, bkc)
		if holdsErr != nil {
			return "", holdsErr
		}
		if held {
			return "", fmt.Errorf("token %q already has CSR %q claimed or approved, so CSR %q is denied",
				bkc.Status.TokenID, bkc.Status.CSR.Name, csr.Name)
		}
	}

	commonName := certificateRequest.Subject.CommonName
	err = r.checkCommonNameFree(ctx, bkc, commonName)
	if err != nil {
		return "", err
	}

	return commonName, nil
}

// holdsReservation reports whether bkc reserves its token and common name. An
// approved state always does. A claim holds only while the CSR it names exists:
// a CSR deleted before its approval would otherwise block the token and the
// common name for good. The CSR is read from the API server, not the cache.
func (r *ByoAdmissionReconciler) holdsReservation(ctx context.Context, bkc *infrastructurev1beta1.BootstrapKubeconfig) (bool, error) {
	switch bkc.Status.CSR.Approval {
	case infrastructurev1beta1.CSRApproved:
		return true, nil
	case infrastructurev1beta1.CSRClaimed:
		_, err := r.ClientSet.CertificatesV1().CertificateSigningRequests().Get(ctx, bkc.Status.CSR.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, &lookupError{what: "get the CertificateSigningRequest that holds the common name", err: err}
		}

		return true, nil
	default:
		return false, nil
	}
}

// setApprovalState writes state to the status of bkc. The write fails on a
// stale resource version.
func (r *ByoAdmissionReconciler) setApprovalState(ctx context.Context, bkc *infrastructurev1beta1.BootstrapKubeconfig, state infrastructurev1beta1.CSRApprovalState) error {
	bkc.Status.CSR.Approval = state
	err := r.Client.Status().Update(ctx, bkc)
	if err != nil {
		return fmt.Errorf("record state %s for CSR %q on BootstrapKubeconfig %q: %w", state, bkc.Status.CSR.Name, bkc.Name, err)
	}

	return nil
}

// checkTenant returns an error when the tenant the request asks for is not the
// namespace of the token's BootstrapKubeconfig, or when that namespace is marked as revoked.
// A failed read of the Namespace returns a lookupError, which the
// reconcile retries and does not deny, so a request for a revoked tenant is
// never approved.
func (r *ByoAdmissionReconciler) checkTenant(ctx context.Context, tokenID, bkcNamespace, requestedTenant string) error {
	if requestedTenant != bkcNamespace {
		return fmt.Errorf("token %q was issued in namespace %q, but the request asks for tenant %q",
			tokenID, bkcNamespace, requestedTenant)
	}

	if r.TenantRevokedAnnotation == "" {
		return nil
	}

	namespace := &corev1.Namespace{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: bkcNamespace}, namespace)
	if err != nil {
		return &lookupError{what: fmt.Sprintf("read namespace %q to check whether the tenant is revoked", bkcNamespace), err: err}
	}

	value, revoked := namespace.Annotations[r.TenantRevokedAnnotation]
	if revoked && value != "false" {
		return fmt.Errorf("%w: namespace %q has annotation %s set to %q", ErrTenantRevoked, bkcNamespace, r.TenantRevokedAnnotation, value)
	}

	return nil
}

// checkCommonNameFree returns an error when another object in the tenant of
// bkc already holds commonName: a BootstrapKubeconfig that claimed or approved
// it, or a ByoHost with that identity. A ByoHost holder is allowed only for a
// reissue: commonName is the reissue identity of bkc and exactly one ByoHost
// holds it.
func (r *ByoAdmissionReconciler) checkCommonNameFree(ctx context.Context, bkc *infrastructurev1beta1.BootstrapKubeconfig, commonName string) error {
	bkcs := &infrastructurev1beta1.BootstrapKubeconfigList{}
	err := r.APIReader.List(ctx, bkcs, client.InNamespace(bkc.Namespace))
	if err != nil {
		return &lookupError{what: "list the BootstrapKubeconfigs that may hold the common name", err: err}
	}

	for i := range bkcs.Items {
		other := &bkcs.Items[i]
		if other.Name == bkc.Name || other.Status.CSR.CommonName != commonName {
			continue
		}

		held, holdErr := r.holdsReservation(ctx, other)
		if holdErr != nil {
			return holdErr
		}
		if held {
			return fmt.Errorf("common name %q is already held by BootstrapKubeconfig %q", commonName, other.Name)
		}
	}

	hosts := &infrastructurev1beta1.ByoHostList{}
	err = r.APIReader.List(ctx, hosts, client.InNamespace(bkc.Namespace))
	if err != nil {
		return &lookupError{what: "list the ByoHosts that may hold the common name", err: err}
	}

	var holders []string
	for i := range hosts.Items {
		if hosts.Items[i].Spec.Identity == commonName {
			holders = append(holders, hosts.Items[i].Name)
		}
	}

	reissue := bkc.Spec.ReissueIdentity == commonName
	if len(holders) == 0 && !reissue {
		return nil
	}

	if reissue && len(holders) == 1 {
		return nil
	}
	if reissue {
		return fmt.Errorf("reissue of common name %q needs exactly one ByoHost that holds it, found %d: %v", commonName, len(holders), holders)
	}

	return fmt.Errorf("common name %q is already held by ByoHost %q", commonName, holders[0])
}

// Check if the CSR has the given condition.
func checkCSRCondition(conditions []certv1.CertificateSigningRequestCondition, conditionType certv1.RequestConditionType) bool {
	for _, condition := range conditions {
		if condition.Type == conditionType {
			return true
		}
	}
	return false
}

// ByoCSRPredicate selects CSRs named byoh-csr-* that use the
// kubernetes.io/kube-apiserver-client signer. The manager may approve or deny
// only that signer.
func ByoCSRPredicate() predicate.Predicate {
	isByoCSR := func(obj client.Object) bool {
		csr, ok := obj.(*certv1.CertificateSigningRequest)
		if !ok {
			return false
		}

		return strings.HasPrefix(csr.Name, "byoh-csr-") && csr.Spec.SignerName == certv1.KubeAPIServerClientSignerName
	}

	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			return isByoCSR(e.Object)
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			return isByoCSR(e.ObjectOld)
		},
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *ByoAdmissionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	err := mgr.GetFieldIndexer().IndexField(context.Background(), &infrastructurev1beta1.BootstrapKubeconfig{},
		BootstrapKubeconfigTokenIDIndex, IndexBootstrapKubeconfigByTokenID)
	if err != nil {
		return fmt.Errorf("index BootstrapKubeconfig by %s: %w", BootstrapKubeconfigTokenIDIndex, err)
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&certv1.CertificateSigningRequest{}).
		WithEventFilter(ByoCSRPredicate()).
		Complete(r)
}
