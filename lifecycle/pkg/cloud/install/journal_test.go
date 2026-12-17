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

package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/distribution"
	"github.com/stretchr/testify/require"
)

const (
	testContainerdImage = "ghcr.io/example/containerd:v1"
	testKubernetesImage = "ghcr.io/example/kubernetes:v1"
	testCiliumImage     = "ghcr.io/example/cilium:v1"
)

var bootstrapInspect = map[string]string{
	testContainerdImage:           `{"OCIv1":{"Config":{"Labels":{"init":"bash opt/sealos/package-init.sh","sealos.io/package-clean":"/opt/package-clean.sh"}}}}`,
	testKubernetesImage:           `{"OCIv1":{"Config":{"Labels":{"init":"bash opt/sealos/package-init.sh","sealos.io/package-clean":"/opt/package-clean.sh"}}}}`,
	testCiliumImage:               `{"OCIv1":{"Config":{"Labels":{"sealos.io/package-clean":"/opt/package-clean.sh"}}}}`,
	"ghcr.io/example/demo:v1.0.0": `{"OCIv1":{"Config":{"Labels":{"sealos.io/package-clean":"/opt/package-clean.sh"}}}}`,
}

// bootstrapRunner fakes the sealos commands of a bootstrap installation. The
// Kubernetes API becomes reachable once the Kubernetes image has run, and
// every image exposes the cleanup hook below hookRoot.
type bootstrapRunner struct {
	commands     []string
	failRun      string
	hookRoot     string
	apiReachable bool
}

func (r *bootstrapRunner) Run(_ context.Context, command Command) error {
	r.commands = append(r.commands, command.String())
	image := r.runningImage(command)
	if image == "" {
		return nil
	}
	if image == r.failRun {
		return fmt.Errorf("exit status 1")
	}
	if image == testKubernetesImage {
		r.apiReachable = true
	}
	return nil
}

func (r *bootstrapRunner) Output(_ context.Context, command Command) ([]byte, error) {
	if len(command.Args) == 0 {
		return nil, nil
	}
	switch command.Args[0] {
	case "inspect":
		return []byte(bootstrapInspect[command.Args[3]]), nil
	case "mount":
		return []byte(fmt.Sprintf(`[{"mountPoint":%q}]`, r.hookRoot)), nil
	}
	line := command.String()
	if !strings.Contains(line, "kubectl") {
		return nil, nil
	}
	if !r.apiReachable {
		return nil, errors.New("api unreachable")
	}
	switch {
	case strings.Contains(line, "daemonset cilium"):
		return []byte(`{"status":{"desiredNumberScheduled":1,"numberReady":1}}`), nil
	case strings.Contains(line, "get nodes"):
		return []byte("192.0.2.10   Ready    worker   5d   v1.28.15\n"), nil
	}
	return nil, nil
}

// runningImage returns the test image executed by a sealos run command.
func (r *bootstrapRunner) runningImage(command Command) string {
	if len(command.Args) == 0 || command.Args[0] != "run" {
		return ""
	}
	line := command.String()
	for image := range bootstrapInspect {
		if strings.Contains(line, image) {
			return image
		}
	}
	return ""
}

// ran reports whether the image was executed with sealos run.
func (r *bootstrapRunner) ran(image string) bool {
	for _, command := range r.commands {
		if strings.HasPrefix(command, "sealos run") && strings.Contains(command, image) {
			return true
		}
	}
	return false
}

func bootstrapManifest() *distribution.Manifest {
	return &distribution.Manifest{
		Name:    "platform",
		Version: "v1.0.0",
		Packages: []distribution.DistributionPackage{
			{Ref: "containerd@v1", Remote: &distribution.Remote{Image: testContainerdImage}, DependsOn: []distribution.PackageDependency{}},
			{Ref: "kubernetes@v1", Remote: &distribution.Remote{Image: testKubernetesImage}, DependsOn: []distribution.PackageDependency{{Slot: "containerd", Version: ">=v1 <v2"}}},
			{Ref: "cilium@v1", Remote: &distribution.Remote{Image: testCiliumImage}, DependsOn: []distribution.PackageDependency{{Slot: "kubernetes", Version: ">=v1 <v2"}}},
		},
	}
}

func bootstrapConfig(t *testing.T) Config {
	t.Helper()
	previousRoot := constants.DefaultRuntimeRootDir
	constants.DefaultRuntimeRootDir = t.TempDir()
	t.Cleanup(func() { constants.DefaultRuntimeRootDir = previousRoot })
	cfg := DefaultConfig()
	cfg.ClusterName = "platform-test"
	cfg.Masters = "192.0.2.10"
	cfg.StateDir = t.TempDir()
	cfg.ConfigDir = t.TempDir()
	return cfg
}

func newBootstrapRunner(t *testing.T, failRun string) *bootstrapRunner {
	t.Helper()
	hookRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(hookRoot, "opt"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hookRoot, "opt", "package-clean.sh"), []byte("#!/bin/sh\ntrue\n"), 0o755))
	return &bootstrapRunner{failRun: failRun, hookRoot: hookRoot}
}

func loadState(t *testing.T, cfg Config) *distribution.State {
	t.Helper()
	store, err := distribution.NewStateStore(cfg.StateDir, cfg.ClusterName)
	require.NoError(t, err)
	state, err := store.Load()
	require.NoError(t, err)
	return state
}

func packageByName(state *distribution.State, name string) distribution.InstalledPackage {
	for _, pkg := range state.Packages {
		if pkg.Name == name {
			return pkg
		}
	}
	return distribution.InstalledPackage{}
}

func failedBootstrapInstall(t *testing.T, cfg Config) *Installer {
	t.Helper()
	installer := &Installer{Config: cfg, Runner: newBootstrapRunner(t, testKubernetesImage), Stdout: io.Discard}
	require.ErrorContains(t, installer.Install(context.Background(), bootstrapManifest()), "exit status 1")
	return installer
}

func TestInstallJournalsProgressAndResumesWithoutRerunningInstalledDependencies(t *testing.T) {
	cfg := bootstrapConfig(t)
	manifest := bootstrapManifest()
	failedBootstrapInstall(t, cfg)

	// The target and the plan exist after the failure, with the exact progress
	// of every package and the hooks needed to reset the partial installation.
	state := loadState(t, cfg)
	require.Equal(t, "platform-test", state.Target.Cluster)
	require.Equal(t, "192.0.2.10", state.Target.Masters)
	require.Equal(t, manifest.Ref(), state.Distribution)
	containerd := packageByName(state, "containerd")
	require.Equal(t, distribution.PackageStatusInstalled, containerd.Status)
	require.NotNil(t, containerd.Cleanup)
	require.FileExists(t, filepath.Join(cfg.StateDir, "targets", cfg.ClusterName, containerd.Cleanup.Artifact))
	kubernetes := packageByName(state, "kubernetes")
	require.Equal(t, distribution.PackageStatusFailed, kubernetes.Status)
	require.Contains(t, kubernetes.Error, "exit status 1")
	require.NotNil(t, kubernetes.Cleanup)
	cilium := packageByName(state, "cilium")
	require.Equal(t, distribution.PackageStatusPlanned, cilium.Status)
	require.Nil(t, cilium.Cleanup)

	resuming := newBootstrapRunner(t, "")
	installer := &Installer{Config: cfg, Runner: resuming, Stdout: io.Discard}
	require.NoError(t, installer.Install(context.Background(), manifest))
	require.False(t, resuming.ran(testContainerdImage), "the completed containerd init must not run again")
	require.True(t, resuming.ran(testKubernetesImage))
	require.True(t, resuming.ran(testCiliumImage))

	state = loadState(t, cfg)
	for _, name := range []string{"containerd", "kubernetes", "cilium"} {
		pkg := packageByName(state, name)
		require.Equal(t, distribution.PackageStatusInstalled, pkg.Status, name)
		require.Empty(t, pkg.Error, name)
		require.NotNil(t, pkg.Cleanup, name)
	}
}

func TestResetAfterFailedInstallCleansStartedPackagesOnly(t *testing.T) {
	cfg := bootstrapConfig(t)
	failedBootstrapInstall(t, cfg)

	runner := &recordingRunner{}
	installer := &Installer{Config: cfg, Runner: runner, Stdout: io.Discard}
	require.NoError(t, installer.Reset(context.Background(), cfg.ClusterName))
	require.Len(t, runner.commands, 2)
	require.Contains(t, runner.commands[0], "SEALOS_PACKAGE_NAME=kubernetes")
	require.Contains(t, runner.commands[1], "SEALOS_PACKAGE_NAME=containerd")
	state := loadState(t, cfg)
	require.True(t, packageByName(state, "containerd").CleanupDone)
	require.True(t, packageByName(state, "kubernetes").CleanupDone)
	require.False(t, packageByName(state, "cilium").CleanupDone)

	// After the reset every package is installed again from scratch.
	reinstalling := newBootstrapRunner(t, "")
	installer = &Installer{Config: cfg, Runner: reinstalling, Stdout: io.Discard}
	require.NoError(t, installer.Install(context.Background(), bootstrapManifest()))
	require.True(t, reinstalling.ran(testContainerdImage))
	require.True(t, reinstalling.ran(testKubernetesImage))
}

func TestInstallRefusesIncompleteInitUnlessRetryFailed(t *testing.T) {
	cfg := bootstrapConfig(t)
	manifest := bootstrapManifest()
	desired, err := InstalledPackages(manifest, cfg.PackageMode, cfg.CiliumVersion)
	require.NoError(t, err)
	store, err := distribution.NewStateStore(cfg.StateDir, cfg.ClusterName)
	require.NoError(t, err)
	artifact, err := store.SaveCleanupArtifact("containerd@v1", []byte("#!/bin/sh\ntrue\n"))
	require.NoError(t, err)
	containerd := desired[0]
	containerd.Status = distribution.PackageStatusFailed
	containerd.Error = "boom"
	containerd.Cleanup = &distribution.CleanupHook{Path: "/opt/package-clean.sh", Artifact: artifact}
	require.NoError(t, store.Save(&distribution.State{Packages: []distribution.InstalledPackage{containerd}}))

	runner := newBootstrapRunner(t, "")
	installer := &Installer{Config: cfg, Runner: runner, Stdout: io.Discard}
	err = installer.Install(context.Background(), manifest)
	require.ErrorContains(t, err, "--retry-failed")
	require.ErrorContains(t, err, "containerd@v1")
	require.False(t, runner.ran(testContainerdImage))
	require.Equal(t, distribution.PackageStatusFailed, packageByName(loadState(t, cfg), "containerd").Status)

	cfg.RetryFailed = true
	runner = newBootstrapRunner(t, testKubernetesImage)
	installer = &Installer{Config: cfg, Runner: runner, Stdout: io.Discard}
	require.Error(t, installer.Install(context.Background(), manifest))
	require.True(t, runner.ran(testContainerdImage))
	require.Equal(t, distribution.PackageStatusInstalled, packageByName(loadState(t, cfg), "containerd").Status)
}

func TestBeginInstallKeepsProgressAndSupersededHooks(t *testing.T) {
	cfg := bootstrapConfig(t)
	manifest := bootstrapManifest()
	desired, err := InstalledPackages(manifest, cfg.PackageMode, cfg.CiliumVersion)
	require.NoError(t, err)
	store, err := distribution.NewStateStore(cfg.StateDir, cfg.ClusterName)
	require.NoError(t, err)
	supersededArtifact, err := store.SaveCleanupArtifact("containerd@v0", []byte("#!/bin/sh\ntrue\n"))
	require.NoError(t, err)
	failedArtifact, err := store.SaveCleanupArtifact("cilium@v1", []byte("#!/bin/sh\ntrue\n"))
	require.NoError(t, err)
	require.NoError(t, store.Save(&distribution.State{Packages: []distribution.InstalledPackage{
		{Name: "containerd", Version: "v0", Fingerprint: "sha256:old", Status: distribution.PackageStatusInstalled, Cleanup: &distribution.CleanupHook{Path: "/opt/package-clean.sh", Artifact: supersededArtifact}},
		desired[1],
		func() distribution.InstalledPackage {
			cilium := desired[2]
			cilium.Status = distribution.PackageStatusFailed
			cilium.Error = "boom"
			cilium.Cleanup = &distribution.CleanupHook{Path: "/opt/package-clean.sh", Artifact: failedArtifact}
			return cilium
		}(),
	}}))

	installer := &Installer{Config: cfg, Runner: &recordingRunner{}, Stdout: io.Discard}
	unlock, err := installer.beginInstall(context.Background(), manifest)
	require.NoError(t, err)
	defer unlock()

	state := loadState(t, cfg)
	containerd := packageByName(state, "containerd")
	require.Equal(t, "v1", containerd.Version)
	require.Equal(t, distribution.PackageStatusPlanned, containerd.Status)
	require.Equal(t, supersededArtifact, containerd.Cleanup.Artifact, "the hook of the superseded version must stay until the new version ran")
	require.Equal(t, distribution.PackageStatusInstalled, packageByName(state, "kubernetes").Status)
	cilium := packageByName(state, "cilium")
	require.Equal(t, distribution.PackageStatusFailed, cilium.Status)
	require.Equal(t, "boom", cilium.Error)
	require.Equal(t, failedArtifact, cilium.Cleanup.Artifact)
}

func TestPrepareClusterBootstrapRejectsFailedLocalCluster(t *testing.T) {
	previousRoot := constants.DefaultRuntimeRootDir
	constants.DefaultRuntimeRootDir = t.TempDir()
	t.Cleanup(func() { constants.DefaultRuntimeRootDir = previousRoot })

	cfg := DefaultConfig()
	cfg.ClusterName = "platform-test"
	cfg.Masters = "192.0.2.10"
	clusterDir := constants.ClusterDir(cfg.ClusterName)
	require.NoError(t, os.MkdirAll(clusterDir, 0o700))
	clusterfile := `
apiVersion: apps.sealos.io/v1beta1
kind: Cluster
metadata:
  name: platform-test
  creationTimestamp: "2026-01-01T00:00:00Z"
spec:
  hosts:
    - ips: ["192.0.2.10:22"]
      roles: ["master", "amd64"]
status:
  phase: %s
`
	require.NoError(t, os.WriteFile(constants.Clusterfile(cfg.ClusterName), []byte(fmt.Sprintf(clusterfile, "ClusterFailed")), 0o600))

	installer := Installer{Config: cfg, Runner: &remoteStateRunner{output: []byte("initialized\n")}, Stdout: io.Discard}
	err := installer.prepareClusterBootstrap(context.Background())
	require.ErrorContains(t, err, "ClusterFailed")
	require.ErrorContains(t, err, "sealos distribution reset")

	// A cluster whose initialization succeeded keeps the previous behavior.
	require.NoError(t, os.WriteFile(constants.Clusterfile(cfg.ClusterName), []byte(fmt.Sprintf(clusterfile, "ClusterSuccess")), 0o600))
	installer = Installer{Config: cfg, Runner: &remoteStateRunner{output: []byte("initialized\n")}, Stdout: io.Discard}
	require.NoError(t, installer.prepareClusterBootstrap(context.Background()))
}

func TestInstallIncrementalPackageRecordsProgressThroughJournal(t *testing.T) {
	cfg := bootstrapConfig(t)
	item := distribution.ResolvedPackage{
		Package: distribution.Package{Name: "demo", Version: "v1.0.0"},
		Image:   "ghcr.io/example/demo:v1.0.0",
	}
	store, err := distribution.NewStateStore(cfg.StateDir, cfg.ClusterName)
	require.NoError(t, err)
	state := &distribution.State{}
	require.NoError(t, store.Save(state))
	hookRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(hookRoot, "opt"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hookRoot, "opt", "package-clean.sh"), []byte("#!/bin/sh\ntrue\n"), 0o755))

	installer := &Installer{Config: cfg, Runner: &bootstrapRunner{failRun: item.Image, hookRoot: hookRoot}, Stdout: io.Discard}
	installer.Journal(store, state)
	installer.Track(item)
	require.Error(t, installer.InstallIncrementalPackage(context.Background(), item))
	recorded := packageByName(loadState(t, cfg), "demo")
	require.Equal(t, distribution.PackageStatusFailed, recorded.Status)
	require.Contains(t, recorded.Error, "exit status 1")
	require.NotNil(t, recorded.Cleanup)
	require.FileExists(t, filepath.Join(cfg.StateDir, "targets", cfg.ClusterName, recorded.Cleanup.Artifact))

	installer = &Installer{Config: cfg, Runner: &bootstrapRunner{hookRoot: hookRoot}, Stdout: io.Discard}
	installer.Journal(store, state)
	installer.Track(item)
	require.NoError(t, installer.InstallIncrementalPackage(context.Background(), item))
	recorded = packageByName(loadState(t, cfg), "demo")
	require.Equal(t, distribution.PackageStatusInstalled, recorded.Status)
	require.Empty(t, recorded.Error)
}
