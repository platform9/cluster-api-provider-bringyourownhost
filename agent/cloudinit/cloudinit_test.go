// Copyright 2026 Platform9, Inc. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudinit_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/cloudinit"
	"github.com/platform9/cluster-api-provider-bringyourownhost/agent/cloudinit/cloudinitfakes"
)

// hostWithoutIPv6 stands in for a host whose agent found no IPv6 node address.
type hostWithoutIPv6 struct{}

func (hostWithoutIPv6) NodeIPv6() (string, error) {
	return "", errors.New("no IPv6 node address")
}

// A file that fails to render stops the bootstrap with a TemplateError, which
// names the file and the reason but not the file's content, so the reconciler
// can show it on the ByoHost.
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
		WriteFilesExecutor:    fileWriter,
		RunCmdExecutor:        cmdRunner,
		ParseTemplateExecutor: cloudinit.TemplateParser{Template: hostWithoutIPv6{}},
	}.Execute(t.Context(), script)

	var templateErr *cloudinit.TemplateError
	require.ErrorAs(t, err, &templateErr)
	assert.Equal(t, path, templateErr.Path)
	assert.ErrorContains(t, err, "error calling NodeIPv6: no IPv6 node address")
	assert.NotContains(t, err.Error(), token)
	assert.Zero(t, fileWriter.WriteToFileCallCount(), "nothing is written once a file fails to render")
	assert.Zero(t, cmdRunner.RunCmdCallCount(), "no command runs once a file fails to render")
}
