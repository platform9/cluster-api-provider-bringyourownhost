// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/registration"
	agentversion "github.com/platform9/cluster-api-provider-bringyourownhost/agent/version"
	"github.com/platform9/cluster-api-provider-bringyourownhost/cmd/byohctl/version"
)

func TestCheckAgentVersion(t *testing.T) {
	// same format as byoh-hostagent --version
	output := func(v string) string {
		return fmt.Sprintf("byoh-hostagent version: %#v\n", agentversion.Info{GitVersion: v})
	}

	assert.NoError(t, checkAgentVersion(output(version.GetVersion())))
	for _, v := range []string{"", "v0.0.1", version.GetVersion() + "-dirty"} {
		assert.Error(t, checkAgentVersion(output(v)), v)
	}
}

func TestRehome(t *testing.T) {
	const (
		hostIdentity        = "byoh:host:default:w1-b4jtc"
		bootstrapKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: new
  cluster: {server: "https://10.0.0.1:6443"}
contexts:
- name: new
  context: {cluster: new, user: new}
current-context: new
users:
- name: new
  user: {token: abcdef.0123456789abcdef}
`
	)

	setup := func(t *testing.T) (byohDir, confDir, kubeconfig string) {
		byohDir, confDir = t.TempDir(), t.TempDir()
		state := `{"phase":"issued","bootstrapTokenID":"abc123","identity":"` + hostIdentity + `"}`
		require.NoError(t, os.WriteFile(filepath.Join(byohDir, registration.StateFileName), []byte(state), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(byohDir, registration.PrivateKeyFileName), []byte("old key"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(byohDir, "config"), []byte("not a kubeconfig"), 0o600))
		kubeconfig = filepath.Join(t.TempDir(), "kubeconfig.yaml")
		require.NoError(t, os.WriteFile(kubeconfig, []byte(bootstrapKubeconfig), 0o600))
		return byohDir, confDir, kubeconfig
	}

	t.Run("keeps the identity and swaps the credential", func(t *testing.T) {
		byohDir, confDir, kubeconfig := setup(t)
		var actions []string

		got, err := rehome(byohDir, confDir, kubeconfig, func(a string) error { actions = append(actions, a); return nil })

		require.NoError(t, err)
		assert.Equal(t, hostIdentity, got)
		assert.Equal(t, []string{"stop", "start"}, actions)

		rehomeFile, err := os.ReadFile(filepath.Join(byohDir, registration.RehomeIdentityFileName))
		require.NoError(t, err)
		assert.Equal(t, hostIdentity+"\n", string(rehomeFile))

		conf, err := os.ReadFile(filepath.Join(confDir, "bootstrap-kubeconfig.yaml"))
		require.NoError(t, err)
		assert.Equal(t, bootstrapKubeconfig, string(conf))

		for _, name := range []string{"config", registration.PrivateKeyFileName, registration.StateFileName} {
			assert.NoFileExists(t, filepath.Join(byohDir, name))
		}
	})

	t.Run("leaves the agent alone when the bootstrap kubeconfig can't be loaded", func(t *testing.T) {
		byohDir, confDir, kubeconfig := setup(t)
		require.NoError(t, os.WriteFile(kubeconfig, []byte("not a kubeconfig"), 0o600))

		for _, path := range []string{kubeconfig, kubeconfig + ".missing"} {
			called := false

			_, err := rehome(byohDir, confDir, path, func(string) error { called = true; return nil })

			require.Error(t, err)
			assert.False(t, called)
			assert.FileExists(t, filepath.Join(byohDir, registration.StateFileName))
			assert.NoFileExists(t, filepath.Join(confDir, "bootstrap-kubeconfig.yaml"))
		}
	})

	t.Run("refuses a host with no identity and leaves the agent alone", func(t *testing.T) {
		byohDir, confDir := t.TempDir(), t.TempDir()
		called := false

		_, err := rehome(byohDir, confDir, "unused", func(string) error { called = true; return nil })

		assert.Error(t, err)
		assert.False(t, called)
	})
}
