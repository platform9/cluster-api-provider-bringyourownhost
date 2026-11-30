// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

// nolint: testpackage
package e2e

import (
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	certv1 "k8s.io/api/certificates/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func TestNewHostCSR(t *testing.T) {
	organization := []string{"byoh:hosts", "byoh:hosts:tenant-a"}

	csr, keyPEM, err := newHostCSR("byoh-csr-tenant-a-x", "byoh:host:tenant-a:host-1.abcde", organization, 31536000)
	require.NoError(t, err)

	block, _ := pem.Decode(csr.Spec.Request)
	require.NotNil(t, block)
	request, err := x509.ParseCertificateRequest(block.Bytes)
	require.NoError(t, err)
	assert.Equal(t, "byoh:host:tenant-a:host-1.abcde", request.Subject.CommonName)
	assert.Equal(t, organization, request.Subject.Organization)

	assert.Equal(t, certv1.KubeAPIServerClientSignerName, csr.Spec.SignerName)
	assert.Equal(t, []certv1.KeyUsage{certv1.UsageClientAuth}, csr.Spec.Usages)
	require.NotNil(t, csr.Spec.ExpirationSeconds)
	assert.Equal(t, int32(31536000), *csr.Spec.ExpirationSeconds)

	keyBlock, _ := pem.Decode(keyPEM)
	require.NotNil(t, keyBlock)
	key, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes)
	require.NoError(t, err)
	assert.Equal(t, key.Public(), request.PublicKey, "the key belongs to the request")
}

func TestHostRESTConfig(t *testing.T) {
	admin := &rest.Config{
		Host:        "https://127.0.0.1:6443",
		BearerToken: "admin-token",
		Username:    "admin",
		Password:    "admin-password",
		Impersonate: rest.ImpersonationConfig{UserName: "someone"},
		TLSClientConfig: rest.TLSClientConfig{
			ServerName: "kubernetes",
			CAData:     []byte("ca"),
			CertData:   []byte("admin-cert"),
			KeyData:    []byte("admin-key"),
		},
	}

	got := hostRESTConfig(admin, []byte("host-cert"), []byte("host-key"))

	want := &rest.Config{
		Host: "https://127.0.0.1:6443",
		TLSClientConfig: rest.TLSClientConfig{
			ServerName: "kubernetes",
			CAData:     []byte("ca"),
			CertData:   []byte("host-cert"),
			KeyData:    []byte("host-key"),
		},
	}
	assert.Equal(t, want, got)
}

func TestCertificateFromKubeconfig(t *testing.T) {
	newKubeconfig := func(certData, keyData []byte) []byte {
		config := clientcmdapi.NewConfig()
		config.Clusters["cluster"] = &clientcmdapi.Cluster{Server: "https://127.0.0.1:6443"}
		config.AuthInfos["host"] = &clientcmdapi.AuthInfo{
			ClientCertificateData: certData,
			ClientKeyData:         keyData,
		}
		config.Contexts["default"] = &clientcmdapi.Context{Cluster: "cluster", AuthInfo: "host"}
		config.CurrentContext = "default"
		out, err := clientcmd.Write(*config)
		require.NoError(t, err)

		return out
	}

	t.Run("kubeconfig with certificate and key", func(t *testing.T) {
		certPEM, keyPEM, err := certificateFromKubeconfig(newKubeconfig([]byte("cert"), []byte("key")))
		require.NoError(t, err)
		assert.Equal(t, []byte("cert"), certPEM)
		assert.Equal(t, []byte("key"), keyPEM)
	})

	t.Run("kubeconfig without certificate", func(t *testing.T) {
		_, _, err := certificateFromKubeconfig(newKubeconfig(nil, []byte("key")))
		require.ErrorIs(t, err, errNoClientCertificate)
		assert.NotErrorIs(t, err, errNoClientKey)
	})

	t.Run("kubeconfig without key", func(t *testing.T) {
		_, _, err := certificateFromKubeconfig(newKubeconfig([]byte("cert"), nil))
		require.ErrorIs(t, err, errNoClientKey)
		assert.NotErrorIs(t, err, errNoClientCertificate)
	})

	t.Run("kubeconfig without a certificate and a key", func(t *testing.T) {
		_, _, err := certificateFromKubeconfig(newKubeconfig(nil, nil))
		require.ErrorIs(t, err, errNoClientCertificate)
		assert.ErrorIs(t, err, errNoClientKey)
	})

	t.Run("kubeconfig whose current context is missing", func(t *testing.T) {
		_, _, err := certificateFromKubeconfig([]byte("apiVersion: v1\nkind: Config\ncurrent-context: gone\n"))
		var notFound *contextNotFoundError
		require.ErrorAs(t, err, &notFound)
		assert.Equal(t, "gone", notFound.Name)
	})

	t.Run("text that is not a kubeconfig", func(t *testing.T) {
		_, _, err := certificateFromKubeconfig([]byte("cat: no such file"))
		require.Error(t, err)
	})
}
