// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudinit_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/cloudinit"
	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/cloudinit/cloudinitfakes"
	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/registration"
)

// A file that fails to render stops the bootstrap with a TemplateError that
// names the file, and nothing is written or run after it.
func TestScriptExecutor_Execute_TemplateError(t *testing.T) {
	t.Parallel()

	const (
		path   = "/run/kubeadm/kubeadm-join-config.yaml"
		token  = "abcdef.0123456789abcdef"
		script = `write_files:
- path: ` + path + `
  content: |
    token: ` + token + `
    node-ip: '{{ .NodeIPv6 }}'
runCmd:
- kubeadm join --config ` + path
	)

	fileWriter := &cloudinitfakes.FakeIFileWriter{}
	cmdRunner := &cloudinitfakes.FakeICmdRunner{}
	err := cloudinit.ScriptExecutor{
		WriteFilesExecutor: fileWriter,
		RunCmdExecutor:     cmdRunner,
		// A host that never registered has no node IPs, so .NodeIPv6 fails.
		ParseTemplateExecutor: cloudinit.TemplateParser{Template: registration.HostInfo{}},
	}.Execute(t.Context(), script)

	var templateErr *cloudinit.TemplateError
	require.ErrorAs(t, err, &templateErr)
	assert.Equal(t, path, templateErr.Path)
	var nodeIPErr *registration.NodeIPError
	assert.ErrorAs(t, err, &nodeIPErr, "the node-IP error survives both wrappings")
	assert.NotContains(t, err.Error(), token)
	assert.Zero(t, fileWriter.WriteToFileCallCount(), "nothing is written once a file fails to render")
	assert.Zero(t, cmdRunner.RunCmdCallCount(), "no command runs once a file fails to render")
}
