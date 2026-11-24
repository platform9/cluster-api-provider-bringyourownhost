// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
)

const (
	revokedTenant     = "dg-d-default-service"
	revokedAnnotation = "example.com/byoh-revoked"
	revokedIdentity   = "byoh:host:dg-d-default-service:worker-1-a1b2c"
	revokedTokenID    = "abcdef"
	revokedLifetime   = 3600
)

// revokedTenantReconciler returns an approver over a fake client that holds
// the tenant Namespace with the given annotations and one BootstrapKubeconfig
// that issued token abcdef. nsGetErr, when set, is the error of every Namespace
// read.
func revokedTenantReconciler(t *testing.T, annotation string, annotations map[string]string, nsGetErr error) *ByoAdmissionReconciler {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, infrastructurev1beta1.AddToScheme(scheme))

	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: revokedTenant, Annotations: annotations}}
	bkc := &infrastructurev1beta1.BootstrapKubeconfig{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-1-a1b2c", Namespace: revokedTenant},
		Spec:       infrastructurev1beta1.BootstrapKubeconfigSpec{HostName: "worker-1"},
		Status:     infrastructurev1beta1.BootstrapKubeconfigStatus{TokenID: revokedTokenID},
	}

	funcs := interceptor.Funcs{}
	if nsGetErr != nil {
		funcs.Get = func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.Namespace); ok {
				return nsGetErr
			}

			return cl.Get(ctx, key, obj, opts...)
		}
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(namespace, bkc).
		WithStatusSubresource(&infrastructurev1beta1.BootstrapKubeconfig{}).
		WithIndex(&infrastructurev1beta1.BootstrapKubeconfig{}, BootstrapKubeconfigTokenIDIndex, IndexBootstrapKubeconfigByTokenID).
		WithInterceptorFuncs(funcs).
		Build()

	return &ByoAdmissionReconciler{
		Client:                        cl,
		APIReader:                     cl,
		MaxCertificateLifetimeSeconds: revokedLifetime,
		TenantRevokedAnnotation:       annotation,
	}
}

// revokedTenantCSR returns a request for the identity of the BootstrapKubeconfig's host
// that passes every check except the tenant one.
func revokedTenantCSR(t *testing.T) *certv1.CertificateSigningRequest {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{
			CommonName:   revokedIdentity,
			Organization: identity.Organization(revokedTenant),
		},
	}, key)
	require.NoError(t, err)

	return &certv1.CertificateSigningRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "csr-1"},
		Spec: certv1.CertificateSigningRequestSpec{
			Request:           pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}),
			SignerName:        certv1.KubeAPIServerClientSignerName,
			Usages:            []certv1.KeyUsage{certv1.UsageClientAuth},
			ExpirationSeconds: ptr.To(int32(revokedLifetime)),
			Username:          bootstrapUserPrefix + revokedTokenID,
			Groups:            []string{infrastructurev1beta1.BootstrapTokenExtraGroups},
		},
	}
}

func TestByoAdmissionReconciler_validateCSR(t *testing.T) {
	errNamespaceRead := errors.New("API server unavailable")

	testCases := []struct {
		name        string
		annotation  string
		annotations map[string]string
		nsGetErr    error
		wantErr     error
	}{
		{
			name:       "check disabled and tenant marked revoked",
			annotation: "",
			annotations: map[string]string{
				revokedAnnotation: "true",
			},
		},
		{
			name:        "annotation absent",
			annotation:  revokedAnnotation,
			annotations: nil,
		},
		{
			name:       "other annotation set to true",
			annotation: revokedAnnotation,
			annotations: map[string]string{
				"example.com/unrelated": "true",
			},
		},
		{
			name:       "annotation false",
			annotation: revokedAnnotation,
			annotations: map[string]string{
				revokedAnnotation: "false",
			},
		},
		{
			name:       "annotation true",
			annotation: revokedAnnotation,
			annotations: map[string]string{
				revokedAnnotation: "true",
			},
			wantErr: ErrTenantRevoked,
		},
		{
			name:       "annotation with an empty value",
			annotation: revokedAnnotation,
			annotations: map[string]string{
				revokedAnnotation: "",
			},
			wantErr: ErrTenantRevoked,
		},
		{
			name:       "annotation false in capitals",
			annotation: revokedAnnotation,
			annotations: map[string]string{
				revokedAnnotation: "False",
			},
			wantErr: ErrTenantRevoked,
		},
		{
			name:       "annotation with a typo",
			annotation: revokedAnnotation,
			annotations: map[string]string{
				revokedAnnotation: "ture",
			},
			wantErr: ErrTenantRevoked,
		},
		{
			name:        "Namespace read fails",
			annotation:  revokedAnnotation,
			annotations: nil,
			nsGetErr:    errNamespaceRead,
			wantErr:     errNamespaceRead,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := revokedTenantReconciler(t, tc.annotation, tc.annotations, tc.nsGetErr)

			list := &infrastructurev1beta1.BootstrapKubeconfigList{}
			err := r.Client.List(t.Context(), list, client.MatchingFields{BootstrapKubeconfigTokenIDIndex: revokedTokenID})
			require.NoError(t, err)

			commonName, err := r.validateCSR(t.Context(), revokedTenantCSR(t), revokedTokenID, true, list.Items)

			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Empty(t, commonName)

				return
			}
			require.NoError(t, err)
			assert.Equal(t, revokedIdentity, commonName)
		})
	}
}

// TestByoAdmissionReconciler_Reconcile_revokedAfterClaim claims a request, then
// revokes the tenant. The retry denies the request, and the common name is free
// for another token afterwards.
func TestByoAdmissionReconciler_Reconcile_revokedAfterClaim(t *testing.T) {
	r := revokedTenantReconciler(t, revokedAnnotation, map[string]string{revokedAnnotation: "true"}, nil)
	csr := revokedTenantCSR(t)
	r.ClientSet = k8sfake.NewSimpleClientset(csr)

	bkcKey := client.ObjectKey{Namespace: revokedTenant, Name: "worker-1-a1b2c"}
	bkc := &infrastructurev1beta1.BootstrapKubeconfig{}
	err := r.Client.Get(t.Context(), bkcKey, bkc)
	require.NoError(t, err)
	bkc.Status.CSRApproval = infrastructurev1beta1.CSRClaimed
	bkc.Status.ApprovedCSRName = csr.Name
	bkc.Status.ApprovedCommonName = revokedIdentity
	err = r.Client.Status().Update(t.Context(), bkc)
	require.NoError(t, err)

	other := &infrastructurev1beta1.BootstrapKubeconfig{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-1-d4e5f", Namespace: revokedTenant},
		Spec:       infrastructurev1beta1.BootstrapKubeconfigSpec{HostName: "worker-1"},
		Status:     infrastructurev1beta1.BootstrapKubeconfigStatus{TokenID: "fedcba"},
	}
	err = r.Client.Create(t.Context(), other)
	require.NoError(t, err)

	err = r.checkCommonNameFree(t.Context(), other, revokedIdentity)
	require.EqualError(t, err, `common name "byoh:host:dg-d-default-service:worker-1-a1b2c" is already held by BootstrapKubeconfig "worker-1-a1b2c"`)

	_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Name: csr.Name}})
	require.NoError(t, err)

	gotCSR, err := r.ClientSet.CertificatesV1().CertificateSigningRequests().Get(t.Context(), csr.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, gotCSR.Status.Conditions, 1)
	assert.Equal(t, certv1.CertificateDenied, gotCSR.Status.Conditions[0].Type)

	got := &infrastructurev1beta1.BootstrapKubeconfig{}
	err = r.Client.Get(t.Context(), bkcKey, got)
	require.NoError(t, err)
	wantStatus := infrastructurev1beta1.BootstrapKubeconfigStatus{
		TokenID:            revokedTokenID,
		CSRApproval:        infrastructurev1beta1.CSRNotApproved,
		ApprovedCSRName:    csr.Name,
		ApprovedCommonName: revokedIdentity,
	}
	assert.Equal(t, wantStatus, got.Status)

	err = r.checkCommonNameFree(t.Context(), other, revokedIdentity)
	require.NoError(t, err)
}

// TestByoAdmissionReconciler_checkCommonNameFree_heldByHost finds a ByoHost that
// holds the common name of a request that is not a reissue.
func TestByoAdmissionReconciler_checkCommonNameFree_heldByHost(t *testing.T) {
	r := revokedTenantReconciler(t, revokedAnnotation, nil, nil)
	host := &infrastructurev1beta1.ByoHost{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-1-a1b2c", Namespace: revokedTenant},
		Spec:       infrastructurev1beta1.ByoHostSpec{Identity: revokedIdentity},
	}
	err := r.Client.Create(t.Context(), host)
	require.NoError(t, err)
	bkc := &infrastructurev1beta1.BootstrapKubeconfig{}
	err = r.Client.Get(t.Context(), client.ObjectKey{Namespace: revokedTenant, Name: "worker-1-a1b2c"}, bkc)
	require.NoError(t, err)

	err = r.checkCommonNameFree(t.Context(), bkc, revokedIdentity)

	require.EqualError(t, err, `common name "byoh:host:dg-d-default-service:worker-1-a1b2c" is already held by ByoHost "worker-1-a1b2c"`)
}

// TestByoAdmissionReconciler_Reconcile_tenantReadFails fails the Namespace read
// of a valid request. The reconcile returns the error for a retry and writes no
// denial, and the retry approves the request once the read works.
func TestByoAdmissionReconciler_Reconcile_tenantReadFails(t *testing.T) {
	readErr := errors.New("API server timeout")
	r := revokedTenantReconciler(t, revokedAnnotation, nil, readErr)
	csr := revokedTenantCSR(t)
	r.ClientSet = k8sfake.NewSimpleClientset(csr)

	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Name: csr.Name}})
	var lookupErr *lookupError
	require.ErrorAs(t, err, &lookupErr)
	require.ErrorIs(t, err, readErr)

	got, err := r.ClientSet.CertificatesV1().CertificateSigningRequests().Get(t.Context(), csr.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, got.Status.Conditions)
}
