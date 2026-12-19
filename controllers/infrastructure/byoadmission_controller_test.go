// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"
	certcsr "k8s.io/client-go/util/certificate/csr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
	controllers "github.com/platform9/cluster-api-provider-bringyourownhost/controllers/infrastructure"
	"github.com/platform9/cluster-api-provider-bringyourownhost/test/builder"
)

const (
	// hostRBACName is the name of the Role and RoleBinding the approver creates for
	// the host admissionIdentity.
	hostRBACName = "byoh-host-worker-1-a1b2c"

	admissionNamespace = "tenant-a"
	admissionHostName  = "worker-1"
	admissionTokenID   = "abcdef"
	admissionCSRName   = "byoh-csr-worker-1"
	admissionIdentity  = "byoh:host:tenant-a:worker-1-a1b2c"
	admissionUsername  = "system:bootstrap:abcdef"

	// admissionMaxLifetime is the cap the tests set on the approver, and the
	// lifetime admissionCSR requests.
	admissionMaxLifetime = 3600

	// agentDefaultLifetimeSeconds is the lifetime the host agent requests by
	// default, one year.
	agentDefaultLifetimeSeconds = 86400 * 365
)

// admissionBootstrapKubeconfig returns a BootstrapKubeconfig that issued token tokenID for
// the host admissionHostName.
func admissionBootstrapKubeconfig(name, namespace, tokenID string) *infrastructurev1beta1.BootstrapKubeconfig {
	return &infrastructurev1beta1.BootstrapKubeconfig{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       infrastructurev1beta1.BootstrapKubeconfigSpec{HostName: admissionHostName},
		Status:     infrastructurev1beta1.BootstrapKubeconfigStatus{TokenID: tokenID},
	}
}

// admissionCSR builds a CSR of a valid host request, with the requester
// username and common name given.
func admissionCSR(t *testing.T, username, cn string) *certv1.CertificateSigningRequest {
	t.Helper()

	csr, err := builder.CertificateSigningRequest(admissionCSRName, cn, "byoh:hosts:tenant-a", 2048).WithUsername(username).Build()
	require.NoError(t, err)
	csr.Spec.Request = certificateRequestPEM(t, cn, []string{"byoh:hosts:tenant-a"})
	csr.Spec.Groups = []string{"system:bootstrappers", "system:bootstrappers:byoh", "system:authenticated"}
	csr.Spec.ExpirationSeconds = ptr.To(int32(admissionMaxLifetime))

	return csr
}

// certificateRequestPEM returns a PEM certificate request with the given common
// name and organizations.
func certificateRequestPEM(t *testing.T, cn string, orgs []string) []byte {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: cn, Organization: orgs},
	}, key)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

// reconcileAdmission reconciles csr against a fake API server holding BootstrapKubeconfigs,
// and returns the reconcile result and error with the conditions the CSR ends
// with. listFails makes every list of BootstrapKubeconfigs fail.
func reconcileAdmission(t *testing.T, csr *certv1.CertificateSigningRequest, bkcs []client.Object, listFails bool) (ctrl.Result, []certv1.CertificateSigningRequestCondition, error) {
	t.Helper()

	funcs := interceptor.Funcs{}
	if listFails {
		funcs.List = func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
			return errors.New("cache not started")
		}
	}
	cl := newAdmissionClient(t, &funcs, bkcs...)
	clientSet := fake.NewSimpleClientset(csr)

	return reconcileAdmissionWith(t, clientSet, cl, csr.Name)
}

// newAdmissionClient returns a fake client that holds objs and indexes
// BootstrapKubeconfigs by token id, like the manager's cache does.
func newAdmissionClient(t *testing.T, funcs *interceptor.Funcs, objs ...client.Object) client.Client {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, infrastructurev1beta1.AddToScheme(scheme))

	return ctrlfake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&infrastructurev1beta1.BootstrapKubeconfig{}).
		WithIndex(&infrastructurev1beta1.BootstrapKubeconfig{}, controllers.BootstrapKubeconfigTokenIDIndex, controllers.IndexBootstrapKubeconfigByTokenID).
		WithInterceptorFuncs(*funcs).
		Build()
}

// reconcileAdmissionWith reconciles the CSR named csrName and returns the
// result and error with the conditions the CSR ends with.
func reconcileAdmissionWith(t *testing.T, clientSet *fake.Clientset, cl client.Client, csrName string) (ctrl.Result, []certv1.CertificateSigningRequestCondition, error) {
	t.Helper()

	reconciler := &controllers.ByoAdmissionReconciler{
		ClientSet:                     clientSet,
		Client:                        cl,
		APIReader:                     cl,
		MaxCertificateLifetimeSeconds: admissionMaxLifetime,
	}

	result, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Name: csrName}})

	got, getErr := clientSet.CertificatesV1().CertificateSigningRequests().Get(t.Context(), csrName, metav1.GetOptions{})
	require.NoError(t, getErr)

	return result, got.Status.Conditions, err
}

func TestByoAdmissionReconciler_Reconcile_BootstrapKubeconfigLookup(t *testing.T) {
	denied := func(message string) certv1.CertificateSigningRequestCondition {
		return certv1.CertificateSigningRequestCondition{
			Type:    certv1.CertificateDenied,
			Status:  corev1.ConditionTrue,
			Reason:  "DeniedByByoAdmissionController",
			Message: message,
		}
	}

	testCases := []struct {
		name           string
		csr            func(t *testing.T) *certv1.CertificateSigningRequest
		bkcs           []client.Object
		listFails      bool
		wantResult     ctrl.Result
		wantConditions []certv1.CertificateSigningRequestCondition
		wantErr        bool
	}{
		{
			name: "listing the BootstrapKubeconfigs fails",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, admissionIdentity)
			},
			bkcs:           []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			listFails:      true,
			wantConditions: nil,
			wantErr:        true,
		},
		{
			name: "token matches no object on a request created just now",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				csr := admissionCSR(t, admissionUsername, admissionIdentity)
				csr.CreationTimestamp = metav1.Now()
				return csr
			},
			bkcs:           []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, "zzzzzz")},
			wantResult:     ctrl.Result{RequeueAfter: 5 * time.Second},
			wantConditions: nil,
			wantErr:        false,
		},
		{
			name: "token matches no object on a request older than the lookup window",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				csr := admissionCSR(t, admissionUsername, admissionIdentity)
				csr.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
				return csr
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, "zzzzzz")},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`exactly one BootstrapKubeconfig must have token id "abcdef", found 0`),
			},
			wantErr: false,
		},
		{
			name: "token on two objects on a request created just now",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				csr := admissionCSR(t, admissionUsername, admissionIdentity)
				csr.CreationTimestamp = metav1.Now()
				return csr
			},
			bkcs: []client.Object{
				admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID),
				admissionBootstrapKubeconfig("worker-1-d3e4f", "tenant-b", admissionTokenID),
			},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`exactly one BootstrapKubeconfig must have token id "abcdef", found 2`),
			},
			wantErr: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result, conditions, err := reconcileAdmission(t, tc.csr(t), tc.bkcs, tc.listFails)

			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantResult, result)
			assert.Equal(t, tc.wantConditions, conditions)
		})
	}
}

func TestByoAdmissionReconciler_Reconcile(t *testing.T) {
	approved := certv1.CertificateSigningRequestCondition{
		Type:   certv1.CertificateApproved,
		Status: corev1.ConditionTrue,
		Reason: "ApprovedByByoAdmissionController",
	}
	denied := func(message string) certv1.CertificateSigningRequestCondition {
		return certv1.CertificateSigningRequestCondition{
			Type:    certv1.CertificateDenied,
			Status:  corev1.ConditionTrue,
			Reason:  "DeniedByByoAdmissionController",
			Message: message,
		}
	}

	testCases := []struct {
		name           string
		csr            func(t *testing.T) *certv1.CertificateSigningRequest
		bkcs           []client.Object
		wantConditions []certv1.CertificateSigningRequestCondition
		wantErr        bool
	}{
		{
			name: "matching request",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, admissionIdentity)
			},
			bkcs:           []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{approved},
			wantErr:        false,
		},
		{
			name: "other host",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, "byoh:host:tenant-a:worker-10-a1b2c")
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`token "abcdef" was issued for host "worker-1", but the request asks for host "worker-10"`),
			},
			wantErr: false,
		},
		{
			name: "other tenant",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, "byoh:host:tenant-b:worker-1-a1b2c")
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`token "abcdef" was issued in namespace "tenant-a", but the request asks for tenant "tenant-b"`),
			},
			wantErr: false,
		},
		{
			name: "token matches no object",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, admissionIdentity)
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, "zzzzzz")},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`exactly one BootstrapKubeconfig must have token id "abcdef", found 0`),
			},
			wantErr: false,
		},
		{
			name: "token on two objects",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, admissionIdentity)
			},
			bkcs: []client.Object{
				admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID),
				admissionBootstrapKubeconfig("worker-1-d3e4f", "tenant-b", admissionTokenID),
			},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`exactly one BootstrapKubeconfig must have token id "abcdef", found 2`),
			},
			wantErr: false,
		},
		{
			name: "requester is not a bootstrap user",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, "alice", admissionIdentity)
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`requester "alice" did not authenticate with a bootstrap token`),
			},
			wantErr: false,
		},
		{
			name: "bootstrap user with an empty token id",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, "system:bootstrap:", admissionIdentity)
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, "")},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`requester "system:bootstrap:" did not authenticate with a bootstrap token`),
			},
			wantErr: false,
		},
		{
			name: "common name is an email address",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, "user@example.com")
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`common name is not a host identity: identity "user@example.com" is invalid: does not start with "byoh:host:"`),
			},
			wantErr: false,
		},
		{
			name: "common name is a Dex identity",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, "du:user@example.com")
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`common name is not a host identity: identity "du:user@example.com" is invalid: does not start with "byoh:host:"`),
			},
			wantErr: false,
		},
		{
			name: "common name without the host prefix",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, "tenant-a:worker-1-a1b2c")
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`common name is not a host identity: identity "tenant-a:worker-1-a1b2c" is invalid: does not start with "byoh:host:"`),
			},
			wantErr: false,
		},
		{
			name: "common name with a bad suffix",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				return admissionCSR(t, admissionUsername, "byoh:host:tenant-a:worker-1-A1B2C")
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`common name is not a host identity: identity "byoh:host:tenant-a:worker-1-A1B2C" is invalid: has an invalid suffix "A1B2C": want 5 characters in [a-z0-9]; has an invalid name "worker-1-A1B2C": a lowercase RFC 1123 subdomain must consist of lower case alphanumeric characters, '-' or '.', and must start and end with an alphanumeric character (e.g. 'example.com', regex used for validation is '[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*')`),
			},
			wantErr: false,
		},
		{
			name: "other signer",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				csr := admissionCSR(t, admissionUsername, admissionIdentity)
				csr.Spec.SignerName = certv1.KubeletServingSignerName
				return csr
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`signer must be kubernetes.io/kube-apiserver-client, got "kubernetes.io/kubelet-serving"`),
			},
			wantErr: false,
		},
		{
			name: "extra usage",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				csr := admissionCSR(t, admissionUsername, admissionIdentity)
				csr.Spec.Usages = []certv1.KeyUsage{certv1.UsageClientAuth, certv1.UsageServerAuth}
				return csr
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`usages must be exactly [client auth], got [client auth server auth]`),
			},
			wantErr: false,
		},
		{
			name: "request is not PEM",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				csr := admissionCSR(t, admissionUsername, admissionIdentity)
				csr.Spec.Request = []byte("garbage")
				return csr
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`certificate request is not PEM encoded`),
			},
			wantErr: false,
		},
		{
			name: "requester without the byoh bootstrap group",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				csr := admissionCSR(t, admissionUsername, admissionIdentity)
				csr.Spec.Groups = []string{"system:bootstrappers", "system:authenticated"}
				return csr
			},
			bkcs: []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied(`requester groups must include system:bootstrappers:byoh, got [system:bootstrappers system:authenticated]`),
			},
			wantErr: false,
		},
		{
			name: "already approved with a request that would be denied",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				csr := admissionCSR(t, "alice", "user@example.com")
				csr.Status.Conditions = []certv1.CertificateSigningRequestCondition{approved}
				return csr
			},
			wantConditions: []certv1.CertificateSigningRequestCondition{approved},
			wantErr:        false,
		},
		{
			name: "already denied with a request that would be approved",
			csr: func(t *testing.T) *certv1.CertificateSigningRequest {
				csr := admissionCSR(t, admissionUsername, admissionIdentity)
				csr.Status.Conditions = []certv1.CertificateSigningRequestCondition{{Type: certv1.CertificateDenied}}
				return csr
			},
			bkcs:           []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantConditions: []certv1.CertificateSigningRequestCondition{{Type: certv1.CertificateDenied}},
			wantErr:        false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, conditions, err := reconcileAdmission(t, tc.csr(t), tc.bkcs, false)

			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantConditions, conditions)
		})
	}
}

// TestByoAdmissionReconciler_Reconcile_Organization checks the organizations of
// the request against the tenant of the BootstrapKubeconfig.
func TestByoAdmissionReconciler_Reconcile_Organization(t *testing.T) {
	approved := certv1.CertificateSigningRequestCondition{
		Type:   certv1.CertificateApproved,
		Status: corev1.ConditionTrue,
		Reason: "ApprovedByByoAdmissionController",
	}
	denied := func(got string) certv1.CertificateSigningRequestCondition {
		return certv1.CertificateSigningRequestCondition{
			Type:    certv1.CertificateDenied,
			Status:  corev1.ConditionTrue,
			Reason:  "DeniedByByoAdmissionController",
			Message: "organization must be exactly [byoh:hosts:tenant-a], got " + got,
		}
	}

	testCases := []struct {
		name           string
		organization   []string
		wantConditions []certv1.CertificateSigningRequestCondition
	}{
		{
			name:           "tenant group",
			organization:   []string{"byoh:hosts:tenant-a"},
			wantConditions: []certv1.CertificateSigningRequestCondition{approved},
		},
		{
			name:           "hosts group and tenant group",
			organization:   []string{"byoh:hosts", "byoh:hosts:tenant-a"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:hosts byoh:hosts:tenant-a]")},
		},
		{
			name:           "tenant group of another tenant",
			organization:   []string{"byoh:hosts:tenant-b"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:hosts:tenant-b]")},
		},
		{
			name:           "hosts group only",
			organization:   []string{"byoh:hosts"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:hosts]")},
		},
		{
			name:           "empty organization",
			organization:   nil,
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[]")},
		},
		{
			name:           "extra organization",
			organization:   []string{"byoh:hosts:tenant-a", "extra"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[extra byoh:hosts:tenant-a]")},
		},
		{
			name:           "duplicate tenant group",
			organization:   []string{"byoh:hosts:tenant-a", "byoh:hosts:tenant-a"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:hosts:tenant-a byoh:hosts:tenant-a]")},
		},
		{
			name:           "system:masters",
			organization:   []string{"system:masters"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[system:masters]")},
		},
		{
			name:           "byoh:hosts:tenant-a-b group",
			organization:   []string{"byoh:hosts:tenant-a-b"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:hosts:tenant-a-b]")},
		},
		{
			name:           "byoh:hosts:tenant group",
			organization:   []string{"byoh:hosts:tenant"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:hosts:tenant]")},
		},
		{
			name:           "byoh:host:tenant-a singular identity prefix",
			organization:   []string{"byoh:host:tenant-a"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:host:tenant-a]")},
		},
		{
			name:           "byoh:hosts:tenant-a:x group",
			organization:   []string{"byoh:hosts:tenant-a:x"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:hosts:tenant-a:x]")},
		},
		{
			name:           "byoh:hosts:TENANT-A group",
			organization:   []string{"byoh:hosts:TENANT-A"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:hosts:TENANT-A]")},
		},
		{
			name:           "byoh:hosts: group with an empty tenant namespace",
			organization:   []string{"byoh:hosts:"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[byoh:hosts:]")},
		},
		{
			name:           "tenant group and system:masters",
			organization:   []string{"byoh:hosts:tenant-a", "system:masters"},
			wantConditions: []certv1.CertificateSigningRequestCondition{denied("[system:masters byoh:hosts:tenant-a]")},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			csr := admissionCSR(t, admissionUsername, admissionIdentity)
			csr.Spec.Request = certificateRequestPEM(t, admissionIdentity, tc.organization)
			bkcs := []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)}

			_, conditions, err := reconcileAdmission(t, csr, bkcs, false)
			require.NoError(t, err)
			assert.Equal(t, tc.wantConditions, conditions)
		})
	}
}

func TestByoAdmissionReconciler_Reconcile_MissingCSR(t *testing.T) {
	reconciler := &controllers.ByoAdmissionReconciler{ClientSet: fake.NewSimpleClientset()}

	result, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Name: admissionCSRName}})

	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)
}

func TestIndexBootstrapKubeconfigByTokenID(t *testing.T) {
	testCases := []struct {
		name string
		obj  client.Object
		want []string
	}{
		{
			name: "object with a token",
			obj:  admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID),
			want: []string{admissionTokenID},
		},
		{
			name: "object without a token yet",
			obj:  admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, ""),
			want: nil,
		},
		{
			name: "object of another kind",
			obj:  &corev1.Secret{},
			want: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := controllers.IndexBootstrapKubeconfigByTokenID(tc.obj)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestByoCSRPredicate(t *testing.T) {
	testCases := []struct {
		name    string
		csrName string
		signer  string
		want    bool
	}{
		{
			name:    "byoh-csr- name and kube-apiserver-client signer",
			csrName: "byoh-csr-worker-1",
			signer:  certv1.KubeAPIServerClientSignerName,
			want:    true,
		},
		{
			name:    "byoh-csr- name and kubelet client signer",
			csrName: "byoh-csr-worker-1",
			signer:  certv1.KubeAPIServerClientKubeletSignerName,
			want:    false,
		},
		{
			name:    "other name and kube-apiserver-client signer",
			csrName: "csr-worker-1",
			signer:  certv1.KubeAPIServerClientSignerName,
			want:    false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			csr := &certv1.CertificateSigningRequest{
				ObjectMeta: metav1.ObjectMeta{Name: tc.csrName},
				Spec: certv1.CertificateSigningRequestSpec{
					SignerName: tc.signer,
				},
			}
			predicate := controllers.ByoCSRPredicate()

			gotCreate := predicate.Create(event.CreateEvent{Object: csr})
			gotUpdate := predicate.Update(event.UpdateEvent{ObjectOld: csr, ObjectNew: csr})

			assert.Equal(t, tc.want, gotCreate)
			assert.Equal(t, tc.want, gotUpdate)
		})
	}
}

// approvedBootstrapKubeconfig returns a BootstrapKubeconfig whose status
// records an approved CSR.
func approvedBootstrapKubeconfig(name, tokenID, csrName, commonName string) *infrastructurev1beta1.BootstrapKubeconfig {
	bkc := admissionBootstrapKubeconfig(name, admissionNamespace, tokenID)
	bkc.Status.CSR.Approval = infrastructurev1beta1.CSRApproved
	bkc.Status.CSR.Name = csrName
	bkc.Status.CSR.CommonName = commonName

	return bkc
}

// claimedBootstrapKubeconfig returns a BootstrapKubeconfig whose status records
// a claimed CSR that is not approved yet.
func claimedBootstrapKubeconfig(name, tokenID, csrName, commonName string) *infrastructurev1beta1.BootstrapKubeconfig {
	bkc := approvedBootstrapKubeconfig(name, tokenID, csrName, commonName)
	bkc.Status.CSR.Approval = infrastructurev1beta1.CSRClaimed

	return bkc
}

// csrsWithClaims returns csr and the CSR that each claimed BootstrapKubeconfig in objs
// names. A claim holds the token only while its CSR exists.
func csrsWithClaims(csr *certv1.CertificateSigningRequest, objs []client.Object) []runtime.Object {
	csrs := []runtime.Object{csr}
	for _, obj := range objs {
		bkc, ok := obj.(*infrastructurev1beta1.BootstrapKubeconfig)
		if ok && bkc.Status.CSR.Approval == infrastructurev1beta1.CSRClaimed && bkc.Status.CSR.Name != csr.Name {
			csrs = append(csrs, &certv1.CertificateSigningRequest{ObjectMeta: metav1.ObjectMeta{Name: bkc.Status.CSR.Name}})
		}
	}

	return csrs
}

func TestByoAdmissionReconciler_Reconcile_OneCSRPerToken(t *testing.T) {
	const (
		otherCSRName  = "byoh-csr-worker-1-second"
		newSuffixCN   = "byoh:host:tenant-a:worker-1-xyz99"
		otherTokenID  = "fedcba"
		otherTokenUsr = "system:bootstrap:fedcba"
	)

	testCases := []struct {
		name         string
		csrName      string
		username     string
		commonName   string
		objects      []client.Object
		wantDenied   bool
		wantMessage  string
		wantApproved bool
		wantStatus   infrastructurev1beta1.BootstrapKubeconfigStatus
	}{
		{
			name:         "first CSR of a token",
			csrName:      admissionCSRName,
			username:     admissionUsername,
			commonName:   admissionIdentity,
			objects:      []client.Object{admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)},
			wantApproved: true,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
				CSR: infrastructurev1beta1.CSRStatus{
					Approval:   infrastructurev1beta1.CSRApproved,
					Name:       admissionCSRName,
					CommonName: admissionIdentity,
				},
			},
		},
		{
			name:       "second CSR with the same common name",
			csrName:    otherCSRName,
			username:   admissionUsername,
			commonName: admissionIdentity,
			objects:    []client.Object{approvedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, admissionCSRName, admissionIdentity)},
			wantDenied: true,
			wantMessage: `token "abcdef" already has CSR "byoh-csr-worker-1" claimed or approved, ` +
				`so CSR "byoh-csr-worker-1-second" is denied`,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
				CSR: infrastructurev1beta1.CSRStatus{
					Approval:   infrastructurev1beta1.CSRApproved,
					Name:       admissionCSRName,
					CommonName: admissionIdentity,
				},
			},
		},
		{
			name:       "second CSR while the first is only claimed",
			csrName:    otherCSRName,
			username:   admissionUsername,
			commonName: admissionIdentity,
			objects:    []client.Object{claimedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, admissionCSRName, admissionIdentity)},
			wantDenied: true,
			wantMessage: `token "abcdef" already has CSR "byoh-csr-worker-1" claimed or approved, ` +
				`so CSR "byoh-csr-worker-1-second" is denied`,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
				CSR: infrastructurev1beta1.CSRStatus{
					Approval:   infrastructurev1beta1.CSRClaimed,
					Name:       admissionCSRName,
					CommonName: admissionIdentity,
				},
			},
		},
		{
			name:         "same CSR again after its claim was written",
			csrName:      admissionCSRName,
			username:     admissionUsername,
			commonName:   admissionIdentity,
			objects:      []client.Object{claimedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, admissionCSRName, admissionIdentity)},
			wantApproved: true,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
				CSR: infrastructurev1beta1.CSRStatus{
					Approval:   infrastructurev1beta1.CSRApproved,
					Name:       admissionCSRName,
					CommonName: admissionIdentity,
				},
			},
		},
		{
			name:       "second CSR with a new suffix",
			csrName:    otherCSRName,
			username:   admissionUsername,
			commonName: newSuffixCN,
			objects:    []client.Object{approvedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, admissionCSRName, admissionIdentity)},
			wantDenied: true,
			wantMessage: `token "abcdef" already has CSR "byoh-csr-worker-1" claimed or approved, ` +
				`so CSR "byoh-csr-worker-1-second" is denied`,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
				CSR: infrastructurev1beta1.CSRStatus{
					Approval:   infrastructurev1beta1.CSRApproved,
					Name:       admissionCSRName,
					CommonName: admissionIdentity,
				},
			},
		},
		{
			name:         "same CSR again after its status was written",
			csrName:      admissionCSRName,
			username:     admissionUsername,
			commonName:   admissionIdentity,
			objects:      []client.Object{approvedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, admissionCSRName, admissionIdentity)},
			wantApproved: true,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
				CSR: infrastructurev1beta1.CSRStatus{
					Approval:   infrastructurev1beta1.CSRApproved,
					Name:       admissionCSRName,
					CommonName: admissionIdentity,
				},
			},
		},
		{
			name:       "CSR name recorded while the state is NotApproved",
			csrName:    otherCSRName,
			username:   admissionUsername,
			commonName: admissionIdentity,
			objects: []client.Object{
				func() client.Object {
					bkc := approvedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, admissionCSRName, admissionIdentity)
					bkc.Status.CSR.Approval = infrastructurev1beta1.CSRNotApproved
					return bkc
				}(),
			},
			wantApproved: true,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
				CSR: infrastructurev1beta1.CSRStatus{
					Approval:   infrastructurev1beta1.CSRApproved,
					Name:       otherCSRName,
					CommonName: admissionIdentity,
				},
			},
		},
		{
			name:       "common name held in another tenant",
			csrName:    admissionCSRName,
			username:   admissionUsername,
			commonName: admissionIdentity,
			objects: []client.Object{
				admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID),
				func() client.Object {
					other := approvedBootstrapKubeconfig("worker-1-other", otherTokenID, otherCSRName, admissionIdentity)
					other.Namespace = "tenant-b"
					return other
				}(),
				&infrastructurev1beta1.ByoHost{
					ObjectMeta: metav1.ObjectMeta{Name: "worker-1-a1b2c", Namespace: "tenant-b"},
					Spec:       infrastructurev1beta1.ByoHostSpec{Identity: admissionIdentity},
				},
			},
			wantApproved: true,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
				CSR: infrastructurev1beta1.CSRStatus{
					Approval:   infrastructurev1beta1.CSRApproved,
					Name:       admissionCSRName,
					CommonName: admissionIdentity,
				},
			},
		},
		{
			name:       "common name held by another token in the tenant",
			csrName:    admissionCSRName,
			username:   otherTokenUsr,
			commonName: admissionIdentity,
			objects: []client.Object{
				admissionBootstrapKubeconfig("worker-1-other", admissionNamespace, otherTokenID),
				approvedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, otherCSRName, admissionIdentity),
			},
			wantDenied:  true,
			wantMessage: `common name "` + admissionIdentity + `" is already held by BootstrapKubeconfig "worker-1-a1b2c"`,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: otherTokenID,
			},
		},
		{
			name:       "common name claimed by another token in the tenant",
			csrName:    admissionCSRName,
			username:   otherTokenUsr,
			commonName: admissionIdentity,
			objects: []client.Object{
				admissionBootstrapKubeconfig("worker-1-other", admissionNamespace, otherTokenID),
				claimedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, otherCSRName, admissionIdentity),
			},
			wantDenied:  true,
			wantMessage: `common name "` + admissionIdentity + `" is already held by BootstrapKubeconfig "worker-1-a1b2c"`,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: otherTokenID,
			},
		},
		{
			name:       "common name held by a ByoHost in the tenant",
			csrName:    admissionCSRName,
			username:   admissionUsername,
			commonName: admissionIdentity,
			objects: []client.Object{
				admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID),
				&infrastructurev1beta1.ByoHost{
					ObjectMeta: metav1.ObjectMeta{Name: "worker-1-a1b2c", Namespace: admissionNamespace},
					Spec:       infrastructurev1beta1.ByoHostSpec{Identity: admissionIdentity},
				},
			},
			wantDenied:  true,
			wantMessage: `common name "` + admissionIdentity + `" is already held by ByoHost "worker-1-a1b2c"`,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
			},
		},
		{
			name:       "new suffix for a host that has no ByoHost and no approved CSR",
			csrName:    admissionCSRName,
			username:   admissionUsername,
			commonName: newSuffixCN,
			objects: []client.Object{
				admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID),
				&infrastructurev1beta1.ByoHost{
					ObjectMeta: metav1.ObjectMeta{Name: "worker-1-a1b2c", Namespace: admissionNamespace},
					Spec:       infrastructurev1beta1.ByoHostSpec{Identity: admissionIdentity},
				},
			},
			wantApproved: true,
			wantStatus: infrastructurev1beta1.BootstrapKubeconfigStatus{
				TokenID: admissionTokenID,
				CSR: infrastructurev1beta1.CSRStatus{
					Approval:   infrastructurev1beta1.CSRApproved,
					Name:       admissionCSRName,
					CommonName: newSuffixCN,
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			csr := admissionCSR(t, tc.username, tc.commonName)
			csr.Name = tc.csrName
			cl := newAdmissionClient(t, &interceptor.Funcs{}, tc.objects...)

			clientSet := fake.NewSimpleClientset(csrsWithClaims(csr, tc.objects)...)

			_, conditions, err := reconcileAdmissionWith(t, clientSet, cl, tc.csrName)
			require.NoError(t, err)

			if tc.wantDenied {
				require.Len(t, conditions, 1)
				assert.Equal(t, certv1.CertificateDenied, conditions[0].Type)
				assert.Equal(t, tc.wantMessage, conditions[0].Message)
			}
			if tc.wantApproved {
				require.Len(t, conditions, 1)
				assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)
			}

			list := &infrastructurev1beta1.BootstrapKubeconfigList{}
			err = cl.List(t.Context(), list, client.MatchingFields{controllers.BootstrapKubeconfigTokenIDIndex: strings.TrimPrefix(tc.username, "system:bootstrap:")})
			require.NoError(t, err)
			require.Len(t, list.Items, 1)
			assert.Equal(t, tc.wantStatus, list.Items[0].Status)
		})
	}
}

// TestByoAdmissionReconciler_Reconcile_ConcurrentCSRs makes a second CSR claim
// the token between the first CSR's read of the BootstrapKubeconfig and its status write.
// The write must fail on the stale resource version, so the first CSR is not
// approved, and its retry is denied.
func TestByoAdmissionReconciler_Reconcile_ConcurrentCSRs(t *testing.T) {
	const rivalCSRName = "byoh-csr-worker-1-rival"

	raced := false
	funcs := interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, cl client.Client, subResourceName string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if !raced {
				raced = true
				rival := &infrastructurev1beta1.BootstrapKubeconfig{}
				err := cl.Get(ctx, client.ObjectKeyFromObject(obj), rival)
				require.NoError(t, err)
				rival.Status.CSR.Approval = infrastructurev1beta1.CSRApproved
				rival.Status.CSR.Name = rivalCSRName
				rival.Status.CSR.CommonName = admissionIdentity
				err = cl.Status().Update(ctx, rival)
				require.NoError(t, err)
			}

			return cl.SubResource(subResourceName).Update(ctx, obj, opts...)
		},
	}
	cl := newAdmissionClient(t, &funcs, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID))
	csr := admissionCSR(t, admissionUsername, admissionIdentity)
	clientSet := fake.NewSimpleClientset(csr)

	_, conditions, err := reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.Error(t, err)
	assert.True(t, apierrors.IsConflict(err))
	assert.Empty(t, conditions)

	_, conditions, err = reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.NoError(t, err)
	require.Len(t, conditions, 1)
	assert.Equal(t, certv1.CertificateDenied, conditions[0].Type)
}

// TestByoAdmissionReconciler_Reconcile_HolderListedFromAPIReader gives the
// cached client no holder of the common name and the API reader one. The
// request must be denied, so the check does not trust the cache.
func TestByoAdmissionReconciler_Reconcile_HolderListedFromAPIReader(t *testing.T) {
	testCases := []struct {
		name        string
		holder      client.Object
		wantMessage string
	}{
		{
			name:        "ByoHost that only the API server has",
			holder:      &infrastructurev1beta1.ByoHost{ObjectMeta: metav1.ObjectMeta{Name: "worker-1-a1b2c", Namespace: admissionNamespace}, Spec: infrastructurev1beta1.ByoHostSpec{Identity: admissionIdentity}},
			wantMessage: `common name "` + admissionIdentity + `" is already held by ByoHost "worker-1-a1b2c"`,
		},
		{
			name:        "claimed BootstrapKubeconfig that only the API server has",
			holder:      claimedBootstrapKubeconfig("worker-1-other", "fedcba", "byoh-csr-other", admissionIdentity),
			wantMessage: `common name "` + admissionIdentity + `" is already held by BootstrapKubeconfig "worker-1-other"`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			bkc := admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID)
			cached := newAdmissionClient(t, &interceptor.Funcs{}, bkc)
			apiReader := newAdmissionClient(t, &interceptor.Funcs{}, bkc, tc.holder)
			csr := admissionCSR(t, admissionUsername, admissionIdentity)
			clientSet := fake.NewSimpleClientset(csrsWithClaims(csr, []client.Object{tc.holder})...)
			reconciler := &controllers.ByoAdmissionReconciler{
				ClientSet:                     clientSet,
				Client:                        cached,
				APIReader:                     apiReader,
				MaxCertificateLifetimeSeconds: admissionMaxLifetime,
			}

			_, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Name: csr.Name}})
			require.NoError(t, err)

			got, err := clientSet.CertificatesV1().CertificateSigningRequests().Get(t.Context(), csr.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Len(t, got.Status.Conditions, 1)
			assert.Equal(t, certv1.CertificateDenied, got.Status.Conditions[0].Type)
			assert.Equal(t, tc.wantMessage, got.Status.Conditions[0].Message)
		})
	}
}

func TestByoAdmissionReconciler_Reconcile_HolderListFails(t *testing.T) {
	testCases := []struct {
		name string
		kind client.ObjectList
	}{
		{
			name: "BootstrapKubeconfigs of the tenant",
			kind: &infrastructurev1beta1.BootstrapKubeconfigList{},
		},
		{
			name: "ByoHosts of the tenant",
			kind: &infrastructurev1beta1.ByoHostList{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			funcs := interceptor.Funcs{
				List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					listOptions := &client.ListOptions{}
					listOptions.ApplyOptions(opts)
					isTenantList := listOptions.Namespace == admissionNamespace
					if isTenantList && reflect.TypeOf(list) == reflect.TypeOf(tc.kind) {
						return errors.New("cache not started")
					}

					return cl.List(ctx, list, opts...)
				},
			}
			cl := newAdmissionClient(t, &funcs, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID))
			csr := admissionCSR(t, admissionUsername, admissionIdentity)

			_, conditions, err := reconcileAdmissionWith(t, fake.NewSimpleClientset(csr), cl, csr.Name)
			require.Error(t, err)
			assert.Empty(t, conditions)
		})
	}
}

// TestByoAdmissionReconciler_Reconcile_ApprovalFailsAfterClaim fails the
// approval after the token was claimed. The status stays Claimed, and the retry
// approves the CSR without claiming again, then records Approved.
func TestByoAdmissionReconciler_Reconcile_ApprovalFailsAfterClaim(t *testing.T) {
	statusWrites := 0
	funcs := interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, cl client.Client, subResourceName string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			statusWrites++

			return cl.SubResource(subResourceName).Update(ctx, obj, opts...)
		},
	}
	cl := newAdmissionClient(t, &funcs, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID))
	csr := admissionCSR(t, admissionUsername, admissionIdentity)
	clientSet := fake.NewSimpleClientset(csr)
	approvalFails := true
	clientSet.PrependReactor("update", "certificatesigningrequests", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if approvalFails && action.GetSubresource() == "approval" {
			return true, nil, errors.New("api server unavailable")
		}

		return false, nil, nil
	})

	_, conditions, err := reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.Error(t, err)
	assert.Empty(t, conditions)
	assert.Equal(t, 1, statusWrites)
	assert.Equal(t, infrastructurev1beta1.CSRClaimed, bootstrapKubeconfigApproval(t, cl))

	approvalFails = false
	_, conditions, err = reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.NoError(t, err)
	require.Len(t, conditions, 1)
	assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)
	assert.Equal(t, 2, statusWrites)
	assert.Equal(t, infrastructurev1beta1.CSRApproved, bootstrapKubeconfigApproval(t, cl))
}

// bootstrapKubeconfigApproval returns the CSR approval state of the BootstrapKubeconfig the tests create.
func bootstrapKubeconfigApproval(t *testing.T, cl client.Client) infrastructurev1beta1.CSRApprovalState {
	t.Helper()

	bkc := &infrastructurev1beta1.BootstrapKubeconfig{}
	err := cl.Get(t.Context(), client.ObjectKey{Namespace: admissionNamespace, Name: "worker-1-a1b2c"}, bkc)
	require.NoError(t, err)

	return bkc.Status.CSR.Approval
}

// TestByoAdmissionReconciler_Reconcile_ApprovedStatusWriteFails fails the write
// of Approved after the CSR was approved. The retry sees the approved CSR and
// must still move the status from Claimed to Approved.
func TestByoAdmissionReconciler_Reconcile_ApprovedStatusWriteFails(t *testing.T) {
	statusWrites := 0
	funcs := interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, cl client.Client, subResourceName string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			statusWrites++
			if statusWrites == 2 {
				return errors.New("api server unavailable")
			}

			return cl.SubResource(subResourceName).Update(ctx, obj, opts...)
		},
	}
	cl := newAdmissionClient(t, &funcs, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID))
	csr := admissionCSR(t, admissionUsername, admissionIdentity)
	clientSet := fake.NewSimpleClientset(csr)

	_, conditions, err := reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.Error(t, err)
	require.Len(t, conditions, 1)
	assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)
	assert.Equal(t, infrastructurev1beta1.CSRClaimed, bootstrapKubeconfigApproval(t, cl))

	_, conditions, err = reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.NoError(t, err)
	assert.Len(t, conditions, 1)
	assert.Equal(t, infrastructurev1beta1.CSRApproved, bootstrapKubeconfigApproval(t, cl))
	assert.Equal(t, 3, statusWrites)
}

// TestByoAdmissionReconciler_Reconcile_ApprovedCSRKeepsOtherClaim reconciles an
// approved CSR that is not the one the BootstrapKubeconfig claimed. The claim must stay.
func TestByoAdmissionReconciler_Reconcile_ApprovedCSRKeepsOtherClaim(t *testing.T) {
	cl := newAdmissionClient(t, &interceptor.Funcs{}, claimedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, "byoh-csr-worker-1-first", admissionIdentity))
	csr := admissionCSR(t, admissionUsername, admissionIdentity)
	csr.Status.Conditions = []certv1.CertificateSigningRequestCondition{{
		Type:   certv1.CertificateApproved,
		Status: corev1.ConditionTrue,
	}}

	_, _, err := reconcileAdmissionWith(t, fake.NewSimpleClientset(csr), cl, csr.Name)
	require.NoError(t, err)
	assert.Equal(t, infrastructurev1beta1.CSRClaimed, bootstrapKubeconfigApproval(t, cl))
}

// TestByoAdmissionReconciler_Reconcile_ClaimOfDeletedCSR claims the token for a
// CSR, then deletes that CSR before its approval. The claim must not block the
// token or the common name, so a new CSR of the token is approved.
func TestByoAdmissionReconciler_Reconcile_ClaimOfDeletedCSR(t *testing.T) {
	const deletedCSRName = "byoh-csr-worker-1-deleted"

	cl := newAdmissionClient(t, &interceptor.Funcs{}, claimedBootstrapKubeconfig("worker-1-a1b2c", admissionTokenID, deletedCSRName, admissionIdentity))
	csr := admissionCSR(t, admissionUsername, admissionIdentity)

	_, conditions, err := reconcileAdmissionWith(t, fake.NewSimpleClientset(csr), cl, csr.Name)
	require.NoError(t, err)
	require.Len(t, conditions, 1)
	assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)

	got := &infrastructurev1beta1.BootstrapKubeconfig{}
	err = cl.Get(t.Context(), client.ObjectKey{Namespace: admissionNamespace, Name: "worker-1-a1b2c"}, got)
	require.NoError(t, err)
	assert.Equal(t, infrastructurev1beta1.CSRApproved, got.Status.CSR.Approval)
	assert.Equal(t, csr.Name, got.Status.CSR.Name)
}

func TestByoAdmissionReconciler_Reconcile_CertificateLifetime(t *testing.T) {
	approved := certv1.CertificateSigningRequestCondition{
		Type:   certv1.CertificateApproved,
		Status: corev1.ConditionTrue,
		Reason: "ApprovedByByoAdmissionController",
	}
	denied := func(message string) certv1.CertificateSigningRequestCondition {
		return certv1.CertificateSigningRequestCondition{
			Type:    certv1.CertificateDenied,
			Status:  corev1.ConditionTrue,
			Reason:  "DeniedByByoAdmissionController",
			Message: message,
		}
	}

	testCases := []struct {
		name           string
		maxLifetime    int
		expiration     *int32
		wantConditions []certv1.CertificateSigningRequestCondition
	}{
		{
			name:           "lifetime equal to the maximum",
			maxLifetime:    3600,
			expiration:     ptr.To(int32(3600)),
			wantConditions: []certv1.CertificateSigningRequestCondition{approved},
		},
		{
			name:        "lifetime one second above the maximum",
			maxLifetime: 3600,
			expiration:  ptr.To(int32(3601)),
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied("requested certificate lifetime 3601 seconds is above the maximum of 3600 seconds"),
			},
		},
		{
			name:           "lifetime below the maximum",
			maxLifetime:    3600,
			expiration:     ptr.To(int32(600)),
			wantConditions: []certv1.CertificateSigningRequestCondition{approved},
		},
		{
			name:        "no lifetime requested",
			maxLifetime: 3600,
			expiration:  nil,
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied("spec.expirationSeconds must be set to at most 3600 seconds"),
			},
		},
		{
			name:        "zero maximum denies any lifetime",
			maxLifetime: 0,
			expiration:  ptr.To(int32(1)),
			wantConditions: []certv1.CertificateSigningRequestCondition{
				denied("requested certificate lifetime 1 seconds is above the maximum of 0 seconds"),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			request := admissionCSR(t, admissionUsername, admissionIdentity)
			request.Spec.ExpirationSeconds = tc.expiration
			cl := newAdmissionClient(t, &interceptor.Funcs{}, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID))
			clientSet := fake.NewSimpleClientset(request)
			reconciler := &controllers.ByoAdmissionReconciler{
				ClientSet:                     clientSet,
				Client:                        cl,
				APIReader:                     cl,
				MaxCertificateLifetimeSeconds: tc.maxLifetime,
			}

			_, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Name: request.Name}})
			require.NoError(t, err)

			got, err := clientSet.CertificatesV1().CertificateSigningRequests().Get(t.Context(), request.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, tc.wantConditions, got.Status.Conditions)
		})
	}
}

// TestByoAdmissionReconciler_Reconcile_AgentRequestLifetime sends the CSR the
// agent creates, with the shared default lifetime, to an approver that has the
// same maximum.
func TestByoAdmissionReconciler_Reconcile_AgentRequestLifetime(t *testing.T) {
	template := admissionCSR(t, admissionUsername, admissionIdentity)
	clientSet := fake.NewSimpleClientset()
	agentLifetime := time.Duration(agentDefaultLifetimeSeconds) * time.Second

	_, _, err := certcsr.RequestCertificateWithContext(t.Context(), clientSet, template.Spec.Request, admissionCSRName,
		certv1.KubeAPIServerClientSignerName, &agentLifetime, []certv1.KeyUsage{certv1.UsageClientAuth}, nil)
	require.NoError(t, err)

	created, err := clientSet.CertificatesV1().CertificateSigningRequests().Get(t.Context(), admissionCSRName, metav1.GetOptions{})
	require.NoError(t, err)
	created.Spec.Username = admissionUsername
	created.Spec.Groups = template.Spec.Groups
	_, err = clientSet.CertificatesV1().CertificateSigningRequests().Update(t.Context(), created, metav1.UpdateOptions{})
	require.NoError(t, err)

	cl := newAdmissionClient(t, &interceptor.Funcs{}, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID))
	reconciler := &controllers.ByoAdmissionReconciler{
		ClientSet:                     clientSet,
		Client:                        cl,
		APIReader:                     cl,
		MaxCertificateLifetimeSeconds: agentDefaultLifetimeSeconds,
	}
	_, err = reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Name: admissionCSRName}})
	require.NoError(t, err)

	got, err := clientSet.CertificatesV1().CertificateSigningRequests().Get(t.Context(), admissionCSRName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, ptr.To(int32(agentDefaultLifetimeSeconds)), got.Spec.ExpirationSeconds)
	require.Len(t, got.Status.Conditions, 1)
	assert.Equal(t, certv1.CertificateApproved, got.Status.Conditions[0].Type)
}

// admissionCredentialSecret returns the credential Secret of the
// BootstrapKubeconfig named bkcName.
func admissionCredentialSecret(bkcName string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: bkcName + "-cred", Namespace: admissionNamespace},
	}
}

// credentialSecretExists reports whether the credential Secret of bkcName
// is in cl.
func credentialSecretExists(t *testing.T, cl client.Client, bkcName string) bool {
	t.Helper()

	err := cl.Get(t.Context(), client.ObjectKeyFromObject(admissionCredentialSecret(bkcName)), &corev1.Secret{})
	if apierrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)

	return true
}

func TestByoAdmissionReconciler_Reconcile_CredentialSecret(t *testing.T) {
	const bkcName = "worker-1-a1b2c"

	approved := []certv1.CertificateSigningRequestCondition{{Type: certv1.CertificateApproved, Status: corev1.ConditionTrue}}
	denied := []certv1.CertificateSigningRequestCondition{{Type: certv1.CertificateDenied, Status: corev1.ConditionTrue}}

	testCases := []struct {
		name           string
		username       string
		commonName     string
		conditions     []certv1.CertificateSigningRequestCondition
		bkc            *infrastructurev1beta1.BootstrapKubeconfig
		secretPresent  bool
		wantConditions []certv1.RequestConditionType
		wantSecret     bool
	}{
		{
			name:           "pending CSR is approved",
			username:       admissionUsername,
			commonName:     admissionIdentity,
			bkc:            admissionBootstrapKubeconfig(bkcName, admissionNamespace, admissionTokenID),
			secretPresent:  true,
			wantConditions: []certv1.RequestConditionType{certv1.CertificateApproved},
			wantSecret:     false,
		},
		{
			name:           "pending CSR is denied for a common name that is not a host identity",
			username:       admissionUsername,
			commonName:     "worker-1",
			bkc:            admissionBootstrapKubeconfig(bkcName, admissionNamespace, admissionTokenID),
			secretPresent:  true,
			wantConditions: []certv1.RequestConditionType{certv1.CertificateDenied},
			wantSecret:     true,
		},
		{
			name:           "pending CSR is denied for a token that already approved another CSR",
			username:       admissionUsername,
			commonName:     admissionIdentity,
			bkc:            approvedBootstrapKubeconfig(bkcName, admissionTokenID, "byoh-csr-other", admissionIdentity),
			secretPresent:  true,
			wantConditions: []certv1.RequestConditionType{certv1.CertificateDenied},
			wantSecret:     true,
		},
		{
			name:           "approved CSR whose Secret delete failed earlier",
			username:       admissionUsername,
			commonName:     admissionIdentity,
			conditions:     approved,
			bkc:            approvedBootstrapKubeconfig(bkcName, admissionTokenID, admissionCSRName, admissionIdentity),
			secretPresent:  true,
			wantConditions: []certv1.RequestConditionType{certv1.CertificateApproved},
			wantSecret:     false,
		},
		{
			name:           "approved CSR whose Secret is already gone",
			username:       admissionUsername,
			commonName:     admissionIdentity,
			conditions:     approved,
			bkc:            approvedBootstrapKubeconfig(bkcName, admissionTokenID, admissionCSRName, admissionIdentity),
			secretPresent:  false,
			wantConditions: []certv1.RequestConditionType{certv1.CertificateApproved},
			wantSecret:     false,
		},
		{
			name:           "approved CSR that is not the one the token claimed",
			username:       admissionUsername,
			commonName:     admissionIdentity,
			conditions:     approved,
			bkc:            approvedBootstrapKubeconfig(bkcName, admissionTokenID, "byoh-csr-other", admissionIdentity),
			secretPresent:  true,
			wantConditions: []certv1.RequestConditionType{certv1.CertificateApproved},
			wantSecret:     true,
		},
		{
			name:           "approved CSR of a requester named like the token ID but not a bootstrap user",
			username:       admissionTokenID,
			commonName:     admissionIdentity,
			conditions:     approved,
			bkc:            approvedBootstrapKubeconfig(bkcName, admissionTokenID, admissionCSRName, admissionIdentity),
			secretPresent:  true,
			wantConditions: []certv1.RequestConditionType{certv1.CertificateApproved},
			wantSecret:     true,
		},
		{
			name:           "denied CSR",
			username:       admissionUsername,
			commonName:     admissionIdentity,
			conditions:     denied,
			bkc:            approvedBootstrapKubeconfig(bkcName, admissionTokenID, admissionCSRName, admissionIdentity),
			secretPresent:  true,
			wantConditions: []certv1.RequestConditionType{certv1.CertificateDenied},
			wantSecret:     true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			objs := []client.Object{tc.bkc}
			if tc.secretPresent {
				objs = append(objs, admissionCredentialSecret(bkcName))
			}
			cl := newAdmissionClient(t, &interceptor.Funcs{}, objs...)
			csr := admissionCSR(t, tc.username, tc.commonName)
			csr.Status.Conditions = tc.conditions
			clientSet := fake.NewSimpleClientset(csr)

			_, conditions, err := reconcileAdmissionWith(t, clientSet, cl, csr.Name)
			require.NoError(t, err)

			gotTypes := make([]certv1.RequestConditionType, 0, len(conditions))
			for _, condition := range conditions {
				gotTypes = append(gotTypes, condition.Type)
			}
			assert.Equal(t, tc.wantConditions, gotTypes)
			assert.Equal(t, tc.wantSecret, credentialSecretExists(t, cl, bkcName))
		})
	}
}

// TestByoAdmissionReconciler_Reconcile_CredentialSecretApprovalFails fails the
// approval after the token was claimed. The claim alone must not delete the
// Secret, and the retry that approves the CSR must delete it.
func TestByoAdmissionReconciler_Reconcile_CredentialSecretApprovalFails(t *testing.T) {
	const bkcName = "worker-1-a1b2c"

	cl := newAdmissionClient(t, &interceptor.Funcs{},
		admissionBootstrapKubeconfig(bkcName, admissionNamespace, admissionTokenID),
		admissionCredentialSecret(bkcName))
	csr := admissionCSR(t, admissionUsername, admissionIdentity)
	clientSet := fake.NewSimpleClientset(csr)
	approvalFails := true
	clientSet.PrependReactor("update", "certificatesigningrequests", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if approvalFails && action.GetSubresource() == "approval" {
			return true, nil, errors.New("api server unavailable")
		}

		return false, nil, nil
	})

	_, conditions, err := reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.Error(t, err)
	assert.Empty(t, conditions)
	assert.True(t, credentialSecretExists(t, cl, bkcName), "claimed but not approved")

	approvalFails = false
	_, conditions, err = reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.NoError(t, err)
	require.Len(t, conditions, 1)
	assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)
	assert.False(t, credentialSecretExists(t, cl, bkcName))
}

// TestByoAdmissionReconciler_Reconcile_CredentialSecretDeleteFails fails the
// delete after the approval. The approval stays, and the retry deletes.
func TestByoAdmissionReconciler_Reconcile_CredentialSecretDeleteFails(t *testing.T) {
	const bkcName = "worker-1-a1b2c"

	deleteFails := true
	funcs := interceptor.Funcs{
		Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if deleteFails {
				return errors.New("api server unavailable")
			}

			return cl.Delete(ctx, obj, opts...)
		},
	}
	cl := newAdmissionClient(t, &funcs,
		admissionBootstrapKubeconfig(bkcName, admissionNamespace, admissionTokenID),
		admissionCredentialSecret(bkcName))
	csr := admissionCSR(t, admissionUsername, admissionIdentity)
	clientSet := fake.NewSimpleClientset(csr)

	_, conditions, err := reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.Error(t, err)
	require.Len(t, conditions, 1)
	assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)
	assert.True(t, credentialSecretExists(t, cl, bkcName))

	deleteFails = false
	_, conditions, err = reconcileAdmissionWith(t, clientSet, cl, csr.Name)
	require.NoError(t, err)
	require.Len(t, conditions, 1)
	assert.False(t, credentialSecretExists(t, cl, bkcName))
}

// wantHostRole returns the Role the approver creates for admissionIdentity.
func wantHostRole() *rbacv1.Role {
	return &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:            hostRBACName,
			Namespace:       admissionNamespace,
			Labels:          map[string]string{identity.TenantLabel: admissionNamespace},
			OwnerReferences: []metav1.OwnerReference{wantBootstrapKubeconfigOwner()},
			ResourceVersion: "1",
		},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups:     []string{"infrastructure.cluster.x-k8s.io"},
				Resources:     []string{"byohosts"},
				ResourceNames: []string{"worker-1-a1b2c"},
				Verbs:         []string{"get", "list", "watch", "update", "patch", "delete"},
			},
			{
				APIGroups:     []string{"infrastructure.cluster.x-k8s.io"},
				Resources:     []string{"byohosts/status"},
				ResourceNames: []string{"worker-1-a1b2c"},
				Verbs:         []string{"get", "patch", "update"},
			},
			{
				APIGroups: []string{"infrastructure.cluster.x-k8s.io"},
				Resources: []string{"byohosts"},
				Verbs:     []string{"create"},
			},
			{
				APIGroups: []string{""},
				Resources: []string{"events"},
				Verbs:     []string{"create", "patch"},
			},
		},
	}
}

// wantHostRoleBinding returns the RoleBinding the approver creates for
// admissionIdentity.
func wantHostRoleBinding() *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:            hostRBACName,
			Namespace:       admissionNamespace,
			Labels:          map[string]string{identity.TenantLabel: admissionNamespace},
			OwnerReferences: []metav1.OwnerReference{wantBootstrapKubeconfigOwner()},
			ResourceVersion: "1",
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:     rbacv1.UserKind,
				APIGroup: rbacv1.GroupName,
				Name:     admissionIdentity,
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     hostRBACName,
		},
	}
}

func wantBootstrapKubeconfigOwner() metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
		Kind:       "BootstrapKubeconfig",
		Name:       "worker-1-a1b2c",
	}
}

// TestByoAdmissionReconciler_Reconcile_HostRBAC checks the Role and RoleBinding
// that the approver creates for the host before it approves the request.
func TestByoAdmissionReconciler_Reconcile_HostRBAC(t *testing.T) {
	key := client.ObjectKey{Namespace: admissionNamespace, Name: hostRBACName}

	t.Run("approval creates the Role and RoleBinding", func(t *testing.T) {
		cl := newAdmissionClient(t, &interceptor.Funcs{}, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID))
		csr := admissionCSR(t, admissionUsername, admissionIdentity)

		_, conditions, err := reconcileAdmissionWith(t, fake.NewSimpleClientset(csr), cl, csr.Name)
		require.NoError(t, err)
		require.Len(t, conditions, 1)
		assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)

		role := &rbacv1.Role{}
		err = cl.Get(t.Context(), key, role)
		require.NoError(t, err)
		role.TypeMeta = metav1.TypeMeta{}
		assert.Equal(t, wantHostRole(), role)

		binding := &rbacv1.RoleBinding{}
		err = cl.Get(t.Context(), key, binding)
		require.NoError(t, err)
		binding.TypeMeta = metav1.TypeMeta{}
		assert.Equal(t, wantHostRoleBinding(), binding)
	})

	t.Run("denied request creates nothing", func(t *testing.T) {
		cl := newAdmissionClient(t, &interceptor.Funcs{}, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, "zzzzzz"))
		csr := admissionCSR(t, admissionUsername, admissionIdentity)

		_, conditions, err := reconcileAdmissionWith(t, fake.NewSimpleClientset(csr), cl, csr.Name)
		require.NoError(t, err)
		require.Len(t, conditions, 1)
		assert.Equal(t, certv1.CertificateDenied, conditions[0].Type)

		roles := &rbacv1.RoleList{}
		err = cl.List(t.Context(), roles)
		require.NoError(t, err)
		assert.Empty(t, roles.Items)

		bindings := &rbacv1.RoleBindingList{}
		err = cl.List(t.Context(), bindings)
		require.NoError(t, err)
		assert.Empty(t, bindings.Items)
	})

	failures := []struct {
		name string
		kind client.Object
	}{
		{
			name: "Role create fails",
			kind: &rbacv1.Role{},
		},
		{
			name: "RoleBinding create fails",
			kind: &rbacv1.RoleBinding{},
		},
	}
	for _, tc := range failures {
		t.Run(tc.name+" and the retry approves", func(t *testing.T) {
			createFails := true
			funcs := interceptor.Funcs{
				Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if createFails && reflect.TypeOf(obj) == reflect.TypeOf(tc.kind) {
						return errors.New("api server unavailable")
					}

					return cl.Create(ctx, obj, opts...)
				},
			}
			cl := newAdmissionClient(t, &funcs, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID))
			csr := admissionCSR(t, admissionUsername, admissionIdentity)
			clientSet := fake.NewSimpleClientset(csr)

			_, conditions, err := reconcileAdmissionWith(t, clientSet, cl, csr.Name)
			require.Error(t, err)
			assert.Empty(t, conditions)

			bkc := &infrastructurev1beta1.BootstrapKubeconfig{}
			err = cl.Get(t.Context(), client.ObjectKey{Namespace: admissionNamespace, Name: "worker-1-a1b2c"}, bkc)
			require.NoError(t, err)
			assert.Equal(t, csr.Name, bkc.Status.CSR.Name, "the claim is written before the Role")

			createFails = false
			_, conditions, err = reconcileAdmissionWith(t, clientSet, cl, csr.Name)
			require.NoError(t, err)
			require.Len(t, conditions, 1)
			assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)

			err = cl.Get(t.Context(), key, &rbacv1.Role{})
			require.NoError(t, err)
			err = cl.Get(t.Context(), key, &rbacv1.RoleBinding{})
			require.NoError(t, err)
		})
	}

	t.Run("existing Role and RoleBinding are not rewritten", func(t *testing.T) {
		existingRole := wantHostRole()
		existingRole.ResourceVersion = ""
		existingRole.Rules = append(existingRole.Rules, rbacv1.PolicyRule{
			APIGroups:     []string{""},
			Resources:     []string{"secrets"},
			ResourceNames: []string{"byoh-install-m1"},
			Verbs:         []string{"get"},
		})
		existingBinding := wantHostRoleBinding()
		existingBinding.ResourceVersion = ""

		writes := 0
		funcs := interceptor.Funcs{
			Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				writes++

				return cl.Update(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				writes++

				return cl.Patch(ctx, obj, patch, opts...)
			},
			Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				// The approval deletes the credential Secret, which is not a Role write.
				if _, isSecret := obj.(*corev1.Secret); !isSecret {
					writes++
				}
				return cl.Delete(ctx, obj, opts...)
			},
		}
		cl := newAdmissionClient(t, &funcs, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID), existingRole, existingBinding)
		csr := admissionCSR(t, admissionUsername, admissionIdentity)

		_, conditions, err := reconcileAdmissionWith(t, fake.NewSimpleClientset(csr), cl, csr.Name)
		require.NoError(t, err)
		require.Len(t, conditions, 1)
		assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)

		role := &rbacv1.Role{}
		err = cl.Get(t.Context(), key, role)
		require.NoError(t, err)
		assert.Equal(t, "999", role.ResourceVersion)
		assert.Len(t, role.Rules, 5)
		assert.Equal(t, 0, writes)
	})
}

// reissueByoHost returns a ByoHost that holds the identity.
func reissueByoHost(name, hostIdentity string) *infrastructurev1beta1.ByoHost {
	host := hostRBACByoHost(name)
	host.Spec.Identity = hostIdentity

	return host
}

// reissueBootstrapKubeconfig returns a BootstrapKubeconfig of admissionHostName
// that sets reissueIdentity.
func reissueBootstrapKubeconfig(reissueIdentity string) *infrastructurev1beta1.BootstrapKubeconfig {
	bkc := admissionBootstrapKubeconfig("worker-1-reissue", admissionNamespace, admissionTokenID)
	bkc.Spec.ReissueIdentity = reissueIdentity

	return bkc
}

func TestByoAdmissionReconciler_Reconcile_Reissue(t *testing.T) {
	const otherIdentity = "byoh:host:tenant-a:worker-1-xyz99"

	testCases := []struct {
		name         string
		objects      []client.Object
		wantApproved bool
		wantMessage  string
	}{
		{
			name: "reissue of the identity of exactly one ByoHost",
			objects: []client.Object{
				reissueBootstrapKubeconfig(admissionIdentity),
				reissueByoHost("worker-1-a1b2c", admissionIdentity),
			},
			wantApproved: true,
		},
		{
			name: "reissue while another approved BootstrapKubeconfig holds the identity",
			objects: []client.Object{
				reissueBootstrapKubeconfig(admissionIdentity),
				reissueByoHost("worker-1-a1b2c", admissionIdentity),
				approvedBootstrapKubeconfig("worker-1-first", "fedcba", "byoh-csr-first", admissionIdentity),
			},
			wantMessage: `common name "byoh:host:tenant-a:worker-1-a1b2c" is already held by BootstrapKubeconfig "worker-1-first"`,
		},
		{
			name: "reissue when no ByoHost holds the identity",
			objects: []client.Object{
				reissueBootstrapKubeconfig(admissionIdentity),
			},
			wantMessage: `reissue of common name "byoh:host:tenant-a:worker-1-a1b2c" needs exactly one ByoHost that holds it, found 0: []`,
		},
		{
			name: "reissue when two ByoHosts hold the identity",
			objects: []client.Object{
				reissueBootstrapKubeconfig(admissionIdentity),
				reissueByoHost("worker-1-a1b2c", admissionIdentity),
				reissueByoHost("worker-1-copy", admissionIdentity),
			},
			wantMessage: `reissue of common name "byoh:host:tenant-a:worker-1-a1b2c" needs exactly one ByoHost that holds it, found 2: [worker-1-a1b2c worker-1-copy]`,
		},
		{
			name: "identity held by a ByoHost without reissue identity",
			objects: []client.Object{
				admissionBootstrapKubeconfig("worker-1-reissue", admissionNamespace, admissionTokenID),
				reissueByoHost("worker-1-a1b2c", admissionIdentity),
			},
			wantMessage: `common name "byoh:host:tenant-a:worker-1-a1b2c" is already held by ByoHost "worker-1-a1b2c"`,
		},
		{
			name: "identity held by a ByoHost while the reissue identity is another one",
			objects: []client.Object{
				reissueBootstrapKubeconfig(otherIdentity),
				reissueByoHost("worker-1-a1b2c", admissionIdentity),
			},
			wantMessage: `common name "byoh:host:tenant-a:worker-1-a1b2c" is already held by ByoHost "worker-1-a1b2c"`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			csr := admissionCSR(t, admissionUsername, admissionIdentity)

			_, conditions, err := reconcileAdmission(t, csr, tc.objects, false)

			require.NoError(t, err)
			require.Len(t, conditions, 1)
			if tc.wantApproved {
				assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)
				return
			}
			assert.Equal(t, certv1.CertificateDenied, conditions[0].Type)
			assert.Equal(t, tc.wantMessage, conditions[0].Message)
		})
	}
}

func TestAdmissionHostRBAC_ReissueKeepsRoleAfterBootstrapKubeconfigDelete(t *testing.T) {
	const byoHostName = "worker-1-a1b2c"

	bkc := reissueBootstrapKubeconfig(admissionIdentity)
	byoHost := reissueByoHost(byoHostName, admissionIdentity)
	cl := newAdmissionClient(t, &interceptor.Funcs{}, bkc, byoHost)
	csr := admissionCSR(t, admissionUsername, admissionIdentity)

	_, conditions, err := reconcileAdmissionWith(t, fake.NewSimpleClientset(csr), cl, csr.Name)
	require.NoError(t, err)
	require.Len(t, conditions, 1)
	assert.Equal(t, certv1.CertificateApproved, conditions[0].Type)

	wantOwners := []metav1.OwnerReference{
		{
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
			Kind:       "ByoHost",
			Name:       byoHostName,
			UID:        byoHost.UID,
		},
	}
	key := client.ObjectKey{Namespace: admissionNamespace, Name: hostRBACName}
	role := &rbacv1.Role{}
	err = cl.Get(t.Context(), key, role)
	require.NoError(t, err)
	assert.Equal(t, wantOwners, role.OwnerReferences, "no BootstrapKubeconfig owner, so deleting the BootstrapKubeconfig cannot delete the Role")
	binding := &rbacv1.RoleBinding{}
	err = cl.Get(t.Context(), key, binding)
	require.NoError(t, err)
	assert.Equal(t, wantOwners, binding.OwnerReferences)

	err = cl.Delete(t.Context(), bkc)
	require.NoError(t, err)

	reconciler := &controllers.HostRBACReconciler{Client: cl, APIReader: cl}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: admissionNamespace, Name: byoHostName}}
	_, err = reconciler.Reconcile(t.Context(), req)
	require.NoError(t, err)

	kept := &rbacv1.Role{}
	err = cl.Get(t.Context(), key, kept)
	require.NoError(t, err)
	assert.Equal(t, wantOwners, kept.OwnerReferences)
	err = cl.Get(t.Context(), key, &rbacv1.RoleBinding{})
	require.NoError(t, err)
}

func TestAdmissionHostRBAC_ByoHostLookupFails(t *testing.T) {
	funcs := interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, isHost := obj.(*infrastructurev1beta1.ByoHost); isHost {
				return errors.New("api server unavailable")
			}

			return cl.Get(ctx, key, obj, opts...)
		},
	}
	cl := newAdmissionClient(t, &funcs, admissionBootstrapKubeconfig("worker-1-a1b2c", admissionNamespace, admissionTokenID))
	csr := admissionCSR(t, admissionUsername, admissionIdentity)

	_, conditions, err := reconcileAdmissionWith(t, fake.NewSimpleClientset(csr), cl, csr.Name)

	require.Error(t, err)
	assert.Empty(t, conditions, "no approval without the Role")
}

func TestHostScopedRBAC(t *testing.T) {
	testCases := []struct {
		name     string
		host     identity.HostIdentity
		wantName string
		wantHost string
	}{
		{
			name: "host in tenant-a",
			host: identity.HostIdentity{
				TenantNamespace:    "tenant-a",
				NormalizedHostName: "h1",
				Suffix:             "abc12",
			},
			wantName: "byoh-host-h1-abc12",
			wantHost: "h1-abc12",
		},
		{
			name: "host in tenant-b",
			host: identity.HostIdentity{
				TenantNamespace:    "tenant-b",
				NormalizedHostName: "worker-1",
				Suffix:             "a1b2c",
			},
			wantName: "byoh-host-worker-1-a1b2c",
			wantHost: "worker-1-a1b2c",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			role, _ := controllers.HostScopedRBAC(tc.host)

			assert.Equal(t, tc.wantName, role.Name)
			assert.Equal(t, tc.host.TenantNamespace, role.Namespace)

			wantRules := []rbacv1.PolicyRule{
				{
					APIGroups:     []string{"infrastructure.cluster.x-k8s.io"},
					Resources:     []string{"byohosts"},
					ResourceNames: []string{tc.wantHost},
					Verbs:         []string{"get", "list", "watch", "update", "patch", "delete"},
				},
				{
					APIGroups:     []string{"infrastructure.cluster.x-k8s.io"},
					Resources:     []string{"byohosts/status"},
					ResourceNames: []string{tc.wantHost},
					Verbs:         []string{"get", "patch", "update"},
				},
				{
					APIGroups: []string{"infrastructure.cluster.x-k8s.io"},
					Resources: []string{"byohosts"},
					Verbs:     []string{"create"},
				},
				{
					APIGroups: []string{""},
					Resources: []string{"events"},
					Verbs:     []string{"create", "patch"},
				},
			}
			assert.Equal(t, wantRules, role.Rules)
		})
	}
}
