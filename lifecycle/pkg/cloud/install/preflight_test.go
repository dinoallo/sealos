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
	commands        []Command
}

func (r *preflightRunner) Run(_ context.Context, command Command) error {
	r.commands = append(r.commands, command)
	return nil
}

func (r *preflightRunner) Output(_ context.Context, command Command) ([]byte, error) {
	r.commands = append(r.commands, command)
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

func TestFirstMasterUsesPortFromMasters(t *testing.T) {
	host, port, ok := firstMaster("192.0.2.10:2222", 22)
	require.True(t, ok)
	require.Equal(t, "192.0.2.10", host)
	require.Equal(t, uint16(2222), port)

	host, port, ok = firstMaster("192.0.2.10", 2222)
	require.True(t, ok)
	require.Equal(t, "192.0.2.10", host)
	require.Equal(t, uint16(2222), port)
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
