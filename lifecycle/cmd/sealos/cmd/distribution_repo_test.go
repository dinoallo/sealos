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

package cmd

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labring/sealos/pkg/distribution"
	"github.com/stretchr/testify/require"
)

const platformLatestManifest = `name: platform
version: latest
description: rolling platform distribution
packageRepo: https://example.com/repo.git
packages:
  - ref: base@v1.0.0
    remote:
      image: ghcr.io/example/base:v1.0.0
    dependsOn: []
  - ref: kubernetes@v1.28.15
    remote:
      image: ghcr.io/example/kubernetes:v1.28.15
    dependsOn:
      - slot: base
        version: ">=v1 <v2"
  - ref: cilium@v1.17.1
    remote:
      image: ghcr.io/example/cilium:v1.17.1
    dependsOn:
      - slot: kubernetes
        version: ">=v1.28 <v2"
  - ref: app@v1.1.0
    remote:
      image: ghcr.io/example/app:v1.1.0
    dependsOn:
      - slot: kubernetes
        version: ">=v1.28 <v2"
  - ref: extra@v1.0.0
    remote:
      image: ghcr.io/example/extra:v1.0.0
    dependsOn: []
`

// platformLatestPreviousManifest is the previous content of the rolling
// platform@latest manifest, used to verify same-ref updates.
const platformLatestPreviousManifest = `name: platform
version: latest
description: rolling platform distribution
packageRepo: https://example.com/repo.git
packages:
  - ref: base@v1.0.0
    remote:
      image: ghcr.io/example/base:v1.0.0
    dependsOn: []
  - ref: kubernetes@v1.28.15
    remote:
      image: ghcr.io/example/kubernetes:v1.28.15
    dependsOn:
      - slot: base
        version: ">=v1 <v2"
  - ref: cilium@v1.17.1
    remote:
      image: ghcr.io/example/cilium:v1.17.1
    dependsOn:
      - slot: kubernetes
        version: ">=v1.28 <v2"
  - ref: app@v1.0.0
    remote:
      image: ghcr.io/example/app:v1.0.0
    dependsOn:
      - slot: kubernetes
        version: ">=v1.28 <v2"
`

const sampleManifestV1 = `name: sample
version: v0.1.0
packageRepo: https://example.com/repo.git
packages:
  - ref: base@v1.0.0
    remote:
      image: ghcr.io/example/base:v1.0.0
    dependsOn: []
  - ref: kubernetes@v1.28.15
    remote:
      image: ghcr.io/example/kubernetes:v1.28.15
    dependsOn:
      - slot: base
        version: ">=v1 <v2"
  - ref: cilium@v1.17.1
    remote:
      image: ghcr.io/example/cilium:v1.17.1
    dependsOn:
      - slot: kubernetes
        version: ">=v1.28 <v2"
  - ref: app@v1.0.0
    remote:
      image: ghcr.io/example/app:v1.0.0
    dependsOn:
      - slot: kubernetes
        version: ">=v1.28 <v2"
`

const sampleManifestV2 = `name: sample
version: v0.2.0
packageRepo: https://example.com/repo.git
packages:
  - ref: base@v1.0.0
    remote:
      image: ghcr.io/example/base:v1.0.0
    dependsOn: []
  - ref: kubernetes@v1.28.15
    remote:
      image: ghcr.io/example/kubernetes:v1.28.15
    dependsOn:
      - slot: base
        version: ">=v1 <v2"
  - ref: cilium@v1.17.1
    remote:
      image: ghcr.io/example/cilium:v1.17.1
    dependsOn:
      - slot: kubernetes
        version: ">=v1.28 <v2"
  - ref: app@v1.1.0
    remote:
      image: ghcr.io/example/app:v1.1.0
    dependsOn:
      - slot: kubernetes
        version: ">=v1.28 <v2"
  - ref: extra@v1.0.0
    remote:
      image: ghcr.io/example/extra:v1.0.0
    dependsOn: []
`

func writePlatformRepository(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	write(filepath.Join(root, "packages", "base", "v1.0.0.yaml"), "name: base\nversion: v1.0.0\ndependsOn: []\n")
	write(filepath.Join(root, "packages", "kubernetes", "v1.28.15.yaml"), "name: kubernetes\nversion: v1.28.15\ndependsOn:\n  - slot: base\n    version: \">=v1 <v2\"\n")
	write(filepath.Join(root, "packages", "cilium", "v1.17.1.yaml"), "name: cilium\nversion: v1.17.1\ndependsOn:\n  - slot: kubernetes\n    version: \">=v1.28 <v2\"\n")
	write(filepath.Join(root, "packages", "app", "v1.0.0.yaml"), "name: app\nversion: v1.0.0\ndependsOn:\n  - slot: kubernetes\n    version: \">=v1.28 <v2\"\n")
	write(filepath.Join(root, "packages", "app", "v1.1.0.yaml"), "name: app\nversion: v1.1.0\ndependsOn:\n  - slot: kubernetes\n    version: \">=v1.28 <v2\"\n")
	write(filepath.Join(root, "packages", "extra", "v1.0.0.yaml"), "name: extra\nversion: v1.0.0\ndependsOn: []\n")
	write(filepath.Join(root, "distributions", "platform", "latest.yaml"), platformLatestManifest)
	write(filepath.Join(root, "distributions", "sample", "v0.1.0.yaml"), sampleManifestV1)
	write(filepath.Join(root, "distributions", "sample", "v0.2.0.yaml"), sampleManifestV2)
	return root
}

func TestDistributionListShowValidateFromRepository(t *testing.T) {
	repository := writePlatformRepository(t)

	list := newDistributionListCmd()
	var listOutput bytes.Buffer
	list.SetOut(&listOutput)
	list.SetErr(&listOutput)
	list.SetArgs([]string{"--repo-cache", repository, "--offline"})
	require.NoError(t, list.Execute())
	require.Contains(t, listOutput.String(), "platform@latest")
	require.Contains(t, listOutput.String(), "sample@v0.1.0")
	require.Contains(t, listOutput.String(), "sample@v0.2.0")

	show := newDistributionShowCmd()
	var showOutput bytes.Buffer
	show.SetOut(&showOutput)
	show.SetErr(&showOutput)
	show.SetArgs([]string{"platform@latest", "--repo-cache", repository, "--offline"})
	require.NoError(t, show.Execute())
	require.Contains(t, showOutput.String(), "name: platform")

	validate := newDistributionValidateCmd()
	var validateOutput bytes.Buffer
	validate.SetOut(&validateOutput)
	validate.SetErr(&validateOutput)
	validate.SetArgs([]string{"platform@latest", "--repo-cache", repository, "--offline"})
	require.NoError(t, validate.Execute())
	require.Contains(t, validateOutput.String(), "Resolved package order: base@v1.0.0 -> kubernetes@v1.28.15 -> cilium@v1.17.1 -> app@v1.1.0 -> extra@v1.0.0")
	require.Contains(t, validateOutput.String(), "distribution platform@latest is valid")
}

func TestDistributionInstallFromRepositoryDryRun(t *testing.T) {
	repository := writePlatformRepository(t)
	stateDir := t.TempDir()
	configDir := t.TempDir()

	cmd := newDistributionInstallCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{
		"platform@latest",
		"--repo-cache", repository,
		"--offline",
		"--interactive=false",
		"--masters", "192.0.2.10:22",
		"--state-dir", stateDir,
		"--config-dir", configDir,
		"--dry-run",
	})
	require.NoError(t, cmd.Execute())
	require.Contains(t, output.String(), "Resolved package order: base@v1.0.0 -> kubernetes@v1.28.15 -> cilium@v1.17.1 -> app@v1.1.0 -> extra@v1.0.0")
	require.Contains(t, output.String(), "Package repository source: repository cache "+repository)
	require.Contains(t, output.String(), "Sealos Cloud installation completed")
}

func TestDistributionInstallValidateOnly(t *testing.T) {
	repository := writePlatformRepository(t)

	cmd := newDistributionInstallCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{
		"platform@latest",
		"--repo-cache", repository,
		"--offline",
		"--interactive=false",
		"--masters", "192.0.2.10:22",
		"--state-dir", t.TempDir(),
		"--config-dir", t.TempDir(),
		"--validate",
	})
	require.NoError(t, cmd.Execute())
	require.Contains(t, output.String(), "configuration and manifest platform@latest are valid")
	require.NotContains(t, output.String(), "Sealos Cloud installation completed")
}

func TestDistributionInstallWarnsOnManifestMismatch(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "install.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(`cluster: prod
masters: 192.0.2.10:22
dryRun: true
distributionManifest:
  name: platform
  version: latest
  packages:
    - ref: base@v1.0.0
      remote:
        image: ghcr.io/example/base:v1.0.0
      dependsOn: []
    - ref: kubernetes@v1.28.15
      remote:
        image: ghcr.io/example/kubernetes:v1.28.15
      dependsOn:
        - slot: base
          version: ">=v1 <v2"
    - ref: cilium@v1.17.1
      remote:
        image: ghcr.io/example/cilium:v1.17.1
      dependsOn:
        - slot: kubernetes
          version: ">=v1.28 <v2"
`), 0o600))

	cmd := newDistributionInstallCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{
		"other@v0.1.0",
		"--config", configPath,
		"--interactive=false",
		"--state-dir", t.TempDir(),
		"--config-dir", t.TempDir(),
		"--dry-run",
	})
	require.NoError(t, cmd.Execute())
	require.Contains(t, output.String(), `warning: distribution "other@v0.1.0" does not match manifest "platform@latest"`)
}

func TestDistributionExportAndInstallBundle(t *testing.T) {
	repository := writePlatformRepository(t)
	bundle := filepath.Join(t.TempDir(), "platform.tar")

	export := newDistributionExportCmd()
	var exportOutput bytes.Buffer
	export.SetOut(&exportOutput)
	export.SetErr(&exportOutput)
	export.SetArgs([]string{"platform@latest", "--repo-cache", repository, "--offline", "--output", bundle})
	require.NoError(t, export.Execute())
	require.Contains(t, exportOutput.String(), "exported platform@latest")
	_, err := os.Stat(bundle)
	require.NoError(t, err)

	install := newDistributionInstallCmd()
	var installOutput bytes.Buffer
	install.SetOut(&installOutput)
	install.SetErr(&installOutput)
	install.SetArgs([]string{
		"platform@latest",
		"--bundle", bundle,
		"--interactive=false",
		"--masters", "192.0.2.10:22",
		"--state-dir", t.TempDir(),
		"--config-dir", t.TempDir(),
		"--dry-run",
	})
	require.NoError(t, install.Execute())
	require.Contains(t, installOutput.String(), "Package repository source: bundle ")
	require.Contains(t, installOutput.String(), "Resolved package order: base@v1.0.0 -> kubernetes@v1.28.15 -> cilium@v1.17.1 -> app@v1.1.0 -> extra@v1.0.0")
}

func TestDistributionAdoptAndDiff(t *testing.T) {
	repository := writePlatformRepository(t)
	stateDir := t.TempDir()

	adopt := newDistributionAdoptCmd()
	var adoptOutput bytes.Buffer
	adopt.SetOut(&adoptOutput)
	adopt.SetErr(&adoptOutput)
	adopt.SetArgs([]string{
		"sample@v0.1.0",
		"--repo-cache", repository,
		"--offline",
		"--state-dir", stateDir,
		"--cluster", "prod",
		"--masters", "192.0.2.10",
		"--nodes", "192.0.2.11,192.0.2.12",
	})
	require.NoError(t, adopt.Execute())
	require.Contains(t, adoptOutput.String(), "adopted distribution: sample@v0.1.0")
	store, err := distribution.NewStateStore(stateDir, "prod")
	require.NoError(t, err)
	state, err := store.Load()
	require.NoError(t, err)
	require.Equal(t, distribution.PackageStatusAdopted, state.Packages[0].Status)
	require.Equal(t, "192.0.2.10", state.Target.Masters)
	require.Equal(t, "192.0.2.11,192.0.2.12", state.Target.Nodes)

	diff := newDistributionDiffCmd()
	var diffOutput bytes.Buffer
	diff.SetOut(&diffOutput)
	diff.SetErr(&diffOutput)
	diff.SetArgs([]string{
		"sample@v0.2.0",
		"--repo-cache", repository,
		"--offline",
		"--state-dir", stateDir,
		"--cluster", "prod",
	})
	require.NoError(t, diff.Execute())
	require.Contains(t, diffOutput.String(), "= base@v1.0.0")
	require.Contains(t, diffOutput.String(), "~ app@v1.0.0 -> app@v1.1.0")
	require.Contains(t, diffOutput.String(), "+ extra@v1.0.0")
}

func TestDistributionUpdateDryRun(t *testing.T) {
	repository := writePlatformRepository(t)
	stateDir := t.TempDir()

	adopt := newDistributionAdoptCmd()
	adopt.SetArgs([]string{
		"sample@v0.1.0",
		"--repo-cache", repository,
		"--offline",
		"--state-dir", stateDir,
		"--cluster", "prod",
		"--masters", "192.0.2.10",
	})
	require.NoError(t, adopt.Execute())

	update := newDistributionUpdateCmd()
	var output bytes.Buffer
	update.SetOut(&output)
	update.SetErr(&output)
	update.SetArgs([]string{
		"sample@v0.2.0",
		"--interactive=false",
		"--repo-cache", repository,
		"--offline",
		"--state-dir", stateDir,
		"--cluster", "prod",
		"--yes",
		"--dry-run",
	})
	require.NoError(t, update.Execute())
	require.Contains(t, output.String(), "~ app@v1.0.0 -> app@v1.1.0")
	require.Contains(t, output.String(), "+ extra@v1.0.0")
	entries, err := os.ReadDir(filepath.Join(stateDir, "targets", "prod", "transactions"))
	require.Error(t, err)
	require.Empty(t, entries)
}

func TestDistributionLatestRollingUpdate(t *testing.T) {
	repository := writePlatformRepository(t)
	stateDir := t.TempDir()
	latestPath := filepath.Join(repository, "distributions", "platform", "latest.yaml")
	require.NoError(t, os.WriteFile(latestPath, []byte(platformLatestPreviousManifest), 0o644))

	adopt := newDistributionAdoptCmd()
	adopt.SetArgs([]string{
		"platform@latest",
		"--repo-cache", repository,
		"--offline",
		"--state-dir", stateDir,
		"--cluster", "prod",
		"--masters", "192.0.2.10",
	})
	require.NoError(t, adopt.Execute())
	store, err := distribution.NewStateStore(stateDir, "prod")
	require.NoError(t, err)
	state, err := store.Load()
	require.NoError(t, err)
	require.Equal(t, "platform@latest", state.Distribution)

	// The rolling reference stays the same while its content changes.
	require.NoError(t, os.WriteFile(latestPath, []byte(platformLatestManifest), 0o644))

	diff := newDistributionDiffCmd()
	var diffOutput bytes.Buffer
	diff.SetOut(&diffOutput)
	diff.SetErr(&diffOutput)
	diff.SetArgs([]string{
		"platform@latest",
		"--repo-cache", repository,
		"--offline",
		"--state-dir", stateDir,
		"--cluster", "prod",
	})
	require.NoError(t, diff.Execute())
	require.Contains(t, diffOutput.String(), "~ app@v1.0.0 -> app@v1.1.0")
	require.Contains(t, diffOutput.String(), "+ extra@v1.0.0")

	update := newDistributionUpdateCmd()
	var output bytes.Buffer
	update.SetOut(&output)
	update.SetErr(&output)
	update.SetArgs([]string{
		"platform@latest",
		"--interactive=false",
		"--repo-cache", repository,
		"--offline",
		"--state-dir", stateDir,
		"--cluster", "prod",
		"--yes",
		"--dry-run",
	})
	require.NoError(t, update.Execute())
	require.Contains(t, output.String(), "~ app@v1.0.0 -> app@v1.1.0")
	require.Contains(t, output.String(), "+ extra@v1.0.0")
}

func TestRepoStatusReportsCache(t *testing.T) {
	repository := writePlatformRepository(t)
	cmd := newRepoStatusCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{"--repo-cache", repository})
	require.NoError(t, cmd.Execute())
	require.Contains(t, output.String(), "available: true")
	require.Contains(t, output.String(), "cache: "+repository)
}

func TestRepoSyncFromLocalGit(t *testing.T) {
	source := writePlatformRepository(t)
	runGitTest(t, source, "init")
	runGitTest(t, source, "symbolic-ref", "HEAD", "refs/heads/master")
	runGitTest(t, source, "config", "user.email", "test@example.com")
	runGitTest(t, source, "config", "user.name", "Sealos Test")
	runGitTest(t, source, "config", "commit.gpgsign", "false")
	runGitTest(t, source, "add", ".")
	runGitTest(t, source, "commit", "-m", "initial repository")

	cache := filepath.Join(t.TempDir(), "cache")
	cmd := newRepoSyncCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{"--repo", source, "--repo-ref", "master", "--repo-cache", cache})
	require.NoError(t, cmd.Execute())
	require.Contains(t, output.String(), "synced")
	require.DirExists(t, filepath.Join(cache, "distributions"))
}

func runGitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, output)
	}
}
