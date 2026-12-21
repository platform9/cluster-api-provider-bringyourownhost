// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: nolintlint,testpackage
package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/registration"
	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/hostname"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/identity"
)

// certificatePEMBlockType is the PEM block type certRotation insists on.
const certificatePEMBlockType = "CERTIFICATE"

// The ginkgo suite in this package owns testEnv and starts it in BeforeSuite,
// which only runs for ginkgo specs. These Go tests need their own control
// plane, hence the separate names.
var (
	agentEnvOnce sync.Once
	agentEnvErr  error
	agentEnv     *envtest.Environment
	agentCfg     *rest.Config
)

// errAddRunnable is the failure failingManager injects, so a test can assert
// setupHostReconciler wraps the underlying error rather than flattening it.
var errAddRunnable = errors.New("cannot add runnable")

// failingManager rejects every runnable, which is the simplest way to make the
// reconciler's SetupWithManager fail.
type failingManager struct {
	ctrl.Manager
}

func (m *failingManager) Add(manager.Runnable) error {
	return errAddRunnable
}

// TestMain stops the control plane. Nothing starts it here: most tests in this
// package need no API server, so startAgentEnvtest brings one up on first use.
func TestMain(m *testing.M) {
	code := m.Run()

	if agentEnv != nil {
		if err := agentEnv.Stop(); err != nil {
			fmt.Fprintf(os.Stderr, "stop envtest: %v\n", err)
			code = 1
		}
	}

	os.Exit(code)
}

// startAgentEnvtest brings up the control plane on the first call and puts the
// package globals main() would have set into place.
func startAgentEnvtest(t *testing.T) {
	t.Helper()

	agentEnvOnce.Do(func() {
		agentEnv = &envtest.Environment{
			CRDDirectoryPaths: []string{
				filepath.Join("..", "config", "crd", "bases"),
			},
			ErrorIfCRDPathMissing: true,
		}

		agentCfg, agentEnvErr = agentEnv.Start()
	})
	require.NoError(t, agentEnvErr, "start envtest")

	// main() registers the host before it reaches setupHostReconciler, and
	// setupTemplateParser reads that registrar, so a test standing in for
	// main() has to provide both.
	originalRegistrar := registration.LocalHostRegistrar
	t.Cleanup(func() {
		registration.LocalHostRegistrar = originalRegistrar
		scheme = nil
	})
	registration.LocalHostRegistrar = &registration.HostRegistrar{}
	scheme = newScheme()
}

// newReconcilerTestManager builds a plain manager for the tests that register
// the host reconciler. Controller names are validated against a process-wide
// registry, not a per-manager one, so the second test to register would fail
// on a duplicate name. Only production needs that guard.
func newReconcilerTestManager(t *testing.T) ctrl.Manager {
	t.Helper()

	startAgentEnvtest(t)

	mgr, err := ctrl.NewManager(agentCfg, ctrl.Options{
		Scheme:     scheme,
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Controller: config.Controller{SkipNameValidation: ptr.To(true)},
	})
	require.NoError(t, err)

	return mgr
}

func testAgentOptions() *agentOptions {
	return &agentOptions{
		byoHostName: "test-host-abc12",
		namespace:   "default",
		// Off so parallel tests never fight over a port.
		metricsBindAddress:  "0",
		downloadPath:        "/var/lib/byoh/bundles",
		heartbeatInterval:   DefaultHeartbeatInterval,
		maxBlockingDuration: DefaultMaxBlockingDuration,
		exit:                func() {},
	}
}

// certPEM issues a self-signed certificate whose validity window starts
// lifetime ago and ends after remaining, so a test can place "now" anywhere
// relative to the 20% renewal threshold.
func certPEM(t *testing.T, lifetime, remaining time.Duration) []byte {
	t.Helper()

	return certPEMWithCommonName(t, "byoh-test", lifetime, remaining)
}

func certPEMWithCommonName(t *testing.T, commonName string, lifetime, remaining time.Duration) []byte {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-lifetime),
		NotAfter:     time.Now().Add(remaining),
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: certificatePEMBlockType, Bytes: der})
}

// recordingLogger collects every message logged through it, which is how these
// tests observe which branch certRotation took.
func recordingLogger(messages *[]string) logr.Logger {
	return funcr.New(func(prefix, args string) {
		*messages = append(*messages, prefix+args)
	}, funcr.Options{})
}

func TestNewScheme(t *testing.T) {
	s := newScheme()

	testCases := []struct {
		name string
		gvk  schema.GroupVersionKind
	}{
		{
			name: "ByoHost",
			gvk:  infrastructurev1beta1.GroupVersion.WithKind("ByoHost"),
		},
		{
			name: "core Secret",
			gvk:  corev1.SchemeGroupVersion.WithKind("Secret"),
		},
		{
			name: "CAPI Cluster",
			gvk:  clusterv1.GroupVersion.WithKind("Cluster"),
		},
		{
			name: "CertificateSigningRequest",
			gvk:  certv1.SchemeGroupVersion.WithKind("CertificateSigningRequest"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.True(t, s.Recognizes(tc.gvk))
		})
	}
}

func TestLabelFlagsString(t *testing.T) {
	testCases := []struct {
		name  string
		flags labelFlags
		want  []string
	}{
		{
			name:  "no labels",
			flags: labelFlags{},
			want:  nil,
		},
		{
			name:  "one label",
			flags: labelFlags{"k1": "v1"},
			want:  []string{"k1=v1"},
		},
		{
			name:  "two labels",
			flags: labelFlags{"k1": "v1", "k2": "v2"},
			want:  []string{"k1=v1", "k2=v2"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.flags.String()

			if len(tc.want) == 0 {
				assert.Empty(t, got)
				return
			}
			// Map iteration order is unspecified, so compare the parts.
			assert.ElementsMatch(t, tc.want, strings.Split(got, ","))
		})
	}
}

// The parser exists only to substitute host details into bootstrap data, so
// a host with neither a default interface nor a ByoHost name must leave it nil
// rather than producing a parser that substitutes empty strings.
func TestSetupTemplateParser(t *testing.T) {
	testCases := []struct {
		name          string
		interfaceName string
		byoHostName   string
		template      string
		wantParser    bool
		want          string
	}{
		{
			name:       "no interface and no ByoHost name",
			wantParser: false,
		},
		{
			name:          "default interface only",
			interfaceName: "eth0",
			template:      "iface={{ .DefaultNetworkInterfaceName }} host={{ .ByoHostName }}",
			wantParser:    true,
			want:          "iface=eth0 host=",
		},
		{
			name:        "ByoHost name only",
			byoHostName: "example-worker-1-abc12",
			template:    "iface={{ .DefaultNetworkInterfaceName }} host={{ .ByoHostName }}",
			wantParser:  true,
			want:        "iface= host=example-worker-1-abc12",
		},
		{
			name:          "interface and ByoHost name",
			interfaceName: "eth0",
			byoHostName:   "example-worker-1-abc12",
			template:      "iface={{ .DefaultNetworkInterfaceName }} host={{ .ByoHostName }}",
			wantParser:    true,
			want:          "iface=eth0 host=example-worker-1-abc12",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			original := registration.LocalHostRegistrar
			t.Cleanup(func() { registration.LocalHostRegistrar = original })

			registration.LocalHostRegistrar = &registration.HostRegistrar{
				ByoHostInfo: registration.HostInfo{
					DefaultNetworkInterfaceName: tc.interfaceName,
					ByoHostName:                 tc.byoHostName,
				},
			}

			parser := setupTemplateParser()

			if !tc.wantParser {
				assert.Nil(t, parser)
				return
			}

			require.NotNil(t, parser)
			got, err := parser.ParseTemplate(tc.template)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestLocalNormalizedHostName(t *testing.T) {
	osHostName, err := os.Hostname()
	require.NoError(t, err)

	want, err := hostname.Normalize(osHostName)
	require.NoError(t, err)

	got, err := localNormalizedHostName()
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestResolveByoHostName(t *testing.T) {
	hostIdentity := identity.HostIdentity{
		TenantNamespace:    "example-tenant",
		NormalizedHostName: "example-worker-1",
		Suffix:             "abc12",
	}

	certConfig := func(t *testing.T, commonName string) *rest.Config {
		t.Helper()

		return &rest.Config{
			TLSClientConfig: rest.TLSClientConfig{CertData: certPEMWithCommonName(t, commonName, time.Minute, time.Hour)},
		}
	}

	// stateDir returns a state directory whose state file holds stateIdentity.
	stateDir := func(t *testing.T, stateIdentity string) string {
		t.Helper()

		dir := t.TempDir()
		data := fmt.Sprintf(`{"phase":"issued","identity":%q}`, stateIdentity)
		err := os.WriteFile(filepath.Join(dir, registration.StateFileName), []byte(data), 0o600)
		require.NoError(t, err)

		return dir
	}

	testCases := []struct {
		name         string
		stateDir     string
		config       *rest.Config
		wantIdentity string
		wantName     string
		wantErr      bool
		wantErrIs    error
		wantParseErr bool
	}{
		{
			name:         "host identity in client certificate",
			config:       certConfig(t, hostIdentity.String()),
			wantIdentity: hostIdentity.String(),
			wantName:     hostIdentity.ByoHostName(),
			wantErr:      false,
		},
		{
			name:         "host identity in state file",
			stateDir:     stateDir(t, hostIdentity.String()),
			config:       &rest.Config{},
			wantIdentity: hostIdentity.String(),
			wantName:     hostIdentity.ByoHostName(),
			wantErr:      false,
		},
		{
			name:      "no identity in state file or client certificate",
			config:    &rest.Config{},
			wantErr:   true,
			wantErrIs: registration.ErrNoIdentity,
		},
		{
			name:      "client certificate identity is not a host identity",
			config:    certConfig(t, "byoh-test"),
			wantErr:   true,
			wantErrIs: errNotHostIdentity,
		},
		{
			name:      "state file identity is not a host identity",
			stateDir:  stateDir(t, "byoh-test"),
			config:    &rest.Config{},
			wantErr:   true,
			wantErrIs: errNotHostIdentity,
		},
		{
			name:         "unparsable host identity in state file",
			stateDir:     stateDir(t, "byoh:host:example-tenant"),
			config:       &rest.Config{},
			wantErr:      true,
			wantParseErr: true,
		},
		{
			name:         "unparsable host identity in client certificate",
			config:       certConfig(t, "byoh:host:example-tenant"),
			wantErr:      true,
			wantParseErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := tc.stateDir
			if dir == "" {
				dir = t.TempDir()
			}

			gotIdentity, gotName, err := resolveByoHostName(dir, tc.config)

			if tc.wantErr {
				require.Error(t, err)
				if tc.wantParseErr {
					var parseErr *identity.HostIdentityError
					assert.ErrorAs(t, err, &parseErr)
				} else {
					assert.ErrorIs(t, err, tc.wantErrIs)
				}
				assert.Empty(t, gotIdentity)
				assert.Empty(t, gotName)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantIdentity, gotIdentity)
			assert.Equal(t, tc.wantName, gotName)
		})
	}
}

func TestStartCertificateRotation(t *testing.T) {
	const rotationEnabled = "true"

	// A valid identity with the flag set starts a goroutine that polls until the
	// process exits, so it is not started here.
	hostIdentity := identity.HostIdentity{
		TenantNamespace:    "example-tenant",
		NormalizedHostName: "example-worker-1",
		Suffix:             "abc12",
	}

	testCases := []struct {
		name         string
		flag         string
		hostIdentity string
		wantErr      bool
	}{
		{
			name:         "rotation flag is not set",
			flag:         "",
			hostIdentity: hostIdentity.String(),
			wantErr:      false,
		},
		{
			name:         "invalid identity",
			flag:         rotationEnabled,
			hostIdentity: "byoh:host:example-tenant",
			wantErr:      true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CERTIFICATE_ROTATION", tc.flag)

			err := startCertificateRotation(t.Context(), logr.Discard(), tc.hostIdentity, &rest.Config{})

			if tc.wantErr {
				var identityErr *identity.HostIdentityError
				require.ErrorAs(t, err, &identityErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestCertRotation(t *testing.T) {
	// A certificate 90% through its life is inside the 20% renewal window;
	// one 10% through is not.
	nearExpiry := certPEM(t, 90*time.Minute, 10*time.Minute)
	freshCert := certPEM(t, 10*time.Minute, 90*time.Minute)

	testCases := []struct {
		name     string
		certData []byte
		wantErr  bool
		wantLog  string
	}{
		{
			name:     "no PEM data",
			certData: nil,
			wantLog:  "failed to decode PEM block containing certificate",
		},
		{
			name:     "PEM block is not a certificate",
			certData: pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("nonsense")}),
			wantLog:  "failed to decode PEM block containing certificate",
		},
		{
			name:     "certificate body is unparsable",
			certData: pem.EncodeToMemory(&pem.Block{Type: certificatePEMBlockType, Bytes: []byte("nonsense")}),
			wantErr:  true,
		},
		{
			name:     "certificate has plenty of life left",
			certData: freshCert,
			wantLog:  "certificate are valid",
		},
		{
			name:     "certificate is inside the renewal window",
			certData: nearExpiry,
			wantLog:  "certificate expiration time left is less than 20%, renewing",
		},
	}

	hostIdentity := identity.HostIdentity{
		TenantNamespace:    "test-tenant",
		NormalizedHostName: "test-host",
		Suffix:             "abc12",
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var messages []string
			logger := recordingLogger(&messages)

			err := certRotation(t.Context(), logger, hostIdentity, &rest.Config{
				TLSClientConfig: rest.TLSClientConfig{CertData: tc.certData},
			})

			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, strings.Join(messages, "\n"), tc.wantLog)
		})
	}
}

// setupHostReconciler must hand registration failures back to main() instead
// of exiting, so main() stays the only place that decides to terminate.
func TestSetupHostReconcilerReturnsRegistrationError(t *testing.T) {
	opts := testAgentOptions()
	mgr := &failingManager{Manager: newReconcilerTestManager(t)}

	err := setupHostReconciler(t.Context(), mgr, mgr.GetClient(), opts)
	require.Error(t, err)
	assert.ErrorIs(t, err, errAddRunnable)
	assert.Contains(t, err.Error(), "host reconciler")
}

// The context main() builds from the signal handler is the only stop signal
// the reconciler has. Canceling it must bring the manager down: if the
// reconciler captured a different context (context.TODO(), say), its event
// filter outlives the manager and Start never returns cleanly.
func TestManagerStopsWhenSetupContextIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	opts := testAgentOptions()
	mgr := newReconcilerTestManager(t)

	err := setupHostReconciler(ctx, mgr, mgr.GetClient(), opts)
	require.NoError(t, err)

	startErr := make(chan error, 1)
	go func() {
		startErr <- mgr.Start(ctx)
	}()

	synced := mgr.GetCache().WaitForCacheSync(ctx)
	require.True(t, synced, "manager cache never synced")

	cancel()

	select {
	case err := <-startErr:
		require.NoError(t, err)
	case <-time.After(time.Minute):
		t.Fatal("manager did not stop within a minute of canceling the setup context")
	}
}

// The agent must never cache another host's ByoHost, nor anything outside its
// own namespace.
func TestNewManagerScopesCacheToThisHost(t *testing.T) {
	opts := testAgentOptions()

	startAgentEnvtest(t)
	mgr, err := newManager(agentCfg, opts)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	go func() {
		_ = mgr.Start(ctx)
	}()

	synced := mgr.GetCache().WaitForCacheSync(ctx)
	require.True(t, synced, "manager cache never synced")

	direct, err := client.New(agentCfg, client.Options{Scheme: scheme})
	require.NoError(t, err)

	for _, name := range []string{opts.byoHostName, "other-host"} {
		host := &infrastructurev1beta1.ByoHost{}
		host.Name = name
		host.Namespace = opts.namespace

		createErr := direct.Create(ctx, host)
		require.NoError(t, createErr)

		t.Cleanup(func() { _ = direct.Delete(context.Background(), host) })
	}

	hosts := &infrastructurev1beta1.ByoHostList{}
	require.Eventually(t, func() bool {
		if err := mgr.GetClient().List(ctx, hosts); err != nil {
			return false
		}
		return len(hosts.Items) > 0
	}, 30*time.Second, 100*time.Millisecond)

	require.Len(t, hosts.Items, 1)
	assert.Equal(t, opts.byoHostName, hosts.Items[0].Name)
}

func TestBootstrapHost(t *testing.T) {
	const (
		tenantNamespace    = "default"
		normalizedHostName = "w1"
		hostIdentity       = "byoh:host:default:w1-b4jtc"
	)

	// setup writes rehomeIdentity to a new state directory and returns its path.
	setup := func(t *testing.T, rehomeIdentity string) (stateDir, rehomePath string) {
		t.Helper()

		originalConfigPath, originalBootstrap, originalExpiry := registration.ConfigPath, bootstrapKubeConfig, certExpiryDuration
		t.Cleanup(func() {
			registration.ConfigPath, bootstrapKubeConfig, certExpiryDuration = originalConfigPath, originalBootstrap, originalExpiry
		})
		stateDir = t.TempDir()
		registration.ConfigPath = filepath.Join(stateDir, "config")
		bootstrapKubeConfig = filepath.Join(t.TempDir(), "bootstrap-kubeconfig.yaml")
		certExpiryDuration = int64(time.Hour.Seconds())

		rehomePath = filepath.Join(stateDir, registration.RehomeIdentityFileName)
		require.NoError(t, os.WriteFile(rehomePath, []byte(rehomeIdentity), 0o600))
		return stateDir, rehomePath
	}

	t.Run("requests a certificate for the rehome identity", func(t *testing.T) {
		startAgentEnvtest(t)
		stateDir, rehomePath := setup(t, hostIdentity)
		require.NoError(t, clientcmd.WriteToFile(clientcmdapi.Config{
			Clusters: map[string]*clientcmdapi.Cluster{"test": {Server: agentCfg.Host, CertificateAuthorityData: agentCfg.CAData}},
			AuthInfos: map[string]*clientcmdapi.AuthInfo{"test": {
				Token:                 "abcdef.0123456789abcdef",
				ClientCertificateData: agentCfg.CertData,
				ClientKeyData:         agentCfg.KeyData,
			}},
			Contexts:       map[string]*clientcmdapi.Context{"test": {Cluster: "test", AuthInfo: "test"}},
			CurrentContext: "test",
		}, bootstrapKubeConfig))
		clientset, err := kubernetes.NewForConfig(agentCfg)
		require.NoError(t, err)
		csrs := clientset.CertificatesV1().CertificateSigningRequests()

		done := make(chan error, 1)
		go func() { done <- bootstrapHost(t.Context(), logr.Discard(), tenantNamespace, normalizedHostName) }()

		var csr *certv1.CertificateSigningRequest
		require.Eventually(t, func() bool {
			list, listErr := csrs.List(t.Context(), metav1.ListOptions{})
			if listErr != nil || len(list.Items) == 0 {
				return false
			}
			csr = &list.Items[0]
			return true
		}, 10*time.Second, 100*time.Millisecond)
		t.Cleanup(func() { _ = csrs.Delete(context.Background(), csr.Name, metav1.DeleteOptions{}) })

		block, _ := pem.Decode(csr.Spec.Request)
		require.NotNil(t, block)
		request, err := x509.ParseCertificateRequest(block.Bytes)
		require.NoError(t, err)
		assert.Equal(t, hostIdentity, request.Subject.CommonName)
		assert.Equal(t, []string{"byoh:hosts:default"}, request.Subject.Organization)
		assert.FileExists(t, rehomePath, "must stay until the certificate is issued")

		csr.Status.Conditions = append(csr.Status.Conditions, certv1.CertificateSigningRequestCondition{
			Type: certv1.CertificateApproved, Status: corev1.ConditionTrue, Reason: "Test",
		})
		csr, err = csrs.UpdateApproval(t.Context(), csr.Name, csr, metav1.UpdateOptions{})
		require.NoError(t, err)
		csr.Status.Certificate = certPEMWithCommonName(t, hostIdentity, time.Minute, time.Hour)
		_, err = csrs.UpdateStatus(t.Context(), csr, metav1.UpdateOptions{})
		require.NoError(t, err)

		require.NoError(t, <-done)
		assert.FileExists(t, filepath.Join(stateDir, "config"))
		assert.NoFileExists(t, rehomePath)
	})

	t.Run("keeps the rehome identity when bootstrap fails", func(t *testing.T) {
		_, rehomePath := setup(t, hostIdentity)

		require.Error(t, bootstrapHost(t.Context(), logr.Discard(), tenantNamespace, normalizedHostName))
		assert.FileExists(t, rehomePath)
	})

	t.Run("does not onboard with another host's identity", func(t *testing.T) {
		stateDir, _ := setup(t, "byoh:host:default:w2-b4jtc")

		require.ErrorContains(t, bootstrapHost(t.Context(), logr.Discard(), tenantNamespace, normalizedHostName), "is not for host")
		assert.NoFileExists(t, filepath.Join(stateDir, registration.StateFileName))
	})
}
