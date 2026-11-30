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
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
)

const (
	revokedTenant     = "dg-d-default-service"
	revokedAnnotation = "barista.platform9.io/byoh-revoked"
	revokedIdentity   = "byoh:host:dg-d-default-service:worker-1-a1b2c"
	revokedTokenID    = "abcdef"
	revokedLifetime   = int32(3600)
)

// revokedTenantReconciler returns an approver over a fake client that holds
// the tenant Namespace with the given annotations and one BootstrapKubeconfig
// that issued token abcdef. nsGetFails makes every Namespace read fail.
func revokedTenantReconciler(t *testing.T, annotation string, annotations map[string]string, nsGetFails bool) *ByoAdmissionReconciler {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, infrastructurev1beta1.AddToScheme(scheme))

	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: revokedTenant, Annotations: annotations}}
	issuer := &infrastructurev1beta1.BootstrapKubeconfig{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-1-a1b2c", Namespace: revokedTenant},
		Spec:       infrastructurev1beta1.BootstrapKubeconfigSpec{HostName: "worker-1"},
		Status:     infrastructurev1beta1.BootstrapKubeconfigStatus{TokenID: revokedTokenID},
	}

	funcs := interceptor.Funcs{}
	if nsGetFails {
		funcs.Get = func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.Namespace); ok {
				return errors.New("API server unavailable")
			}

			return cl.Get(ctx, key, obj, opts...)
		}
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(namespace, issuer).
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

// revokedTenantCSR returns a request for the identity of the issuer's host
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
			ExpirationSeconds: ptr.To(revokedLifetime),
			Username:          bootstrapUserPrefix + revokedTokenID,
			Groups:            []string{bootstrapGroup},
		},
	}
}

func TestByoAdmissionReconciler_ValidateCSR_tenantRevoked(t *testing.T) {
	testCases := []struct {
		name        string
		annotation  string
		annotations map[string]string
		nsGetFails  bool
		wantErr     string
	}{
		{
			name:       "check disabled and tenant marked revoked",
			annotation: "",
			annotations: map[string]string{
				revokedAnnotation: "true",
			},
			wantErr: "",
		},
		{
			name:        "no annotation on the Namespace",
			annotation:  revokedAnnotation,
			annotations: nil,
			wantErr:     "",
		},
		{
			name:       "annotation grants",
			annotation: revokedAnnotation,
			annotations: map[string]string{
				revokedAnnotation: "false",
			},
			wantErr: "",
		},
		{
			name:       "annotation revokes",
			annotation: revokedAnnotation,
			annotations: map[string]string{
				revokedAnnotation: "true",
			},
			wantErr: `tenant "dg-d-default-service" is revoked`,
		},
		{
			name:       "annotation with a typo revokes",
			annotation: revokedAnnotation,
			annotations: map[string]string{
				revokedAnnotation: "ture",
			},
			wantErr: `tenant "dg-d-default-service" is revoked`,
		},
		{
			name:        "Namespace read fails",
			annotation:  revokedAnnotation,
			annotations: nil,
			nsGetFails:  true,
			wantErr:     "to check whether the tenant is revoked",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := revokedTenantReconciler(t, tc.annotation, tc.annotations, tc.nsGetFails)

			issuer, commonName, err := r.validateCSR(t.Context(), revokedTenantCSR(t))

			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				assert.Nil(t, issuer)

				return
			}
			require.NoError(t, err)
			assert.Equal(t, revokedIdentity, commonName)
			require.NotNil(t, issuer)
			assert.Equal(t, "worker-1-a1b2c", issuer.Name)
		})
	}
}
