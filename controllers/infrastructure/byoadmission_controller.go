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

	// Client reads the BootstrapKubeconfig that issued the token a request
	// authenticated with. The approval is decided from that object.
	Client client.Client

	// APIReader reads the holders of a common name and the host Role and
	// RoleBinding without the cache, because the checks must see a write made a
	// moment ago.
	APIReader client.Reader

	// MaxCertificateLifetimeSeconds is the longest certificate lifetime a
	// request may ask for in spec.expirationSeconds. It must be positive: the
	// approver denies every request when it is not.
	MaxCertificateLifetimeSeconds int32

	// TenantRevokedAnnotation is the key of the Namespace annotation that
	// marks a revoked tenant. Its value "false" grants, any other value
	// revokes. When empty, the approver does not check the Namespace.
	TenantRevokedAnnotation string
}

const (
	// BootstrapKubeconfigTokenIDIndex is the field index on a
	// BootstrapKubeconfig's status.tokenID. The approver finds the issuing
	// object of a request through it.
	BootstrapKubeconfigTokenIDIndex = "status.tokenID"

	// bootstrapUserPrefix is what the API server puts in front of a token id
	// in the username of a request that authenticated with a bootstrap token.
	bootstrapUserPrefix = "system:bootstrap:"

	// deniedReason is the reason of the Denied condition this controller sets.
	deniedReason = "DeniedByByoAdmissionController"

	// issuerLookupWindow is how long after its creation a request may wait for
	// the BootstrapKubeconfig that issued its token to appear in the cache. The
	// informer may not have seen status.tokenID when the agent's request
	// arrives.
	issuerLookupWindow = 2 * time.Minute

	// issuerLookupRetryDelay is the wait before looking for the issuer again.
	issuerLookupRetryDelay = 5 * time.Second
)

// ErrTenantRevoked is the denial for a request of a tenant whose Namespace
// has the revoke annotation.
var ErrTenantRevoked = errors.New("tenant is revoked")

// issuerCountError reports that the number of BootstrapKubeconfigs holding a
// token id is not one.
type issuerCountError struct {
	tokenID string
	found   int
}

// Error implements the error interface.
func (e *issuerCountError) Error() string {
	return fmt.Sprintf("exactly one BootstrapKubeconfig must have token id %q, found %d", e.tokenID, e.found)
}

// heldByIssuerError reports that another BootstrapKubeconfig claimed or
// approved the common name.
type heldByIssuerError struct {
	commonName string
	holder     string
}

// Error implements the error interface.
func (e *heldByIssuerError) Error() string {
	return fmt.Sprintf("common name %q is already held by BootstrapKubeconfig %q", e.commonName, e.holder)
}

// heldByHostError reports that a ByoHost already holds the common name.
type heldByHostError struct {
	commonName string
	holder     string
}

// Error implements the error interface.
func (e *heldByHostError) Error() string {
	return fmt.Sprintf("common name %q is already held by ByoHost %q", e.commonName, e.holder)
}

// issuerLookupError reports that the BootstrapKubeconfigs could not be listed.
// The failure says nothing about the request, so it is retried and not denied.
type issuerLookupError struct {
	tokenID string
	err     error
}

// Error implements the error interface.
func (e *issuerLookupError) Error() string {
	return fmt.Sprintf("list BootstrapKubeconfigs by token id %q: %v", e.tokenID, e.err)
}

// Unwrap returns the list error.
func (e *issuerLookupError) Unwrap() error {
	return e.err
}

// tenantLookupError reports that the Namespace of the tenant could not be read.
// Like issuerLookupError it says nothing about the request, so it is retried
// and not denied.
type tenantLookupError struct {
	namespace string
	err       error
}

// Error implements the error interface.
func (e *tenantLookupError) Error() string {
	return fmt.Sprintf("read namespace %q to check whether the tenant is revoked: %v", e.namespace, e.err)
}

// Unwrap returns the read error.
func (e *tenantLookupError) Unwrap() error {
	return e.err
}

// holderLookupError reports that the objects that may hold a common name could
// not be listed. Like issuerLookupError it says nothing about the request, so
// it is retried and not denied.
type holderLookupError struct {
	kind string
	err  error
}

// Error implements the error interface.
func (e *holderLookupError) Error() string {
	return fmt.Sprintf("list %ss that may hold the common name: %v", e.kind, e.err)
}

// Unwrap returns the list error.
func (e *holderLookupError) Unwrap() error {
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
	if checkCSRCondition(csr.Status.Conditions, certv1.CertificateApproved) {
		logger.Info("CertificateSigningRequest is already approved", "CSR", csr.Name)
		return ctrl.Result{}, r.settleApproved(ctx, csr)
	}

	issuer, commonName, denial := r.validateCSR(ctx, csr)

	var lookupErr *issuerLookupError
	if errors.As(denial, &lookupErr) {
		return reconcile.Result{}, lookupErr
	}

	var holderErr *holderLookupError
	if errors.As(denial, &holderErr) {
		return reconcile.Result{}, holderErr
	}

	var tenantErr *tenantLookupError
	if errors.As(denial, &tenantErr) {
		return reconcile.Result{}, tenantErr
	}

	var countErr *issuerCountError
	if errors.As(denial, &countErr) && countErr.found == 0 && time.Since(csr.CreationTimestamp.Time) < issuerLookupWindow {
		logger.Info("No BootstrapKubeconfig has the token id yet, retrying", "object", req.NamespacedName)
		return ctrl.Result{RequeueAfter: issuerLookupRetryDelay}, nil
	}

	if denial != nil {
		logger.Info("Denying CSR", "object", req.NamespacedName, "reason", denial.Error())

		return ctrl.Result{}, r.denyCSR(ctx, csr, issuer, denial)
	}

	err = r.claimToken(ctx, issuer, csr.Name, commonName)
	if err != nil {
		return reconcile.Result{}, err
	}

	// No approval means no certificate, so a host never holds a certificate
	// without its Role. A failure here leaves the CSR pending for the retry.
	err = r.ensureHostRBAC(ctx, issuer, commonName)
	if err != nil {
		return reconcile.Result{}, err
	}

	// Update the CSR to the "Approved" condition
	csr.Status.Conditions = append(csr.Status.Conditions, certv1.CertificateSigningRequestCondition{
		Type:   certv1.CertificateApproved,
		Status: corev1.ConditionTrue,
		Reason: "Approved by ByoAdmission Controller",
	})

	// Approve the CSR
	logger.Info("Approving CSR", "object", req.NamespacedName)
	_, err = r.ClientSet.CertificatesV1().CertificateSigningRequests().UpdateApproval(ctx, csr.Name, csr, metav1.UpdateOptions{})
	if err != nil {
		return reconcile.Result{}, err
	}

	// The CSR is approved, so the claim becomes an approval.
	err = r.setApprovalState(ctx, issuer, infrastructurev1beta1.CSRApproved)
	if err != nil {
		return reconcile.Result{}, err
	}

	logger.Info("CSR Approved", "object", req.NamespacedName)

	// The approval stays when the delete fails. The retry reconciles the
	// approved CSR and deletes the Secret then.
	return ctrl.Result{}, r.deleteCredentialSecret(ctx, issuer)
}

// denyCSR writes the denial for csr. When issuer holds a claim of csr itself,
// the claim would block the token and the common name for good, so it is
// released first. A failed denial is retried and denies again.
func (r *ByoAdmissionReconciler) denyCSR(ctx context.Context, csr *certv1.CertificateSigningRequest, issuer *infrastructurev1beta1.BootstrapKubeconfig, denial error) error {
	if issuer != nil && issuer.Status.CSRApproval == infrastructurev1beta1.CSRClaimed && issuer.Status.ApprovedCSRName == csr.Name {
		err := r.setApprovalState(ctx, issuer, infrastructurev1beta1.CSRNotApproved)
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

// settleApproved completes the approved csr that an earlier reconcile left half
// done: it promotes the claim to an approval, then deletes the credential Secret
// of the issuer.
func (r *ByoAdmissionReconciler) settleApproved(ctx context.Context, csr *certv1.CertificateSigningRequest) error {
	err := r.promoteClaim(ctx, csr)
	if err != nil {
		return err
	}

	return r.deleteApprovedCredential(ctx, csr)
}

// deleteApprovedCredential deletes the credential Secret of the issuer whose
// token claimed the approved request csr. Requests that did not authenticate
// with a bootstrap token, or that the issuer did not claim, are left alone.
func (r *ByoAdmissionReconciler) deleteApprovedCredential(ctx context.Context, csr *certv1.CertificateSigningRequest) error {
	tokenID, isBootstrapUser := strings.CutPrefix(csr.Spec.Username, bootstrapUserPrefix)
	if !isBootstrapUser || tokenID == "" {
		return nil
	}

	list := &infrastructurev1beta1.BootstrapKubeconfigList{}
	err := r.Client.List(ctx, list, client.MatchingFields{BootstrapKubeconfigTokenIDIndex: tokenID})
	if err != nil {
		return &issuerLookupError{tokenID: tokenID, err: err}
	}

	if len(list.Items) != 1 || !holdsCSR(&list.Items[0], csr.Name) {
		return nil
	}

	return r.deleteCredentialSecret(ctx, &list.Items[0])
}

// deleteCredentialSecret deletes the credential Secret of issuer, which has
// no use once the request of its token is approved. A Secret that is already
// gone is not an error, so the delete can run again on every reconcile.
func (r *ByoAdmissionReconciler) deleteCredentialSecret(ctx context.Context, issuer *infrastructurev1beta1.BootstrapKubeconfig) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      issuer.Name + credentialSecretSuffix,
			Namespace: issuer.Namespace,
		},
	}

	err := r.Client.Delete(ctx, secret)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete credential Secret %q: %w", client.ObjectKeyFromObject(secret), err)
	}

	return nil
}

// claimToken writes csrName and commonName to the status of issuer before the
// approval. The write fails on a stale resource version, so two CSRs of one
// token cannot both pass. A status that already names csrName needs no write.
func (r *ByoAdmissionReconciler) claimToken(ctx context.Context, issuer *infrastructurev1beta1.BootstrapKubeconfig, csrName, commonName string) error {
	if holdsCSR(issuer, csrName) {
		return nil
	}

	issuer.Status.ApprovedCSRName = csrName
	issuer.Status.ApprovedCommonName = commonName

	return r.setApprovalState(ctx, issuer, infrastructurev1beta1.CSRClaimed)
}

// hostRBACName returns the name of the Role and RoleBinding of the ByoHost.
func hostRBACName(byoHostName string) string {
	return "byoh-host-" + byoHostName
}

// HostScopedRBAC returns the Role and RoleBinding that let the certificate
// user of host act on its own ByoHost and no other. The RoleBinding names the
// user, not the tenant group, because every host of the tenant is in that
// group.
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
				Resources:     []string{"byohosts"},
				ResourceNames: []string{byoHostName},
				Verbs:         []string{verbGet, "list", "watch", "update", "patch", "delete"},
			},
			{
				APIGroups:     []string{group},
				Resources:     []string{"byohosts/status"},
				ResourceNames: []string{byoHostName},
				Verbs:         []string{verbGet, "patch", "update"},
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
// commonName in the tenant of issuer. The ByoHost owns them when it exists, so
// deleting issuer cannot delete them. Otherwise issuer owns them. Existing
// objects are left as they are, so rules added by others are kept.
func (r *ByoAdmissionReconciler) ensureHostRBAC(ctx context.Context, issuer *infrastructurev1beta1.BootstrapKubeconfig, commonName string) error {
	host, err := identity.Parse(commonName)
	if err != nil {
		return fmt.Errorf("parse approved common name: %w", err)
	}

	role, binding := HostScopedRBAC(host)

	var owner client.Object = issuer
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

// validateCSR returns an error when csr must not be approved. The host the
// request may act as comes from the BootstrapKubeconfig that issued the
// requester's token, never from what the request asks for. It returns that
// issuer once it has found it, also with a denial, and the requested common
// name when the request may be approved.
func (r *ByoAdmissionReconciler) validateCSR(ctx context.Context, csr *certv1.CertificateSigningRequest) (*infrastructurev1beta1.BootstrapKubeconfig, string, error) {
	block, _ := pem.Decode(csr.Spec.Request)
	if block == nil {
		return nil, "", errors.New("certificate request is not PEM encoded")
	}

	certificateRequest, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, "", fmt.Errorf("parse the certificate request: %w", err)
	}

	if csr.Spec.SignerName != certv1.KubeAPIServerClientSignerName {
		return nil, "", fmt.Errorf("signer must be %s, got %q", certv1.KubeAPIServerClientSignerName, csr.Spec.SignerName)
	}

	if !slices.Equal(csr.Spec.Usages, []certv1.KeyUsage{certv1.UsageClientAuth}) {
		return nil, "", fmt.Errorf("usages must be exactly [%s], got %v", certv1.UsageClientAuth, csr.Spec.Usages)
	}

	// A request without a lifetime gets the signer's default, which the maximum
	// does not bound, so it is denied.
	if csr.Spec.ExpirationSeconds == nil {
		return nil, "", fmt.Errorf("spec.expirationSeconds must be set to at most %d seconds", r.MaxCertificateLifetimeSeconds)
	}

	if *csr.Spec.ExpirationSeconds > r.MaxCertificateLifetimeSeconds {
		return nil, "", fmt.Errorf("requested certificate lifetime %d seconds is above the maximum of %d seconds",
			*csr.Spec.ExpirationSeconds, r.MaxCertificateLifetimeSeconds)
	}

	requested, err := identity.Parse(certificateRequest.Subject.CommonName)
	if err != nil {
		return nil, "", fmt.Errorf("common name is not a host identity: %w", err)
	}

	tokenID, isBootstrapUser := strings.CutPrefix(csr.Spec.Username, bootstrapUserPrefix)
	if !isBootstrapUser || tokenID == "" {
		return nil, "", fmt.Errorf("requester %q did not authenticate with a bootstrap token", csr.Spec.Username)
	}

	if !slices.Contains(csr.Spec.Groups, infrastructurev1beta1.BootstrapTokenExtraGroups) {
		return nil, "", fmt.Errorf("requester groups must include %s, got %v", infrastructurev1beta1.BootstrapTokenExtraGroups, csr.Spec.Groups)
	}

	list := &infrastructurev1beta1.BootstrapKubeconfigList{}
	err = r.Client.List(ctx, list, client.MatchingFields{BootstrapKubeconfigTokenIDIndex: tokenID})
	if err != nil {
		return nil, "", &issuerLookupError{tokenID: tokenID, err: err}
	}

	if len(list.Items) != 1 {
		return nil, "", &issuerCountError{tokenID: tokenID, found: len(list.Items)}
	}
	issuer := &list.Items[0]

	err = r.checkTenant(ctx, tokenID, issuer.Namespace, requested.TenantNamespace)
	if err != nil {
		return issuer, "", err
	}

	// Organizations become groups of the certificate, so the tenant comes from
	// the issuer, not from the request.
	if !identity.HasOrganization(certificateRequest.Subject.Organization, issuer.Namespace) {
		return nil, "", fmt.Errorf("organization must be exactly %v in any order, got %v",
			identity.Organization(issuer.Namespace), certificateRequest.Subject.Organization)
	}

	if requested.NormalizedHostName != issuer.Spec.HostName {
		return issuer, "", fmt.Errorf("token %q was issued for host %q, but the request asks for host %q",
			tokenID, issuer.Spec.HostName, requested.NormalizedHostName)
	}

	err = r.checkNotHeldForOther(ctx, issuer, csr.Name)
	if err != nil {
		return issuer, "", err
	}

	commonName := certificateRequest.Subject.CommonName
	err = r.checkCommonNameFree(ctx, issuer, commonName)
	if err != nil {
		return issuer, "", err
	}

	return issuer, commonName, nil
}

// promoteClaim records Approved on the issuer that still shows csr as Claimed.
// An earlier reconcile approved the CSR and then failed to write the status,
// and the approval makes the retry stop before it would write it again.
func (r *ByoAdmissionReconciler) promoteClaim(ctx context.Context, csr *certv1.CertificateSigningRequest) error {
	tokenID, isBootstrapUser := strings.CutPrefix(csr.Spec.Username, bootstrapUserPrefix)
	if !isBootstrapUser || tokenID == "" {
		return nil
	}

	list := &infrastructurev1beta1.BootstrapKubeconfigList{}
	err := r.Client.List(ctx, list, client.MatchingFields{BootstrapKubeconfigTokenIDIndex: tokenID})
	if err != nil {
		return &issuerLookupError{tokenID: tokenID, err: err}
	}

	if len(list.Items) != 1 {
		return nil
	}

	issuer := &list.Items[0]
	if issuer.Status.CSRApproval != infrastructurev1beta1.CSRClaimed || issuer.Status.ApprovedCSRName != csr.Name {
		return nil
	}

	return r.setApprovalState(ctx, issuer, infrastructurev1beta1.CSRApproved)
}

// isHeld reports whether state means the token is reserved for a request.
func isHeld(state infrastructurev1beta1.CSRApprovalState) bool {
	return state == infrastructurev1beta1.CSRClaimed || state == infrastructurev1beta1.CSRApproved
}

// holds reports whether issuer reserves its token and common name. An approved
// state always does. A claim holds only while the CSR it names exists: a CSR
// that was deleted before its approval would otherwise block the token and the
// common name for good. The CSR is read from the API server, not the cache.
func (r *ByoAdmissionReconciler) holds(ctx context.Context, issuer *infrastructurev1beta1.BootstrapKubeconfig) (bool, error) {
	switch issuer.Status.CSRApproval {
	case infrastructurev1beta1.CSRApproved:
		return true, nil
	case infrastructurev1beta1.CSRClaimed:
		_, err := r.ClientSet.CertificatesV1().CertificateSigningRequests().Get(ctx, issuer.Status.ApprovedCSRName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, &holderLookupError{kind: "CertificateSigningRequest", err: err}
		}

		return true, nil
	default:
		return false, nil
	}
}

// checkNotHeldForOther returns an error when the token of issuer is reserved
// for a request other than csrName.
func (r *ByoAdmissionReconciler) checkNotHeldForOther(ctx context.Context, issuer *infrastructurev1beta1.BootstrapKubeconfig, csrName string) error {
	if issuer.Status.ApprovedCSRName == csrName {
		return nil
	}

	held, err := r.holds(ctx, issuer)
	if err != nil {
		return err
	}
	if held {
		return fmt.Errorf("token %q already has CSR %q claimed or approved, so CSR %q is denied",
			issuer.Status.TokenID, issuer.Status.ApprovedCSRName, csrName)
	}

	return nil
}

// setApprovalState writes state to the status of issuer. The write fails on a
// stale resource version.
func (r *ByoAdmissionReconciler) setApprovalState(ctx context.Context, issuer *infrastructurev1beta1.BootstrapKubeconfig, state infrastructurev1beta1.CSRApprovalState) error {
	issuer.Status.CSRApproval = state
	err := r.Client.Status().Update(ctx, issuer)
	if err != nil {
		return fmt.Errorf("record state %s for CSR %q on BootstrapKubeconfig %q: %w", state, issuer.Status.ApprovedCSRName, issuer.Name, err)
	}

	return nil
}

// holdsCSR reports whether the approver already claimed or approved the request
// named csrName for issuer's token.
func holdsCSR(issuer *infrastructurev1beta1.BootstrapKubeconfig, csrName string) bool {
	return isHeld(issuer.Status.CSRApproval) && issuer.Status.ApprovedCSRName == csrName
}

// checkTenant returns an error when the tenant the request asks for is not the
// namespace of the token's issuer, or when that namespace is marked as revoked.
// A failed read of the Namespace returns a tenantLookupError, which the
// reconcile retries and does not deny, so a request for a revoked tenant is
// never approved.
func (r *ByoAdmissionReconciler) checkTenant(ctx context.Context, tokenID, issuerNamespace, requestedTenant string) error {
	if requestedTenant != issuerNamespace {
		return fmt.Errorf("token %q was issued in namespace %q, but the request asks for tenant %q",
			tokenID, issuerNamespace, requestedTenant)
	}

	if r.TenantRevokedAnnotation == "" {
		return nil
	}

	namespace := &corev1.Namespace{}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: issuerNamespace}, namespace)
	if err != nil {
		return &tenantLookupError{namespace: issuerNamespace, err: err}
	}

	value, revoked := namespace.Annotations[r.TenantRevokedAnnotation]
	if revoked && value != "false" {
		return fmt.Errorf("%w: namespace %q has annotation %s set to %q", ErrTenantRevoked, issuerNamespace, r.TenantRevokedAnnotation, value)
	}

	return nil
}

// checkCommonNameFree returns an error when another object in the tenant of
// issuer already holds commonName: a BootstrapKubeconfig that claimed or
// approved it, or a ByoHost with that identity. A ByoHost holder is allowed
// only for a reissue: commonName is the reissue identity of issuer and exactly
// one ByoHost holds it.
func (r *ByoAdmissionReconciler) checkCommonNameFree(ctx context.Context, issuer *infrastructurev1beta1.BootstrapKubeconfig, commonName string) error {
	issuers := &infrastructurev1beta1.BootstrapKubeconfigList{}
	err := r.APIReader.List(ctx, issuers, client.InNamespace(issuer.Namespace))
	if err != nil {
		return &holderLookupError{kind: "BootstrapKubeconfig", err: err}
	}

	for i := range issuers.Items {
		other := &issuers.Items[i]
		if other.Name == issuer.Name || other.Status.ApprovedCommonName != commonName {
			continue
		}

		held, holdErr := r.holds(ctx, other)
		if holdErr != nil {
			return holdErr
		}
		if held {
			return &heldByIssuerError{commonName: commonName, holder: other.Name}
		}
	}

	hosts := &infrastructurev1beta1.ByoHostList{}
	err = r.APIReader.List(ctx, hosts, client.InNamespace(issuer.Namespace))
	if err != nil {
		return &holderLookupError{kind: "ByoHost", err: err}
	}

	var holders []string
	for i := range hosts.Items {
		if hosts.Items[i].Spec.Identity == commonName {
			holders = append(holders, hosts.Items[i].Name)
		}
	}

	reissue := issuer.Spec.ReissueIdentity == commonName
	if len(holders) == 0 && !reissue {
		return nil
	}

	if reissue && len(holders) == 1 {
		return nil
	}
	if reissue {
		return fmt.Errorf("reissue of common name %q needs exactly one ByoHost that holds it, found %d", commonName, len(holders))
	}

	return &heldByHostError{commonName: commonName, holder: holders[0]}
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
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			return isByoCSR(e.Object)
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			return isByoCSR(e.ObjectOld)
		},
	}
}

func isByoCSR(obj client.Object) bool {
	csr, ok := obj.(*certv1.CertificateSigningRequest)
	if !ok {
		return false
	}

	return strings.HasPrefix(csr.Name, "byoh-csr-") && csr.Spec.SignerName == certv1.KubeAPIServerClientSignerName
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
