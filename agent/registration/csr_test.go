// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: nolintlint,testpackage
package registration

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
	restclient "k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/keyutil"

	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
)

const (
	testTenantNamespace    = "example-tenant"
	testNormalizedHostName = "example-worker-1"
	testTokenID            = "abcdef"
	testToken              = testTokenID + ".0123456789abcdef"
	createdCSRUID          = "created-uid"
	existingCSRUID         = "existing-uid"
	oldCSRName             = "byoh-csr-" + testTenantNamespace + "-" + testNormalizedHostName + "-old00"
)

var (
	// oldHostIdentity is the identity of the onboarding that the seeded state
	// files belong to.
	oldHostIdentity = identity.HostIdentity{
		TenantNamespace:    testTenantNamespace,
		NormalizedHostName: testNormalizedHostName,
		Suffix:             "old00",
	}
	oldIdentity = oldHostIdentity.String()
)

// newTestByohCSR returns a ByohCSR that keeps its state in dir and talks to a
// fake clientset holding objects. Every CSR the fake creates gets createdCSRUID.
func newTestByohCSR(t *testing.T, dir string, objects ...runtime.Object) (*ByohCSR, *fake.Clientset) {
	t.Helper()

	client := fake.NewClientset(objects...)
	client.PrependReactor("create", "certificatesigningrequests", func(action clienttesting.Action) (bool, runtime.Object, error) {
		created, ok := action.(clienttesting.CreateAction).GetObject().(*certv1.CertificateSigningRequest)
		require.True(t, ok)
		created.UID = createdCSRUID
		// Not handled, so the fake tracker stores the object with its UID.
		return false, created, nil
	})

	return &ByohCSR{
		bootstrapClientConfig: &restclient.Config{BearerToken: testToken},
		bootstrapClient:       client,
		configPath:            filepath.Join(dir, "config"),
		logger:                logr.Discard(),
		expiryDuration:        time.Hour,
	}, client
}

func readState(t *testing.T, dir string) *State {
	t.Helper()

	got, err := loadState(dir)
	require.NoError(t, err)
	return got
}

func TestBootstrapTokenID(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		token   string
		want    string
		wantErr bool
	}{
		{
			name:  "valid bootstrap token returns only the id",
			token: testToken,
			want:  testTokenID,
		},
		{
			name:    "no bearer token",
			token:   "",
			wantErr: true,
		},
		{
			name:    "bearer token that is not a bootstrap token",
			token:   "not-a-bootstrap-token",
			wantErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := bootstrapTokenID(&restclient.Config{BearerToken: tc.token})

			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestNewCSRName(t *testing.T) {
	t.Parallel()

	longHostName := strings.Repeat("a", 63)
	wantPrefix := "byoh-csr-" + testTenantNamespace + "-" + testNormalizedHostName + "-"

	first := newCSRName(testTenantNamespace, testNormalizedHostName)
	second := newCSRName(testTenantNamespace, testNormalizedHostName)
	assert.NotEqual(t, first, second, "every CSR gets a new random part")
	assert.True(t, strings.HasPrefix(first, wantPrefix), first)
	assert.Len(t, strings.TrimPrefix(first, wantPrefix), csrNameSuffixLength)

	longName := newCSRName(testTenantNamespace, longHostName)
	assert.True(t, strings.HasPrefix(longName, "byoh-csr-"+testTenantNamespace+"-"+longHostName+"-"), longName)
	assert.Empty(t, validation.IsDNS1123Subdomain(longName))
}

func TestNewIdentity(t *testing.T) {
	t.Parallel()

	got := newIdentity(testTenantNamespace, testNormalizedHostName)

	parsed, err := identity.Parse(got)
	require.NoError(t, err)
	want := identity.HostIdentity{
		TenantNamespace:    testTenantNamespace,
		NormalizedHostName: testNormalizedHostName,
		Suffix:             parsed.Suffix,
	}
	assert.Equal(t, want, parsed)
	assert.Len(t, parsed.Suffix, identity.SuffixLength)
	assert.Regexp(t, "^[bcdfghjklmnpqrstvwxz2456789]{5}$", parsed.Suffix)

	assert.NotEqual(t, got, newIdentity(testTenantNamespace, testNormalizedHostName), "every onboarding gets a new suffix")
}

func TestByohCSR_BootstrapKubeconfig_InvalidArguments(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name               string
		tenantNamespace    string
		normalizedHostName string
		token              string
		wantError          string
	}{
		{
			name:               "empty host name",
			tenantNamespace:    testTenantNamespace,
			normalizedHostName: "",
			token:              testToken,
			wantError:          "hostname is not valid",
		},
		{
			name:               "empty tenant",
			tenantNamespace:    "",
			normalizedHostName: testNormalizedHostName,
			token:              testToken,
			wantError:          "tenant is not valid",
		},
		{
			name:               "bootstrap kubeconfig without bearer token",
			tenantNamespace:    testTenantNamespace,
			normalizedHostName: testNormalizedHostName,
			token:              "",
			wantError:          "bootstrap kubeconfig has no bearer token",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bcsr, _ := newTestByohCSR(t, t.TempDir())
			bcsr.bootstrapClientConfig = &restclient.Config{BearerToken: tc.token}

			err := bcsr.BootstrapKubeconfig(t.Context(), tc.tenantNamespace, tc.normalizedHostName, "")

			assert.EqualError(t, err, tc.wantError)
		})
	}
}

func TestByohCSR_LoadOrCreateState(t *testing.T) {
	t.Parallel()

	const oldKey = "old-key"
	oldState := func(tokenID string) *State {
		return &State{
			Phase:            PhasePending,
			BootstrapTokenID: tokenID,
			Identity:         oldIdentity,
			CSRName:          oldCSRName,
			CSRUID:           existingCSRUID,
		}
	}

	testCases := []struct {
		name string
		// seed writes the files that an earlier run left behind.
		seed        func(t *testing.T, dir string)
		wantResumed bool
	}{
		{
			name:        "no state file starts fresh",
			seed:        func(_ *testing.T, _ string) {},
			wantResumed: false,
		},
		{
			name: "invalid JSON starts fresh",
			seed: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(dir, StateFileName), []byte("{"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, PrivateKeyFileName), []byte(oldKey), 0o600))
			},
			wantResumed: false,
		},
		{
			name: "unknown phase starts fresh",
			seed: func(t *testing.T, dir string) {
				t.Helper()
				contents := `{"phase":"done","bootstrapTokenID":"` + testTokenID + `","identity":"` + oldIdentity + `"}`
				require.NoError(t, os.WriteFile(filepath.Join(dir, StateFileName), []byte(contents), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, PrivateKeyFileName), []byte(oldKey), 0o600))
			},
			wantResumed: false,
		},
		{
			name: "different bootstrap token id starts fresh",
			seed: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, oldState("uvwxyz").save(dir))
				require.NoError(t, os.WriteFile(filepath.Join(dir, PrivateKeyFileName), []byte(oldKey), 0o600))
			},
			wantResumed: false,
		},
		{
			name: "same token id but a different tenant starts fresh",
			seed: func(t *testing.T, dir string) {
				t.Helper()
				other := oldState(testTokenID)
				otherIdentity := oldHostIdentity
				otherIdentity.TenantNamespace = "other-tenant"
				other.Identity = otherIdentity.String()
				require.NoError(t, other.save(dir))
				require.NoError(t, os.WriteFile(filepath.Join(dir, PrivateKeyFileName), []byte(oldKey), 0o600))
			},
			wantResumed: false,
		},
		{
			name: "same token id but a different host name starts fresh",
			seed: func(t *testing.T, dir string) {
				t.Helper()
				other := oldState(testTokenID)
				otherIdentity := oldHostIdentity
				otherIdentity.NormalizedHostName = "other-host"
				other.Identity = otherIdentity.String()
				require.NoError(t, other.save(dir))
				require.NoError(t, os.WriteFile(filepath.Join(dir, PrivateKeyFileName), []byte(oldKey), 0o600))
			},
			wantResumed: false,
		},
		{
			name: "same token id but missing key starts fresh",
			seed: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, oldState(testTokenID).save(dir))
			},
			wantResumed: false,
		},
		{
			name: "same token id resumes and deletes nothing",
			seed: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, oldState(testTokenID).save(dir))
				require.NoError(t, os.WriteFile(filepath.Join(dir, PrivateKeyFileName), []byte(oldKey), 0o600))
			},
			wantResumed: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			tc.seed(t, dir)
			bcsr, _ := newTestByohCSR(t, dir)

			st, keyData, resumed, err := bcsr.loadOrCreateState(dir, testTenantNamespace, testNormalizedHostName, testTokenID, "")
			require.NoError(t, err)
			assert.Equal(t, tc.wantResumed, resumed)
			assert.Equal(t, testTokenID, st.BootstrapTokenID)

			saved := readState(t, dir)
			assert.Equal(t, st, saved)

			keyOnDisk, err := os.ReadFile(filepath.Join(dir, PrivateKeyFileName))
			require.NoError(t, err)
			assert.Equal(t, keyOnDisk, keyData)

			keyInfo, err := os.Stat(filepath.Join(dir, PrivateKeyFileName))
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), keyInfo.Mode().Perm())
			stateInfo, err := os.Stat(filepath.Join(dir, StateFileName))
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), stateInfo.Mode().Perm())

			if tc.wantResumed {
				assert.Equal(t, oldState(testTokenID), st)
				assert.Equal(t, []byte(oldKey), keyData)
				return
			}

			// A fresh start gets a new identity, a new CSR name, no CSR UID and a
			// key that can be parsed.
			assert.Equal(t, PhasePending, st.Phase)
			assert.NotEqual(t, oldState(testTokenID).Identity, st.Identity)
			assert.NotEqual(t, oldState(testTokenID).CSRName, st.CSRName)
			assert.Empty(t, st.CSRUID)
			_, err = keyutil.ParsePrivateKeyPEM(keyData)
			assert.NoError(t, err)

			parsed, err := identity.Parse(st.Identity)
			require.NoError(t, err)
			want := identity.HostIdentity{
				TenantNamespace:    testTenantNamespace,
				NormalizedHostName: testNormalizedHostName,
				Suffix:             parsed.Suffix,
			}
			assert.Equal(t, want, parsed)
		})
	}
}

func TestByohCSR_EnsureCSR_Fresh(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	bcsr, client := newTestByohCSR(t, dir)

	st, keyData, resumed, err := bcsr.loadOrCreateState(dir, testTenantNamespace, testNormalizedHostName, testTokenID, "")
	require.NoError(t, err)
	require.False(t, resumed)
	privateKey, err := keyutil.ParsePrivateKeyPEM(keyData)
	require.NoError(t, err)

	name, uid, err := bcsr.ensureCSR(t.Context(), dir, st, testTenantNamespace, testNormalizedHostName, privateKey, resumed, false)
	require.NoError(t, err)

	assert.Equal(t, st.CSRName, name)
	assert.Equal(t, createdCSRUID, string(uid))
	saved := readState(t, dir)
	assert.Equal(t, name, saved.CSRName)
	assert.Equal(t, createdCSRUID, saved.CSRUID)

	created, err := client.CertificatesV1().CertificateSigningRequests().Get(t.Context(), name, metav1.GetOptions{})
	require.NoError(t, err)
	block, _ := pem.Decode(created.Spec.Request)
	require.NotNil(t, block)
	request, err := x509.ParseCertificateRequest(block.Bytes)
	require.NoError(t, err)
	assert.Equal(t, st.Identity, request.Subject.CommonName)
	assert.Equal(t, []string{"byoh:hosts", "byoh:hosts:example-tenant"}, request.Subject.Organization)
}

func TestByohCSR_EnsureCSR_Resume(t *testing.T) {
	t.Parallel()

	approved := certv1.CertificateSigningRequestCondition{Type: certv1.CertificateApproved, Status: corev1.ConditionTrue}
	denied := certv1.CertificateSigningRequestCondition{Type: certv1.CertificateDenied, Status: corev1.ConditionTrue}
	failed := certv1.CertificateSigningRequestCondition{Type: certv1.CertificateFailed, Status: corev1.ConditionTrue}

	testCases := []struct {
		name string
		// existing is the CSR the state names; nil means it does not exist.
		existing *certv1.CertificateSigningRequest
		// stateUID is the CSR UID recorded in the state.
		stateUID  string
		wantReuse bool
	}{
		{
			name: "issued CSR is reused",
			existing: &certv1.CertificateSigningRequest{
				Status: certv1.CertificateSigningRequestStatus{
					Conditions:  []certv1.CertificateSigningRequestCondition{approved},
					Certificate: []byte("certificate"),
				},
			},
			stateUID:  existingCSRUID,
			wantReuse: true,
		},
		{
			name:      "pending CSR is reused",
			existing:  &certv1.CertificateSigningRequest{},
			stateUID:  existingCSRUID,
			wantReuse: true,
		},
		{
			name:      "CSR created but UID not yet recorded is reused",
			existing:  &certv1.CertificateSigningRequest{},
			stateUID:  "",
			wantReuse: true,
		},
		{
			name:      "CSR not found gets a new CSR",
			existing:  nil,
			stateUID:  existingCSRUID,
			wantReuse: false,
		},
		{
			name: "denied CSR gets a new CSR",
			existing: &certv1.CertificateSigningRequest{
				Status: certv1.CertificateSigningRequestStatus{
					Conditions: []certv1.CertificateSigningRequestCondition{denied},
				},
			},
			stateUID:  existingCSRUID,
			wantReuse: false,
		},
		{
			name: "failed CSR gets a new CSR",
			existing: &certv1.CertificateSigningRequest{
				Status: certv1.CertificateSigningRequestStatus{
					Conditions: []certv1.CertificateSigningRequestCondition{failed},
				},
			},
			stateUID:  existingCSRUID,
			wantReuse: false,
		},
		{
			name:      "CSR with a different UID gets a new CSR",
			existing:  &certv1.CertificateSigningRequest{},
			stateUID:  "some-other-uid",
			wantReuse: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			var objects []runtime.Object
			if tc.existing != nil {
				tc.existing.Name = oldCSRName
				tc.existing.UID = existingCSRUID
				objects = append(objects, tc.existing)
			}
			bcsr, client := newTestByohCSR(t, dir, objects...)

			seeded := &State{
				Phase:            PhasePending,
				BootstrapTokenID: testTokenID,
				Identity:         oldIdentity,
				CSRName:          oldCSRName,
				CSRUID:           tc.stateUID,
			}
			require.NoError(t, seeded.save(dir))
			keyData, _, err := keyutil.LoadOrGenerateKeyFile(filepath.Join(dir, PrivateKeyFileName))
			require.NoError(t, err)
			privateKey, err := keyutil.ParsePrivateKeyPEM(keyData)
			require.NoError(t, err)

			st, keyOnResume, resumed, err := bcsr.loadOrCreateState(dir, testTenantNamespace, testNormalizedHostName, testTokenID, "")
			require.NoError(t, err)
			require.True(t, resumed)
			assert.Equal(t, keyData, keyOnResume)

			name, uid, err := bcsr.ensureCSR(t.Context(), dir, st, testTenantNamespace, testNormalizedHostName, privateKey, resumed, false)
			require.NoError(t, err)

			list, err := client.CertificatesV1().CertificateSigningRequests().List(t.Context(), metav1.ListOptions{})
			require.NoError(t, err)
			saved := readState(t, dir)

			// The identity and the key are kept either way.
			assert.Equal(t, seeded.Identity, saved.Identity)
			assert.Equal(t, name, saved.CSRName)
			assert.Equal(t, string(uid), saved.CSRUID)

			if tc.wantReuse {
				assert.Equal(t, oldCSRName, name)
				assert.Equal(t, existingCSRUID, string(uid))
				assert.Len(t, list.Items, 1)
				return
			}

			assert.NotEqual(t, oldCSRName, name)
			assert.True(t, strings.HasPrefix(name, "byoh-csr-"+testTenantNamespace+"-"+testNormalizedHostName+"-"), name)
			assert.Equal(t, createdCSRUID, string(uid))
			created, err := client.CertificatesV1().CertificateSigningRequests().Get(t.Context(), name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, createdCSRUID, string(created.UID))
		})
	}
}

func TestByohCSR_NewOnboardingGetsNewIdentity(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first, _ := newTestByohCSR(t, dir)
	firstState, _, _, err := first.loadOrCreateState(dir, testTenantNamespace, testNormalizedHostName, testTokenID, "")
	require.NoError(t, err)

	// The same host onboards again with a new bootstrap token.
	secondState, _, resumed, err := first.loadOrCreateState(dir, testTenantNamespace, testNormalizedHostName, "uvwxyz", "")
	require.NoError(t, err)

	assert.False(t, resumed)
	assert.NotEqual(t, firstState.Identity, secondState.Identity)
	assert.NotEqual(t, firstState.CSRName, secondState.CSRName)
	assert.Equal(t, "uvwxyz", readState(t, dir).BootstrapTokenID)
}

func TestByohCSR_LoadOrCreateState_ExistingIdentity(t *testing.T) {
	t.Parallel()

	existing := identity.HostIdentity{
		TenantNamespace:    testTenantNamespace,
		NormalizedHostName: testNormalizedHostName,
		Suffix:             "kept2",
	}.String()

	t.Run("fresh state uses the existing identity", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		bcsr, _ := newTestByohCSR(t, dir)

		st, _, resumed, err := bcsr.loadOrCreateState(dir, testTenantNamespace, testNormalizedHostName, testTokenID, existing)
		require.NoError(t, err)

		assert.False(t, resumed)
		assert.Equal(t, existing, st.Identity)
		assert.Equal(t, existing, readState(t, dir).Identity)
	})

	t.Run("resumed state keeps its own identity", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		bcsr, _ := newTestByohCSR(t, dir)
		seeded := &State{Phase: PhasePending, BootstrapTokenID: testTokenID, Identity: oldIdentity, CSRName: oldCSRName}
		require.NoError(t, seeded.save(dir))
		require.NoError(t, os.WriteFile(filepath.Join(dir, PrivateKeyFileName), []byte("old-key"), 0o600))

		st, _, resumed, err := bcsr.loadOrCreateState(dir, testTenantNamespace, testNormalizedHostName, testTokenID, existing)
		require.NoError(t, err)

		assert.True(t, resumed)
		assert.Equal(t, oldIdentity, st.Identity)
	})
}

func TestByohCSR_ReusableCSR_NoCSRName(t *testing.T) {
	t.Parallel()

	bcsr, client := newTestByohCSR(t, t.TempDir())

	uid, reusable, err := bcsr.reusableCSR(t.Context(), &State{Identity: oldIdentity})
	require.NoError(t, err)

	assert.False(t, reusable)
	assert.Empty(t, uid)
	assert.Empty(t, client.Actions(), "a state without a CSR name makes no API call")
}

func TestByohCSR_EnsureCSR_RenewsAfterIssued(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// The old CSR still exists and looks reusable, so only the issued phase
	// makes the agent skip it.
	oldCSR := &certv1.CertificateSigningRequest{
		ObjectMeta: metav1.ObjectMeta{Name: oldCSRName, UID: existingCSRUID},
	}
	bcsr, client := newTestByohCSR(t, dir, oldCSR)

	seeded := &State{
		Phase:            PhaseIssued,
		BootstrapTokenID: testTokenID,
		Identity:         oldIdentity,
		CSRName:          oldCSRName,
		CSRUID:           existingCSRUID,
	}
	require.NoError(t, seeded.save(dir))
	keyData, _, err := keyutil.LoadOrGenerateKeyFile(filepath.Join(dir, PrivateKeyFileName))
	require.NoError(t, err)
	privateKey, err := keyutil.ParsePrivateKeyPEM(keyData)
	require.NoError(t, err)

	st, _, resumed, err := bcsr.loadOrCreateState(dir, testTenantNamespace, testNormalizedHostName, testTokenID, "")
	require.NoError(t, err)
	require.True(t, resumed)
	require.Equal(t, PhaseIssued, st.Phase)

	name, uid, err := bcsr.ensureCSR(t.Context(), dir, st, testTenantNamespace, testNormalizedHostName, privateKey, resumed, false)
	require.NoError(t, err)

	assert.NotEqual(t, oldCSRName, name)
	assert.True(t, strings.HasPrefix(name, "byoh-csr-"+testTenantNamespace+"-"+testNormalizedHostName+"-"), name)
	assert.Equal(t, createdCSRUID, string(uid))

	saved := readState(t, dir)
	assert.Equal(t, PhasePending, saved.Phase)
	assert.Equal(t, name, saved.CSRName)
	assert.Equal(t, createdCSRUID, saved.CSRUID)
	assert.Equal(t, oldIdentity, saved.Identity)

	list, err := client.CertificatesV1().CertificateSigningRequests().List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)
	assert.Len(t, list.Items, 2, "the old CSR is left alone and a new one is created")
}

func TestByohCSR_EnsureCSR_Renewal(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		phase     Phase
		renewal   bool
		wantReuse bool
	}{
		{
			name:      "renewal with a pending state gets a new CSR",
			phase:     PhasePending,
			renewal:   true,
			wantReuse: false,
		},
		{
			name:      "first onboarding with a pending state reuses the CSR",
			phase:     PhasePending,
			renewal:   false,
			wantReuse: true,
		},
		{
			name:      "renewal with an issued state gets a new CSR",
			phase:     PhaseIssued,
			renewal:   true,
			wantReuse: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			// The old CSR exists and looks reusable, so only the renewal or the
			// issued phase makes the agent skip it.
			oldCSR := &certv1.CertificateSigningRequest{
				ObjectMeta: metav1.ObjectMeta{Name: oldCSRName, UID: existingCSRUID},
			}
			bcsr, client := newTestByohCSR(t, dir, oldCSR)

			seeded := &State{
				Phase:            tc.phase,
				BootstrapTokenID: testTokenID,
				Identity:         oldIdentity,
				CSRName:          oldCSRName,
				CSRUID:           existingCSRUID,
			}
			require.NoError(t, seeded.save(dir))
			keyData, _, err := keyutil.LoadOrGenerateKeyFile(filepath.Join(dir, PrivateKeyFileName))
			require.NoError(t, err)
			privateKey, err := keyutil.ParsePrivateKeyPEM(keyData)
			require.NoError(t, err)

			st, _, resumed, err := bcsr.loadOrCreateState(dir, testTenantNamespace, testNormalizedHostName, testTokenID, "")
			require.NoError(t, err)
			require.True(t, resumed)

			name, uid, err := bcsr.ensureCSR(t.Context(), dir, st, testTenantNamespace, testNormalizedHostName, privateKey, resumed, tc.renewal)
			require.NoError(t, err)

			saved := readState(t, dir)
			list, err := client.CertificatesV1().CertificateSigningRequests().List(t.Context(), metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, oldIdentity, saved.Identity)
			assert.Equal(t, name, saved.CSRName)
			assert.Equal(t, string(uid), saved.CSRUID)
			assert.Equal(t, PhasePending, saved.Phase)

			if tc.wantReuse {
				assert.Equal(t, oldCSRName, name)
				assert.Equal(t, existingCSRUID, string(uid))
				assert.Len(t, list.Items, 1)
				return
			}

			assert.NotEqual(t, oldCSRName, name)
			assert.True(t, strings.HasPrefix(name, "byoh-csr-"+testTenantNamespace+"-"+testNormalizedHostName+"-"), name)
			assert.Equal(t, createdCSRUID, string(uid))
			assert.Len(t, list.Items, 2, "the old CSR is left alone and a new one is created")
		})
	}
}

func TestWriteKubeconfigFromBootstrapping_TLSServerName(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		serverName string
	}{
		{name: "server name of the bootstrap kubeconfig is kept", serverName: "kubernetes.default"},
		{name: "empty server name stays empty", serverName: ""},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			bootstrapPath := filepath.Join(dir, "bootstrap-config")
			bootstrapKubeconfig := clientcmdapi.Config{
				Clusters: map[string]*clientcmdapi.Cluster{kubeconfigClusterName: {
					Server:                   "https://byoh.k8s.example.com:443",
					TLSServerName:            tc.serverName,
					CertificateAuthorityData: []byte("ca-data"),
				}},
				AuthInfos: map[string]*clientcmdapi.AuthInfo{kubeconfigAuthName: {Token: testToken}},
				Contexts: map[string]*clientcmdapi.Context{kubeconfigContextName: {
					Cluster:  kubeconfigClusterName,
					AuthInfo: kubeconfigAuthName,
				}},
				CurrentContext: kubeconfigContextName,
			}
			err := clientcmd.WriteToFile(bootstrapKubeconfig, bootstrapPath)
			require.NoError(t, err)
			bootstrapConfig, err := LoadRESTClientConfig(bootstrapPath)
			require.NoError(t, err)

			path := filepath.Join(dir, "config")
			err = writeKubeconfigFromBootstrapping(bootstrapConfig, path, []byte("cert-data"), []byte("key-data"))
			require.NoError(t, err)

			written, err := clientcmd.LoadFromFile(path)
			require.NoError(t, err)
			cluster := written.Clusters[kubeconfigClusterName]
			require.NotNil(t, cluster)
			assert.Equal(t, tc.serverName, cluster.TLSServerName)
		})
	}
}

func TestByohCSR_BootstrapKubeconfig_ResumesInterruptedOnboarding(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	certificate := []byte("issued-certificate")
	issued := &certv1.CertificateSigningRequest{
		ObjectMeta: metav1.ObjectMeta{
			Name: oldCSRName,
			UID:  existingCSRUID,
		},
		Status: certv1.CertificateSigningRequestStatus{
			Conditions: []certv1.CertificateSigningRequestCondition{
				{
					Type:   certv1.CertificateApproved,
					Status: corev1.ConditionTrue,
				},
			},
			Certificate: certificate,
		},
	}
	bcsr, client := newTestByohCSR(t, dir, issued)

	// The agent was interrupted after it created its CSR and before it wrote the kubeconfig.
	keyData, _, err := keyutil.LoadOrGenerateKeyFile(filepath.Join(dir, PrivateKeyFileName))
	require.NoError(t, err)
	seeded := &State{
		Phase:            PhasePending,
		BootstrapTokenID: testTokenID,
		Identity:         oldIdentity,
		CSRName:          oldCSRName,
		CSRUID:           existingCSRUID,
	}
	require.NoError(t, seeded.save(dir))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err = bcsr.BootstrapKubeconfig(ctx, testTenantNamespace, testNormalizedHostName, "")
	require.NoError(t, err)

	// The same CSR is waited on, so no second request is filed and the identity is kept.
	list, err := client.CertificatesV1().CertificateSigningRequests().List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	assert.Equal(t, oldCSRName, list.Items[0].Name)
	wantState := *seeded
	wantState.Phase = PhaseIssued
	assert.Equal(t, &wantState, readState(t, dir))

	written, err := clientcmd.LoadFromFile(filepath.Join(dir, "config"))
	require.NoError(t, err)
	authInfo := written.AuthInfos[kubeconfigAuthName]
	require.NotNil(t, authInfo)
	assert.Equal(t, certificate, authInfo.ClientCertificateData)
	assert.Equal(t, keyData, authInfo.ClientKeyData)
}
