// Copyright 2021 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	klog "k8s.io/klog/v2"
	"k8s.io/klog/v2/klogr"

	admissionv1beta1 "k8s.io/api/admission/v1beta1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	clientset "k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	authorizationclient "k8s.io/client-go/kubernetes/typed/authorization/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	byohcontrollers "github.com/platform9/cluster-api-provider-bringyourownhost/controllers/infrastructure"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"

	//+kubebuilder:scaffold:imports
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/controllers/clustercache"
	"sigs.k8s.io/cluster-api/controllers/remote"
	"sigs.k8s.io/controller-runtime/pkg/controller"
)

// DefaultHeartbeatTimeout is the duration after which a ByoHost is
// considered disconnected if no agent heartbeat has been received, unless
// overridden via the --byohostagent-heartbeat-timeout flag.
const DefaultHeartbeatTimeout = 120 * time.Second

var (
	scheme                       = runtime.NewScheme()
	setupLog                     = ctrl.Log.WithName("setup")
	metricsAddr                  string
	enableLeaderElection         bool
	probeAddr                    string
	byohostAgentHeartbeatTimeout time.Duration
	bootstrapAPIServerURL        string
	customerFQDNLabel            string
	tenantRevokedAnnotation      string
	credentialSecretLabels       map[string]string
	bootstrapAPIServerHostTmpl   string
	maxCertificateLifetimeSecs   int = 86400 * 365 //nolint:mnd // one year in seconds, the lifetime the host agent requests by default
)

// defaultBootstrapAPIServerHostTemplate is the apiserver host template used
// when --bootstrap-apiserver-host-template is not set.
const defaultBootstrapAPIServerHostTemplate = "byoh.k8s.{customerFqdn}"

// controllerOptions is the flag- and environment-derived configuration
// setupControllers needs.
type controllerOptions struct {
	heartbeatTimeout time.Duration

	// Leaves overlay and br_netfilter loaded during uninstall.
	skipKernelModuleCleanup bool

	// Nil disables the ByoAdmission controller, leaving CSRs to be approved
	// manually.
	csrClientSet clientset.Interface

	// subjectAccessReviews is the client the BootstrapKubeconfig webhook uses to
	// check whether a requester may reissue.
	subjectAccessReviews authorizationclient.SubjectAccessReviewInterface

	// bootstrapAPIServerURL, when set, is the apiserver URL written into every
	// BootstrapKubeconfig that does not name one.
	bootstrapAPIServerURL string

	// customerFQDNLabel is the key of the Namespace label that holds the
	// customer FQDN. When empty, no apiserver URL is derived.
	customerFQDNLabel string

	// tenantRevokedAnnotation is the key of the Namespace annotation that
	// marks a revoked tenant. When empty, the approver does not check it.
	tenantRevokedAnnotation string

	// credentialSecretLabels are the labels set on every BootstrapKubeconfig
	// credential Secret. Nil sets none.
	credentialSecretLabels map[string]string

	// maxCertificateLifetimeSeconds is the longest certificate lifetime the
	// CSR approver accepts.
	maxCertificateLifetimeSeconds int

	// bootstrapAPIServerHostTemplate is the host of the apiserver URL derived
	// for a BootstrapKubeconfig, with {customerFqdn} standing for the customer
	// FQDN. It holds a host only: no scheme, no port, no path.
	bootstrapAPIServerHostTemplate string
}

// validateBootstrapAPIServerHostTemplate rejects a host template that is not a
// bare host. The controller adds the scheme and the port itself.
func validateBootstrapAPIServerHostTemplate(template string) error {
	if strings.ContainsAny(template, "/:") {
		return fmt.Errorf("bootstrap apiserver host template %q must be a host only, without a scheme, port or path", template)
	}

	return nil
}

// parseCertificateLifetimeSeconds sets maxCertificateLifetimeSecs from the
// value of --max-certificate-lifetime-seconds. The value must be a positive
// number of seconds.
func parseCertificateLifetimeSeconds(value string) error {
	seconds, err := strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("parse %q as a number of seconds: %w", value, err)
	}
	if seconds < 1 {
		return fmt.Errorf("value %d must be at least 1", seconds)
	}

	maxCertificateLifetimeSecs = seconds

	return nil
}

// parseCredentialSecretLabels parses the value of --credential-secret-labels,
// a comma-separated list of key=value pairs. An empty value means no labels.
func parseCredentialSecretLabels(value string) (map[string]string, error) {
	if value == "" {
		return nil, nil
	}

	labels := map[string]string{}
	for pair := range strings.SplitSeq(value, ",") {
		key, val, found := strings.Cut(pair, "=")
		if !found {
			return nil, fmt.Errorf("label %q is not in the form key=value", pair)
		}
		keyErrs := validation.IsQualifiedName(key)
		if len(keyErrs) > 0 {
			return nil, fmt.Errorf("invalid label key %q: %s", key, strings.Join(keyErrs, "; "))
		}
		valErrs := validation.IsValidLabelValue(val)
		if len(valErrs) > 0 {
			return nil, fmt.Errorf("invalid value %q for label %q: %s", val, key, strings.Join(valErrs, "; "))
		}
		if _, dup := labels[key]; dup {
			return nil, fmt.Errorf("label %q is set more than once", key)
		}
		labels[key] = val
	}

	return labels, nil
}

func init() {
	klog.InitFlags(nil)
	// clear any discard loggers set by dependecies
	klog.ClearLogger()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(infrastructurev1beta1.AddToScheme(scheme))
	//+kubebuilder:scaffold:scheme

	utilruntime.Must(clusterv1.AddToScheme(scheme))
	utilruntime.Must(admissionv1beta1.AddToScheme(scheme))
}

func setFlags() {
	flag.StringVar(&metricsAddr, "metrics-addr", ":8080", "The address the metric endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "enable-leader-election", false,
		"Enable leader election for controller manager. Enabling this will ensure there is only one active controller manager.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.DurationVar(&byohostAgentHeartbeatTimeout, "byohostagent-heartbeat-timeout", DefaultHeartbeatTimeout, "The duration after which the agent is considered to be disconnected.")
	flag.StringVar(&bootstrapAPIServerURL, "bootstrap-apiserver-url", "",
		"The apiserver URL written into every BootstrapKubeconfig that does not name one. When empty, the URL is derived from the customer FQDN label of the namespace, if --customer-fqdn-label is set.")
	flag.StringVar(&customerFQDNLabel, "customer-fqdn-label", "",
		"The key of the Namespace label that holds the customer FQDN, used to derive the apiserver URL. When empty, no URL is derived.")
	flag.StringVar(&tenantRevokedAnnotation, "tenant-revoked-annotation", "",
		"The key of the Namespace annotation that marks a tenant as revoked. The CSR approver denies requests of a revoked tenant: one whose Namespace has the annotation with any value other than \"false\". If the approver cannot read the Namespace, it retries and denies nothing. When the key is empty, the Namespace is not checked.")
	flag.Func("credential-secret-labels",
		"Labels set on every BootstrapKubeconfig credential Secret the controller creates, as key=value[,key=value]. When empty, no labels are added.",
		func(value string) error {
			labels, err := parseCredentialSecretLabels(value)
			if err != nil {
				return err
			}
			credentialSecretLabels = labels
			return nil
		})
	flag.StringVar(&bootstrapAPIServerHostTmpl, "bootstrap-apiserver-host-template", defaultBootstrapAPIServerHostTemplate,
		"The host of the apiserver URL derived for a BootstrapKubeconfig, with {customerFqdn} standing for the customer FQDN. A host only: no scheme, port or path.")
	flag.Func("max-certificate-lifetime-seconds",
		"The longest certificate lifetime in seconds the CSR approver accepts, at least 1. Defaults to one year. Raise it together with the host agent's --certExpiryDuration.",
		parseCertificateLifetimeSeconds)
	flag.Parse()
}

// setupControllers registers every controller and webhook with mgr. ctx must be
// the context that also stops mgr: the controllers built here capture it for
// their watches and map functions, so one with a different lifetime leaves
// those watches running past the manager, or dead before it.
func setupControllers(ctx context.Context, mgr ctrl.Manager, opts *controllerOptions) error {
	if err := validateBootstrapAPIServerHostTemplate(opts.bootstrapAPIServerHostTemplate); err != nil {
		return err
	}

	clusterCache, err := clustercache.SetupWithManager(ctx, mgr, clustercache.Options{
		SecretClient: mgr.GetAPIReader(),
		Client: clustercache.ClientOptions{
			UserAgent: remote.DefaultClusterAPIUserAgent("byoh-controller-manager"),
		},
	}, concurrency(0))
	if err != nil {
		return fmt.Errorf("create cluster cache: %w", err)
	}

	if err := (&byohcontrollers.ByoMachineReconciler{
		Client:       mgr.GetClient(),
		Scheme:       mgr.GetScheme(),
		ClusterCache: clusterCache,
		Recorder:     mgr.GetEventRecorderFor("byomachine-controller"),
		APIReader:    mgr.GetAPIReader(),
	}).SetupWithManager(ctx, mgr); err != nil {
		return fmt.Errorf("create ByoMachine controller: %w", err)
	}

	if err := (&byohcontrollers.ByoHostReconciler{
		Client:                 mgr.GetClient(),
		Scheme:                 mgr.GetScheme(),
		HeartbeatTimeoutPeriod: opts.heartbeatTimeout,
		Recorder:               mgr.GetEventRecorderFor("byohost-controller"),
		APIReader:              mgr.GetAPIReader(),
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("create ByoHost controller: %w", err)
	}

	if err := (&byohcontrollers.ByoHostAgentUpgradeReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorderFor("byohostagentupgrade-controller"),
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("create ByoHostAgentUpgrade controller: %w", err)
	}

	if err := (&byohcontrollers.ByoMachineTemplateReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("create ByoMachineTemplate controller: %w", err)
	}

	if err := (&byohcontrollers.ByoClusterReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(ctx, mgr); err != nil {
		return fmt.Errorf("create ByoCluster controller: %w", err)
	}

	if opts.csrClientSet != nil {
		if err := (&byohcontrollers.ByoAdmissionReconciler{
			ClientSet: opts.csrClientSet,
			Client:    mgr.GetClient(),
			APIReader: mgr.GetAPIReader(),

			MaxCertificateLifetimeSeconds: opts.maxCertificateLifetimeSeconds,
			TenantRevokedAnnotation:       opts.tenantRevokedAnnotation,
		}).SetupWithManager(mgr); err != nil {
			return fmt.Errorf("create ByoAdmission controller: %w", err)
		}

		if err := (&byohcontrollers.HostRBACReconciler{
			Client:    mgr.GetClient(),
			APIReader: mgr.GetAPIReader(),
		}).SetupWithManager(mgr); err != nil {
			return fmt.Errorf("create HostRBAC controller: %w", err)
		}
	}

	if err := (&byohcontrollers.K8sInstallerConfigReconciler{
		Client:                  mgr.GetClient(),
		Scheme:                  mgr.GetScheme(),
		SkipKernelModuleCleanup: opts.skipKernelModuleCleanup,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("create K8sInstallerConfig controller: %w", err)
	}

	mgr.GetWebhookServer().Register("/validate-infrastructure-cluster-x-k8s-io-v1beta1-byohost", &webhook.Admission{Handler: &infrastructurev1beta1.ByoHostValidator{
		Client:  mgr.GetClient(),
		Decoder: admission.NewDecoder(mgr.GetScheme()),
	}})

	mgr.GetWebhookServer().Register("/mutate-infrastructure-cluster-x-k8s-io-v1beta1-byohost", &webhook.Admission{Handler: &infrastructurev1beta1.ByoHostIdentityStamper{
		Decoder: admission.NewDecoder(mgr.GetScheme()),
	}})

	if err := (&byohcontrollers.BootstrapKubeconfigReconciler{
		Client:                 mgr.GetClient(),
		APIReader:              mgr.GetAPIReader(),
		Scheme:                 mgr.GetScheme(),
		Recorder:               mgr.GetEventRecorderFor("bootstrapkubeconfig-controller"),
		APIServerURL:           opts.bootstrapAPIServerURL,
		CustomerFQDNLabel:      opts.customerFQDNLabel,
		CredentialSecretLabels: opts.credentialSecretLabels,
		APIServerHostTemplate:  opts.bootstrapAPIServerHostTemplate,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("create BootstrapKubeconfig controller: %w", err)
	}

	if err := (&infrastructurev1beta1.BootstrapKubeconfig{}).SetupWebhookWithManager(mgr, opts.subjectAccessReviews); err != nil {
		return fmt.Errorf("create BootstrapKubeconfig webhook: %w", err)
	}
	//+kubebuilder:scaffold:builder

	return nil
}

func concurrency(c int) controller.Options {
	return controller.Options{MaxConcurrentReconciles: c}
}

func main() {
	setFlags()
	ctrl.SetLogger(klogr.New()) //nolint: staticcheck // klogr predates the textlogger migration;

	// SetupSignalHandler panics on a second call, so one context is built
	// here for both the controller registrations and mgr.Start.
	ctx := ctrl.SetupSignalHandler()

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		WebhookServer:          webhook.NewServer(webhook.Options{Port: 9443}),
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "controller-leader-election-caph",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	opts := &controllerOptions{
		heartbeatTimeout:               byohostAgentHeartbeatTimeout,
		maxCertificateLifetimeSeconds:  maxCertificateLifetimeSecs,
		bootstrapAPIServerURL:          bootstrapAPIServerURL,
		customerFQDNLabel:              customerFQDNLabel,
		tenantRevokedAnnotation:        tenantRevokedAnnotation,
		credentialSecretLabels:         credentialSecretLabels,
		bootstrapAPIServerHostTemplate: bootstrapAPIServerHostTmpl,
		subjectAccessReviews:           clientset.NewForConfigOrDie(mgr.GetConfig()).AuthorizationV1().SubjectAccessReviews(),
		// Set 'BYOH_SKIP_KERNEL_MODULE_CLEANUP=enable' to skip unloading overlay/br_netfilter kernel
		// modules during uninstall. Real BYO hosts own their kernel and must unload these modules;
		// e2e's containerized hosts share Docker's kernel, so unloading them there breaks Docker's
		// own bridge networking and hangs cluster deletion.
		//
		// Uses 'enable'/'disable' (matching MANUAL_CSR_APPROVAL below), not 'true'/'false': kustomize
		// re-serializes manager.yaml and drops the quotes around "${VAR:=default}", so an unquoted
		// true/false would parse as a YAML bool instead of a string, breaking clusterctl's conversion
		// of the rendered Deployment's env value back into a typed corev1.EnvVar.
		skipKernelModuleCleanup: os.Getenv("BYOH_SKIP_KERNEL_MODULE_CLEANUP") == "enable",
	}
	// Set 'MANUAL_CSR_APPROVAL=enable' to disable ByoAdmission controller. Now CSRs should be approved manually.
	if os.Getenv("MANUAL_CSR_APPROVAL") != "enable" {
		opts.csrClientSet = clientset.NewForConfigOrDie(ctrl.GetConfigOrDie())
	}

	if err := setupControllers(ctx, mgr, opts); err != nil {
		setupLog.Error(err, "unable to set up controllers")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctx); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
