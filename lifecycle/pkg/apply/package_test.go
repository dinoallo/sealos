// Copyright 2026 sealos.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/utils/iputils"
)

func TestPackageRegistryHostsCommandsDoNotRequireSealctl(t *testing.T) {
	add := packageRegistryHostsAddCommand("192.0.2.10", "sealos.hub")
	remove := packageRegistryHostsDeleteCommand("sealos.hub")

	for _, command := range []string{add, remove} {
		require.NotContains(t, command, "sealctl")
		require.Contains(t, command, "/etc/hosts")
	}
	require.Contains(t, add, "printf '%s %s # %s\\n' '192.0.2.10' 'sealos.hub' \"$marker\"")
	require.Contains(t, remove, "sealos-package-registry:sealos.hub")
	require.NotContains(t, strings.ReplaceAll(remove, "sealos-package-registry:sealos.hub", ""), "192.0.2.10")
}

func newPackageRunCommand(t *testing.T, flags ...string) (*cobra.Command, *RunArgs) {
	t.Helper()
	cmd := &cobra.Command{Use: "mock"}
	runArgs := &RunArgs{Cluster: &Cluster{}, SSH: &SSH{}}
	runArgs.RegisterFlags(cmd.Flags())
	require.NoError(t, cmd.Flags().Parse(flags))
	return cmd, runArgs
}

func TestNewPackageRunnerFromArgsIgnoresClusterPhase(t *testing.T) {
	rootDir := t.TempDir()
	prevRuntimeRoot := constants.DefaultRuntimeRootDir
	constants.DefaultRuntimeRootDir = rootDir
	t.Cleanup(func() { constants.DefaultRuntimeRootDir = prevRuntimeRoot })

	clusterDir := filepath.Join(rootDir, "pkg-failed")
	require.NoError(t, os.MkdirAll(clusterDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(clusterDir, "Clusterfile"), []byte(`apiVersion: apps.sealos.io/v1beta1
kind: Cluster
metadata:
  creationTimestamp: "2026-12-21T08:39:10Z"
  name: pkg-failed
spec:
  hosts:
  - ips: ["192.0.2.10:22"]
    roles: [master, amd64]
status:
  phase: ClusterFailed
`), 0o600))

	cmd, runArgs := newPackageRunCommand(t, "--package", "--cluster", "pkg-failed")
	runner, err := NewPackageRunnerFromArgs(cmd, runArgs, []string{"ghcr.io/example/helm:v3.16.2"})
	require.NoError(t, err)
	require.Equal(t, []string{"192.0.2.10:22"}, runner.Cluster.GetAllIPS())
}

func TestNewPackageRunnerFromArgsTargetsClusterfileHosts(t *testing.T) {
	rootDir := t.TempDir()
	prevRuntimeRoot := constants.DefaultRuntimeRootDir
	constants.DefaultRuntimeRootDir = rootDir
	t.Cleanup(func() { constants.DefaultRuntimeRootDir = prevRuntimeRoot })

	clusterDir := filepath.Join(rootDir, "pkg-target")
	require.NoError(t, os.MkdirAll(clusterDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(clusterDir, "Clusterfile"), []byte(`apiVersion: apps.sealos.io/v1beta1
kind: Cluster
metadata:
  creationTimestamp: "2026-12-21T08:39:10Z"
  name: pkg-target
spec:
  hosts:
  - ips: ["192.0.2.10:22"]
    roles: [master, amd64]
  - ips: ["192.0.2.11:22"]
    roles: [node, amd64]
  ssh:
    pk: /tmp/id_ed25519_pkg_target
    port: 22
    user: root
status:
  phase: ClusterSuccess
`), 0o600))
	image := "ghcr.io/example/helm:v3.16.2"

	t.Run("without hosts the package targets the named cluster", func(t *testing.T) {
		cmd, runArgs := newPackageRunCommand(t, "--package", "--cluster", "pkg-target")
		runner, err := NewPackageRunnerFromArgs(cmd, runArgs, []string{image})
		require.NoError(t, err)
		require.Equal(t, "pkg-target", runner.Cluster.Name)
		require.Equal(t, []string{"192.0.2.10:22", "192.0.2.11:22"}, runner.Cluster.GetAllIPS())
		require.Equal(t, "/tmp/id_ed25519_pkg_target", runner.Cluster.Spec.SSH.Pk)
		require.Equal(t, "root", runner.Cluster.Spec.SSH.User)
	})

	t.Run("explicit hosts replace the named cluster", func(t *testing.T) {
		// Port 1 refuses the SSH connection, so the arch probe falls back to amd64.
		cmd, runArgs := newPackageRunCommand(t, "--package", "--cluster", "pkg-target", "--masters", "127.0.0.1:1")
		runner, err := NewPackageRunnerFromArgs(cmd, runArgs, []string{image})
		require.NoError(t, err)
		require.Equal(t, []string{"127.0.0.1:1"}, runner.Cluster.GetAllIPS())
		require.NotEqual(t, "/tmp/id_ed25519_pkg_target", runner.Cluster.Spec.SSH.Pk)
	})

	t.Run("without a cluster file the package targets the local host", func(t *testing.T) {
		addr, _ := iputils.ListLocalHostAddrs()
		cmd, runArgs := newPackageRunCommand(t, "--package", "--cluster", "pkg-missing")
		runner, err := NewPackageRunnerFromArgs(cmd, runArgs, []string{image})
		require.NoError(t, err)
		require.Equal(t, []string{iputils.LocalIP(addr) + ":22"}, runner.Cluster.GetAllIPS())
	})
}
