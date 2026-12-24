// Copyright 2022 VMware, Inc. All Rights Reserved.
// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"bytes"
	"context"
	b64 "encoding/base64"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	infrastructurev1beta1 "github.com/platform9/cluster-api-provider-bringyourownhost/apis/infrastructure/v1beta1"
	"github.com/platform9/cluster-api-provider-bringyourownhost/common/bootstraptoken"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	clientcmdlatest "k8s.io/client-go/tools/clientcmd/api/latest"
	"k8s.io/client-go/tools/record"
	bootstrapapi "k8s.io/cluster-bootstrap/token/api"
	bootstraputil "k8s.io/cluster-bootstrap/token/util"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	// credentialSecretSuffix is appended to the object name to name the Secret
	// holding its credential.
	credentialSecretSuffix = "-cred"

	// credentialSecretKubeconfigKey is the key in the credential Secret that
	// holds the rendered kubeconfig.
	credentialSecretKubeconfigKey = "kubeconfig"

	// customerFQDNPlaceholder marks where the customer FQDN goes in the
	// apiserver host template.
	customerFQDNPlaceholder = "{customerFqdn}"

	// apiServerPort is the port of the derived apiserver URL.
	apiServerPort = 443

	// derivedAPIServerTLSServerName is the TLS server name for a derived
	// apiserver URL. The apiserver certificate lists it and the ingress routes
	// on it.
	derivedAPIServerTLSServerName = "kubernetes.default"

	// rootCAConfigMapName is the name of the ConfigMap, in every namespace,
	// that holds the cluster's root CA.
	rootCAConfigMapName = "kube-root-ca.crt"

	// rootCAConfigMapKey is the key in that ConfigMap holding the PEM CA.
	rootCAConfigMapKey = "ca.crt"

	// endpointRetryInterval is how long to wait before resolving the apiserver
	// endpoint again after a failure.
	endpointRetryInterval = 30 * time.Second

	// endpointFailedReason is the Event reason recorded when the apiserver
	// endpoint cannot be resolved.
	endpointFailedReason = "EndpointResolutionFailed"
)

// BootstrapKubeconfigReconciler reconciles a BootstrapKubeconfig object
type BootstrapKubeconfigReconciler struct {
	client.Client

	// APIReader reads ConfigMaps and token Secrets straight from the API
	// server, so the manager does not start a cluster-wide informer for them.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	Recorder  record.EventRecorder

	// APIServerURL, when set, is the apiserver URL for every object that does
	// not name one in its spec.
	APIServerURL string

	// CustomerFQDNLabel is the key of the Namespace label that holds the
	// customer FQDN. When empty, no URL is derived.
	CustomerFQDNLabel string

	// APIServerHostTemplate is the apiserver host for derived URLs, with
	// {customerFqdn} standing for the customer FQDN.
	APIServerHostTemplate string
}

//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=bootstrapkubeconfigs,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=bootstrapkubeconfigs/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=bootstrapkubeconfigs/finalizers,verbs=update
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update
//+kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=create;get;update
//+kubebuilder:rbac:groups="",resources=configmaps,verbs=get
//+kubebuilder:rbac:groups="",resources=namespaces,verbs=get
//+kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *BootstrapKubeconfigReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconcile request received")

	bootstrapKubeconfig := &infrastructurev1beta1.BootstrapKubeconfig{}
	err := r.Get(ctx, req.NamespacedName, bootstrapKubeconfig)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// The credential reference is written last, so its presence means the
	// credential is complete.
	if bootstrapKubeconfig.Status.CredentialSecretRef != "" {
		return ctrl.Result{}, nil
	}

	// Resolve the endpoint before issuing a token, so a failure leaves no
	// token behind.
	apiServer, tlsServerName, caData, err := r.resolveEndpoint(ctx, bootstrapKubeconfig)
	if err != nil {
		logger.Error(err, "Cannot resolve the apiserver endpoint, will retry", "retryAfter", endpointRetryInterval)
		r.Recorder.Event(bootstrapKubeconfig, corev1.EventTypeWarning, endpointFailedReason, err.Error())
		return ctrl.Result{RequeueAfter: endpointRetryInterval}, nil
	}

	tokenStr, expiresAt, err := r.issueToken(ctx, bootstrapKubeconfig)
	if err != nil {
		return ctrl.Result{}, err
	}

	// The rendered copy carries the derived values. The object itself is never
	// written with them.
	resolved := bootstrapKubeconfig.DeepCopy()
	resolved.Spec.APIServer = apiServer
	resolved.Spec.CertificateAuthorityData = caData
	renderedKubeconfig, err := renderBootstrapKubeconfig(tokenStr, resolved, tlsServerName)
	if err != nil {
		return ctrl.Result{}, err
	}

	desiredSecret, err := r.credentialSecret(bootstrapKubeconfig, renderedKubeconfig)
	if err != nil {
		return ctrl.Result{}, err
	}

	credentialSecret, err := r.ensureCredentialSecret(ctx, bootstrapKubeconfig, desiredSecret)
	if err != nil {
		return ctrl.Result{}, err
	}

	// The status names the Secret only after its creator can read it.
	err = r.ensureCredentialGrant(ctx, bootstrapKubeconfig, credentialSecret)
	if err != nil {
		return ctrl.Result{}, err
	}

	helper, err := patch.NewHelper(bootstrapKubeconfig, r.Client)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("build a patch helper for %q: %w", bootstrapKubeconfig.Name, err)
	}

	bootstrapKubeconfig.Status.CredentialSecretRef = credentialSecret.Name
	tokenExpiresAt := metav1.NewTime(expiresAt)
	bootstrapKubeconfig.Status.TokenExpiresAt = &tokenExpiresAt

	return ctrl.Result{}, helper.Patch(ctx, bootstrapKubeconfig)
}

// issueToken returns the bootstrap token for the object and when it expires.
// It records the token ID in the object status before creating anything, so a
// crash after the token Secret exists leaves a way to find it again. A token
// ID already in the status means an earlier attempt got that far: the token
// Secret is reused if it still exists and has not expired. A missing Secret
// gets a new secret half under the same ID, and an expired one is overwritten
// with a new secret half and expiry.
func (r *BootstrapKubeconfigReconciler) issueToken(ctx context.Context, bootstrapKubeconfig *infrastructurev1beta1.BootstrapKubeconfig) (string, time.Time, error) {
	tokenID := bootstrapKubeconfig.Status.TokenID

	var expired *corev1.Secret
	if tokenID != "" {
		existing := &corev1.Secret{}
		key := types.NamespacedName{Namespace: metav1.NamespaceSystem, Name: bootstraputil.BootstrapTokenSecretName(tokenID)}
		getErr := r.APIReader.Get(ctx, key, existing)
		if getErr == nil {
			reusedToken, reusedExpiry, parseErr := tokenFromSecret(tokenID, existing)
			if parseErr != nil {
				return "", time.Time{}, parseErr
			}
			if reusedExpiry.After(time.Now()) {
				return reusedToken, reusedExpiry, nil
			}
			expired = existing
		}
		if getErr != nil && !apierrors.IsNotFound(getErr) {
			return "", time.Time{}, fmt.Errorf("get the token secret %q: %w", key.Name, getErr)
		}
	}

	tokenStr, err := bootstraputil.GenerateBootstrapToken()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("generate a bootstrap token for %q: %w", bootstrapKubeconfig.Name, err)
	}

	newTokenID, tokenSecret, err := bootstraptoken.GetTokenIDSecretFromBootstrapToken(tokenStr)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read the generated bootstrap token for %q: %w", bootstrapKubeconfig.Name, err)
	}

	if tokenID == "" {
		helper, helperErr := patch.NewHelper(bootstrapKubeconfig, r.Client)
		if helperErr != nil {
			return "", time.Time{}, fmt.Errorf("build a patch helper for %q: %w", bootstrapKubeconfig.Name, helperErr)
		}
		bootstrapKubeconfig.Status.TokenID = newTokenID
		bootstrapKubeconfig.Status.CSR.Approval = infrastructurev1beta1.CSRNotApproved
		err = helper.Patch(ctx, bootstrapKubeconfig)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("record the token ID for %q: %w", bootstrapKubeconfig.Name, err)
		}
		tokenID = newTokenID
	}

	tokenStr = tokenID + "." + tokenSecret
	// The token Secret stores the expiry in RFC 3339, which has second
	// precision. Truncating here keeps the status equal to what the Secret says.
	expiresAt := time.Now().UTC().Add(infrastructurev1beta1.DefaultTokenExpiry).Truncate(time.Second)
	tokenSecretObj, err := bootstraptoken.GenerateSecretFromBootstrapToken(tokenStr, expiresAt)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("build the token secret for %q: %w", bootstrapKubeconfig.Name, err)
	}

	if expired != nil {
		tokenSecretObj.ResourceVersion = expired.ResourceVersion
		err = r.Update(ctx, tokenSecretObj)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("replace the expired token secret for %q: %w", bootstrapKubeconfig.Name, err)
		}
		return tokenStr, expiresAt, nil
	}

	err = r.Create(ctx, tokenSecretObj)
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return "", time.Time{}, fmt.Errorf("create the token secret for %q: %w", bootstrapKubeconfig.Name, err)
	}

	return tokenStr, expiresAt, nil
}

// ensureCredentialSecret creates the credential Secret. One that already
// exists is kept only if this object controls it, and is updated when its
// content differs from desired. A Secret owned by anything else is never used,
// because its content did not come from this controller.
func (r *BootstrapKubeconfigReconciler) ensureCredentialSecret(ctx context.Context, bootstrapKubeconfig *infrastructurev1beta1.BootstrapKubeconfig, desired *corev1.Secret) (*corev1.Secret, error) {
	err := r.Create(ctx, desired)
	if err == nil {
		return desired, nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("create the credential secret for %q: %w", bootstrapKubeconfig.Name, err)
	}

	existing := &corev1.Secret{}
	err = r.APIReader.Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if err != nil {
		return nil, fmt.Errorf("get the existing credential secret for %q: %w", bootstrapKubeconfig.Name, err)
	}

	if !metav1.IsControlledBy(existing, bootstrapKubeconfig) {
		return nil, fmt.Errorf("credential secret %q already exists and is not controlled by %q", existing.Name, bootstrapKubeconfig.Name)
	}

	if maps.EqualFunc(existing.Data, desired.Data, bytes.Equal) {
		return existing, nil
	}

	existing.Data = desired.Data
	err = r.Update(ctx, existing)
	if err != nil {
		return nil, fmt.Errorf("update the credential secret for %q: %w", bootstrapKubeconfig.Name, err)
	}

	return existing, nil
}

// tokenFromSecret reads the token string and expiry back out of an existing
// bootstrap token Secret.
func tokenFromSecret(tokenID string, secret *corev1.Secret) (string, time.Time, error) {
	tokenSecret := string(secret.Data[bootstrapapi.BootstrapTokenSecretKey])
	if tokenSecret == "" {
		return "", time.Time{}, fmt.Errorf("token secret %q has no %q", secret.Name, bootstrapapi.BootstrapTokenSecretKey)
	}

	expiration := string(secret.Data[bootstrapapi.BootstrapTokenExpirationKey])
	expiresAt, err := time.Parse(time.RFC3339, expiration)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("parse the expiration %q of token secret %q: %w", expiration, secret.Name, err)
	}

	return tokenID + "." + tokenSecret, expiresAt, nil
}

// resolveEndpoint returns the apiserver URL, the TLS server name and the base64
// encoded CA for the rendered kubeconfig. The spec wins, then the controller
// override, then a URL derived from the namespace label. The CA falls back to
// the cluster root CA. Only a derived URL gets a TLS server name, the others
// are dialed as written.
func (r *BootstrapKubeconfigReconciler) resolveEndpoint(ctx context.Context, bootstrapKubeconfig *infrastructurev1beta1.BootstrapKubeconfig) (apiServer, tlsServerName, caData string, err error) {
	apiServer = bootstrapKubeconfig.Spec.APIServer
	if apiServer == "" {
		apiServer = r.APIServerURL
	}
	if apiServer == "" && r.CustomerFQDNLabel != "" {
		apiServer, err = r.deriveAPIServerURL(ctx, bootstrapKubeconfig.Namespace)
		if err != nil {
			return "", "", "", err
		}
		tlsServerName = derivedAPIServerTLSServerName
	}
	if apiServer == "" {
		return "", "", "", errors.New("no apiserver URL: set spec.apiServer, --bootstrap-apiserver-url or --customer-fqdn-label")
	}

	caData = bootstrapKubeconfig.Spec.CertificateAuthorityData
	if caData == "" {
		rootCA := &corev1.ConfigMap{}
		key := types.NamespacedName{Namespace: metav1.NamespaceSystem, Name: rootCAConfigMapName}
		err = r.APIReader.Get(ctx, key, rootCA)
		if err != nil {
			return "", "", "", fmt.Errorf("get the cluster CA from configmap %q: %w", key, err)
		}
		pem := rootCA.Data[rootCAConfigMapKey]
		if pem == "" {
			return "", "", "", fmt.Errorf("configmap %q has no %q", key, rootCAConfigMapKey)
		}
		caData = b64.StdEncoding.EncodeToString([]byte(pem))
	}

	return apiServer, tlsServerName, caData, nil
}

// deriveAPIServerURL builds the apiserver URL from the customer FQDN in the
// CustomerFQDNLabel label of the namespace. The FQDN is read from the
// Namespace object only, since a tenant can create objects inside its own
// namespace.
func (r *BootstrapKubeconfigReconciler) deriveAPIServerURL(ctx context.Context, namespace string) (string, error) {
	ns := &corev1.Namespace{}
	err := r.APIReader.Get(ctx, types.NamespacedName{Name: namespace}, ns)
	if err != nil {
		return "", fmt.Errorf("get namespace %q: %w", namespace, err)
	}

	fqdn := ns.Labels[r.CustomerFQDNLabel]
	if fqdn == "" {
		return "", fmt.Errorf("namespace %q has no value for the label %q", namespace, r.CustomerFQDNLabel)
	}

	// The FQDN is read from a label, so it is checked before it can shape the
	// URL the agent connects to.
	fqdnErrs := validation.IsDNS1123Subdomain(fqdn)
	if len(fqdnErrs) > 0 {
		return "", fmt.Errorf("namespace %q has an invalid value %q for the label %q: %s", namespace, fqdn, r.CustomerFQDNLabel, strings.Join(fqdnErrs, "; "))
	}

	host := strings.ReplaceAll(r.APIServerHostTemplate, customerFQDNPlaceholder, fqdn)
	return fmt.Sprintf("%s://%s:%d", infrastructurev1beta1.APIServerURLScheme, host, apiServerPort), nil
}

// renderBootstrapKubeconfig turns a bootstrap token into the kubeconfig bytes a
// host uses to request its certificate. The CA data arrives base64 encoded and
// is decoded here, because the encoder encodes it again on the way out. An
// empty tlsServerName leaves the cluster's tls-server-name unset.
func renderBootstrapKubeconfig(tokenStr string, bootstrapKubeconfig *infrastructurev1beta1.BootstrapKubeconfig, tlsServerName string) ([]byte, error) {
	bootstrapKubeconfigData, err := bootstraptoken.GenerateBootstrapKubeconfigFromBootstrapToken(tokenStr, bootstrapKubeconfig)
	if err != nil {
		return nil, fmt.Errorf("render the kubeconfig for %q: %w", bootstrapKubeconfig.Name, err)
	}

	caData := bootstrapKubeconfigData.Clusters[infrastructurev1beta1.DefaultClusterName].CertificateAuthorityData
	decodedCAData, err := b64.StdEncoding.DecodeString(string(caData))
	if err != nil {
		return nil, fmt.Errorf("decode the CA data for %q: %w", bootstrapKubeconfig.Name, err)
	}

	bootstrapKubeconfigData.Clusters[infrastructurev1beta1.DefaultClusterName].CertificateAuthorityData = decodedCAData
	bootstrapKubeconfigData.Clusters[infrastructurev1beta1.DefaultClusterName].TLSServerName = tlsServerName
	encoded, err := runtime.Encode(clientcmdlatest.Codec, bootstrapKubeconfigData)
	if err != nil {
		return nil, fmt.Errorf("encode the kubeconfig for %q: %w", bootstrapKubeconfig.Name, err)
	}

	return encoded, nil
}

// credentialSecret builds the Secret holding this object's credential. The
// BootstrapKubeconfig owns it, so deleting the object deletes the credential
// with it.
func (r *BootstrapKubeconfigReconciler) credentialSecret(bootstrapKubeconfig *infrastructurev1beta1.BootstrapKubeconfig, kubeconfig []byte) (*corev1.Secret, error) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      bootstrapKubeconfig.Name + credentialSecretSuffix,
			Namespace: bootstrapKubeconfig.Namespace,
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			credentialSecretKubeconfigKey: kubeconfig,
		},
	}

	err := controllerutil.SetControllerReference(bootstrapKubeconfig, secret, r.Scheme)
	if err != nil {
		return nil, fmt.Errorf("set the owner of the credential secret for %q: %w", bootstrapKubeconfig.Name, err)
	}

	return secret, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *BootstrapKubeconfigReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrastructurev1beta1.BootstrapKubeconfig{}).
		Complete(r)
}
