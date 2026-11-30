// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
	certv1 "k8s.io/api/certificates/v1"
	kerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// hostCertificateKeySize is the RSA key size of the host keys the specs create.
	hostCertificateKeySize = 2048
	// agentKubeconfigPath is where the host agent writes the kubeconfig that holds its certificate and key,
	// relative to the home directory of the user that runs the agent in the host container.
	agentKubeconfigPath = ".byoh/config"
	shellCommandFlag    = "-c"
)

// Errors that certificateFromKubeconfig returns when the kubeconfig lacks the data.
var (
	errNoClientCertificate = errors.New("kubeconfig has no client certificate data")
	errNoClientKey         = errors.New("kubeconfig has no client key data")
)

// contextNotFoundError reports that the current context of a kubeconfig names no context.
type contextNotFoundError struct {
	Name string
}

func (e *contextNotFoundError) Error() string {
	return fmt.Sprintf("kubeconfig has no context %q", e.Name)
}

// hostClients are the clients of one host. They send the certificate of the host and nothing else, so
// the API server sees the identity and groups of the certificate.
type hostClients struct {
	Client ctrlclient.Client
	Kube   kubernetes.Interface
}

// newHostCSR returns a client signer request for commonName with the given organizations, and the
// PEM encoded private key that the signed certificate belongs to.
func newHostCSR(name, commonName string, organization []string, lifetimeSeconds int32) (csr *certv1.CertificateSigningRequest, keyPEM []byte, err error) {
	key, err := rsa.GenerateKey(rand.Reader, hostCertificateKeySize)
	if err != nil {
		return nil, nil, fmt.Errorf("generate host key: %w", err)
	}

	template := x509.CertificateRequest{
		Subject: pkix.Name{
			CommonName:   commonName,
			Organization: organization,
		},
	}
	requestDER, err := x509.CreateCertificateRequest(rand.Reader, &template, key)
	if err != nil {
		return nil, nil, fmt.Errorf("create certificate request for %q: %w", commonName, err)
	}

	csr = &certv1.CertificateSigningRequest{}
	csr.Name = name
	csr.Spec = certv1.CertificateSigningRequestSpec{
		Request:           pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: requestDER}),
		SignerName:        certv1.KubeAPIServerClientSignerName,
		Usages:            []certv1.KeyUsage{certv1.UsageClientAuth},
		ExpirationSeconds: &lifetimeSeconds,
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	return csr, keyPEM, nil
}

// hostRESTConfig returns a config for the API server of adminConfig that authenticates with the given
// certificate and key. The admin credentials are left out, so a request cannot pass as the admin.
func hostRESTConfig(adminConfig *rest.Config, certPEM, keyPEM []byte) *rest.Config {
	return &rest.Config{
		Host: adminConfig.Host,
		TLSClientConfig: rest.TLSClientConfig{
			Insecure:   adminConfig.Insecure,
			ServerName: adminConfig.ServerName,
			CAFile:     adminConfig.CAFile,
			CAData:     adminConfig.CAData,
			CertData:   certPEM,
			KeyData:    keyPEM,
		},
	}
}

func newHostClients(adminConfig *rest.Config, certPEM, keyPEM []byte, options ctrlclient.Options) (*hostClients, error) {
	config := hostRESTConfig(adminConfig, certPEM, keyPEM)

	controllerClient, err := ctrlclient.New(config, options)
	if err != nil {
		return nil, fmt.Errorf("create client of the host: %w", err)
	}
	kube, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("create clientset of the host: %w", err)
	}

	return &hostClients{Client: controllerClient, Kube: kube}, nil
}

// agentCertificate returns the certificate and key from the kubeconfig of the agent in the container.
// An error means the agent has not written its certificate yet.
func agentCertificate(ctx context.Context, dockerClient *client.Client, containerID string) (certPEM, keyPEM []byte, err error) {
	exec, err := dockerClient.ExecCreate(ctx, containerID, client.ExecCreateOptions{
		AttachStdout: true,
		AttachStderr: true,
		Cmd:          []string{"/bin/sh", shellCommandFlag, `cat "${HOME}/` + agentKubeconfigPath + `"`},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create exec in container %s: %w", containerID, err)
	}

	attached, err := dockerClient.ExecAttach(ctx, exec.ID, client.ExecAttachOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("attach to exec in container %s: %w", containerID, err)
	}
	defer attached.Close()

	var stdout, stderr bytes.Buffer
	if _, err = stdcopy.StdCopy(&stdout, &stderr, attached.Reader); err != nil {
		return nil, nil, fmt.Errorf("read the agent kubeconfig of container %s: %w", containerID, err)
	}

	certPEM, keyPEM, err = certificateFromKubeconfig(stdout.Bytes())
	if err != nil {
		return nil, nil, fmt.Errorf("container %s (stderr %q): %w", containerID, stderr.String(), err)
	}

	return certPEM, keyPEM, nil
}

// certificateFromKubeconfig returns the client certificate and key of the user that the current
// context of the kubeconfig names. The kubeconfig is parsed without validation, because validation
// rejects a user with a key and no certificate before the data can be checked here.
func certificateFromKubeconfig(kubeconfig []byte) (certPEM, keyPEM []byte, err error) {
	config, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return nil, nil, fmt.Errorf("parse kubeconfig: %w", err)
	}

	kubeContext, found := config.Contexts[config.CurrentContext]
	if !found {
		return nil, nil, &contextNotFoundError{Name: config.CurrentContext}
	}
	authInfo, found := config.AuthInfos[kubeContext.AuthInfo]
	if !found {
		return nil, nil, fmt.Errorf("kubeconfig has no user %q", kubeContext.AuthInfo)
	}

	var problems []error
	if len(authInfo.ClientCertificateData) == 0 {
		problems = append(problems, errNoClientCertificate)
	}
	if len(authInfo.ClientKeyData) == 0 {
		problems = append(problems, errNoClientKey)
	}
	if len(problems) > 0 {
		return nil, nil, kerrors.NewAggregate(problems)
	}

	return authInfo.ClientCertificateData, authInfo.ClientKeyData, nil
}
