// Copyright © 2026 sealos.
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

package install

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/labring/sealos/pkg/distribution"
	"github.com/stretchr/testify/require"
)

type preflightRunner struct {
	diskAvailableKB string
	unreachable     map[string]bool
	commands        []Command
}

func (r *preflightRunner) Run(_ context.Context, command Command) error {
	r.commands = append(r.commands, command)
	if r.unreachable[sshTarget(command)] {
		return fmt.Errorf("ssh: connect to host %s: connection refused", sshTarget(command))
	}
	return nil
}

func (r *preflightRunner) Output(_ context.Context, command Command) ([]byte, error) {
	r.commands = append(r.commands, command)
	if r.unreachable[sshTarget(command)] {
		return nil, fmt.Errorf("ssh: connect to host %s: connection refused", sshTarget(command))
	}
	text := command.String()
	switch {
	case strings.Contains(text, "df -Pk"):
		return []byte(fmt.Sprintf("Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 100000000 1000 %s 2%% /\n", r.diskAvailableKB)), nil
	case strings.Contains(text, "ss -ltn"):
		return []byte("LISTEN 0 128 0.0.0.0:22 0.0.0.0:*\n"), nil
	case strings.Contains(text, "systemctl is-active containerd"):
		return []byte("active\n"), nil
	case strings.Contains(text, "curl -fsS"):
		return []byte("ok\n"), nil
	default:
		return nil, fmt.Errorf("unexpected command: %s", text)
	}
}

func TestPreflightPasses(t *testing.T) {
	manifest := &distribution.Manifest{Name: "platform", Version: "v0.1.0"}
	cfg := DefaultConfig()
	cfg.Masters = "192.0.2.10:22"
	cfg.CloudDomain = ""
	cfg.SSHKey = "/root/.ssh/id_rsa"
	runner := &preflightRunner{diskAvailableKB: "90000000"}
	installer := &Installer{Config: cfg, Runner: runner}
	checks, err := installer.Preflight(context.Background(), manifest, nil)
	require.NoError(t, err)
	require.Len(t, checks, 7)
	for _, check := range checks {
		require.Equal(t, PreflightOK, check.Status, check.Name)
	}
}

func TestPreflightReportsLowDisk(t *testing.T) {
	manifest := &distribution.Manifest{Name: "platform", Version: "v0.1.0"}
	cfg := DefaultConfig()
	cfg.Masters = "192.0.2.10:22"
	cfg.CloudDomain = ""
	cfg.SSHKey = "/root/.ssh/id_rsa"
	runner := &preflightRunner{diskAvailableKB: "1000"}
	installer := &Installer{Config: cfg, Runner: runner}
	checks, err := installer.Preflight(context.Background(), manifest, nil)
	require.NoError(t, err)
	found := false
	for _, check := range checks {
		if check.Name == "disk" {
			found = true
			require.Equal(t, PreflightFail, check.Status)
		}
	}
	require.True(t, found)
}

func TestPreflightSkipsSSHWithoutKey(t *testing.T) {
	manifest := &distribution.Manifest{Name: "platform", Version: "v0.1.0"}
	cfg := DefaultConfig()
	cfg.Masters = "192.0.2.10:22"
	cfg.CloudDomain = ""
	cfg.SSHKey = ""
	runner := &preflightRunner{}
	installer := &Installer{Config: cfg, Runner: runner}
	checks, err := installer.Preflight(context.Background(), manifest, nil)
	require.NoError(t, err)
	require.Len(t, checks, 3)
	require.Equal(t, PreflightSkip, checks[2].Status)
}

func TestValidateForManifestCloudDomain(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Masters = "192.0.2.10"
	cfg.CloudDomain = ""
	require.ErrorContains(t, cfg.Validate(), "cloud domain is required")
	require.NoError(t, cfg.ValidateForManifest(&distribution.Manifest{Name: "platform"}))
	require.ErrorContains(t, cfg.ValidateForManifest(&distribution.Manifest{Name: "cloud"}), "cloud domain is required")
	cfg.CloudDomain = "cloud.example.com"
	require.NoError(t, cfg.ValidateForManifest(&distribution.Manifest{Name: "cloud"}))
}

// sshTarget returns the host of the ssh destination in command, if any.
func sshTarget(command Command) string {
	for _, arg := range command.Args {
		if user, host, ok := strings.Cut(arg, "@"); ok && user != "" {
			return host
		}
	}
	return ""
}

// sshArgsFor returns the arguments of the ssh command aimed at host.
func sshArgsFor(runner *preflightRunner, host string) []string {
	for _, command := range runner.commands {
		if command.Name == "ssh" && sshTarget(command) == host {
			return command.Args
		}
	}
	return nil
}

func checkNamed(checks []PreflightCheck, name string) *PreflightCheck {
	for index := range checks {
		if checks[index].Name == name {
			return &checks[index]
		}
	}
	return nil
}

func TestListTargetsExpandsPortsAndRanges(t *testing.T) {
	targets, err := listTargets("192.0.2.10:2222,192.0.2.11", 22)
	require.NoError(t, err)
	require.Equal(t, []hostPort{{host: "192.0.2.10", port: 2222}, {host: "192.0.2.11", port: 22}}, targets)

	targets, err = listTargets("192.0.2.10", 0)
	require.NoError(t, err)
	require.Equal(t, []hostPort{{host: "192.0.2.10", port: DefaultSSHPort}}, targets)

	targets, err = listTargets("192.0.2.10-192.0.2.11", 2222)
	require.NoError(t, err)
	require.Equal(t, []hostPort{{host: "192.0.2.10", port: 2222}, {host: "192.0.2.11", port: 2222}}, targets)

	_, err = listTargets("192.0.2.10:ssh", 22)
	require.ErrorContains(t, err, "invalid port")

	_, _, err = hostLists("192.0.2.10", "192.0.2.11,192.0.2.10", 22)
	require.ErrorContains(t, err, "node 192.0.2.10 is also listed as a master")

	_, _, err = hostLists("192.0.2.10", "node-a", 22)
	require.ErrorContains(t, err, "invalid nodes")
}

func TestPreflightChecksEveryWorker(t *testing.T) {
	manifest := &distribution.Manifest{Name: "platform", Version: "v0.1.0"}
	cfg := DefaultConfig()
	cfg.Masters = "192.0.2.10:22"
	cfg.Nodes = "192.0.2.11,192.0.2.12:2222"
	cfg.SSHKey = "/root/.ssh/id_rsa"
	runner := &preflightRunner{diskAvailableKB: "90000000"}
	installer := &Installer{Config: cfg, Runner: runner}
	checks, err := installer.Preflight(context.Background(), manifest, nil)
	require.NoError(t, err)
	// configuration, manifest, ssh, disk, ports, containerd, registry + 2 per worker
	require.Len(t, checks, 11)
	for _, check := range checks {
		require.Equal(t, PreflightOK, check.Status, check.Name)
	}
	for _, name := range []string{"ssh(192.0.2.11)", "disk(192.0.2.11)", "ssh(192.0.2.12)", "disk(192.0.2.12)"} {
		require.NotNil(t, checkNamed(checks, name), name)
	}
	require.Contains(t, sshArgsFor(runner, "192.0.2.11"), "-p")
	require.Contains(t, sshArgsFor(runner, "192.0.2.11"), "22")
	require.Contains(t, sshArgsFor(runner, "192.0.2.12"), "2222")
	args := sshArgsFor(runner, "192.0.2.12")
	require.Equal(t, []string{"root@192.0.2.12", "--", "true"}, args[len(args)-3:])
	require.Contains(t, args, "StrictHostKeyChecking=accept-new")
	// ports and services are only probed on the first master
	for _, command := range runner.commands {
		if text := command.String(); strings.Contains(text, "ss -ltn") || strings.Contains(text, "curl -fsS") {
			require.Equal(t, "192.0.2.10", sshTarget(command), text)
		}
	}
}

func TestPreflightReportsUnreachableWorkerAndContinues(t *testing.T) {
	manifest := &distribution.Manifest{Name: "platform", Version: "v0.1.0"}
	cfg := DefaultConfig()
	cfg.Masters = "192.0.2.10"
	cfg.Nodes = "192.0.2.11,192.0.2.12,192.0.2.13"
	cfg.SSHKey = "/root/.ssh/id_rsa"
	runner := &preflightRunner{diskAvailableKB: "90000000", unreachable: map[string]bool{"192.0.2.12": true}}
	installer := &Installer{Config: cfg, Runner: runner}
	checks, err := installer.Preflight(context.Background(), manifest, nil)
	require.NoError(t, err)
	require.Equal(t, PreflightFail, checkNamed(checks, "ssh(192.0.2.12)").Status)
	require.Contains(t, checkNamed(checks, "ssh(192.0.2.12)").Message, "connection refused")
	require.Nil(t, checkNamed(checks, "disk(192.0.2.12)"))
	require.Equal(t, PreflightOK, checkNamed(checks, "ssh(192.0.2.11)").Status)
	require.Equal(t, PreflightOK, checkNamed(checks, "ssh(192.0.2.13)").Status)
	require.Equal(t, PreflightOK, checkNamed(checks, "disk(192.0.2.13)").Status)
}

func TestPreflightRejectsMasterListedAsWorker(t *testing.T) {
	manifest := &distribution.Manifest{Name: "platform", Version: "v0.1.0"}
	cfg := DefaultConfig()
	cfg.Masters = "192.0.2.10"
	cfg.Nodes = "192.0.2.10,192.0.2.11"
	cfg.SSHKey = "/root/.ssh/id_rsa"
	runner := &preflightRunner{}
	installer := &Installer{Config: cfg, Runner: runner}
	checks, err := installer.Preflight(context.Background(), manifest, nil)
	require.NoError(t, err)
	require.Equal(t, PreflightFail, checkNamed(checks, "configuration").Status)
	require.Equal(t, PreflightFail, checkNamed(checks, "ssh").Status)
	require.Contains(t, checkNamed(checks, "ssh").Message, "also listed as a master")
	require.Empty(t, runner.commands)
}

func TestInstallBootstrapAppliesProxy(t *testing.T) {
	manifest := &distribution.Manifest{
		Name:    "platform",
		Version: "v0.1.0",
		Packages: []distribution.DistributionPackage{
			{Ref: "kubernetes@v1.28.15", Remote: &distribution.Remote{Image: "ghcr.io/example/kubernetes:v1.28.15"}, DependsOn: []distribution.PackageDependency{}},
			{Ref: "cilium@v1.17.1", Remote: &distribution.Remote{Image: "ghcr.io/example/cilium:v1.17.1"}, DependsOn: []distribution.PackageDependency{{Slot: "kubernetes", Version: ">=v1.28 <v2"}}},
			{Ref: "app@v1.0.0", Remote: &distribution.Remote{Image: "ghcr.io/example/app:v1.0.0"}, DependsOn: []distribution.PackageDependency{{Slot: "kubernetes", Version: ">=v1.28 <v2"}}},
		},
	}
	cfg := DefaultConfig()
	cfg.DryRun = true
	cfg.Proxy = true
	cfg.Masters = "192.0.2.10"
	cfg.StateDir = t.TempDir()
	cfg.ConfigDir = t.TempDir()
	var output bytes.Buffer
	installer := &Installer{Config: cfg, Runner: &recordingRunner{}, Stdout: &output}
	require.NoError(t, installer.installBootstrap(context.Background(), manifest, t.TempDir()))
	require.Contains(t, output.String(), "ghcr.dockerproxy.net/example/app:v1.0.0")
	require.Contains(t, output.String(), "ghcr.dockerproxy.net/example/kubernetes:v1.28.15")
	require.NotContains(t, output.String(), "ghcr.io/example/app:v1.0.0")
}
