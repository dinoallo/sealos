// Copyright © 2026 sealos.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package distribution

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadDistributionFromYAML(t *testing.T) {
	data := []byte(`
name: cloud
version: v1.0.0
packages:
  - ref: example@v1.0.0
    remote:
      image: ghcr.io/example/package:v1.0.0
`)
	manifest, err := LoadDistributionFromYAML(data)
	require.NoError(t, err)
	require.Equal(t, "cloud", manifest.Name)
	require.Equal(t, "v1.0.0", manifest.Version)
	require.Len(t, manifest.Packages, 1)
	require.Equal(t, "ghcr.io/example/package:v1.0.0", manifest.Packages[0].Remote.Reference())
}

func TestLoadDistributionFromYAMLRejectsEmpty(t *testing.T) {
	_, err := LoadDistributionFromYAML([]byte(`name: cloud\nversion: v1.0.0\npackages: []`))
	require.Error(t, err)
}

func TestLoadDistributionFromYAMLRejectsInvalid(t *testing.T) {
	_, err := LoadDistributionFromYAML([]byte(`name: cloud\nversion: v1.0.0`))
	require.Error(t, err)
}

func TestLoadDistributionFromYAMLWithPackageRepo(t *testing.T) {
	data := []byte(`
name: platform
version: v0.1.0
packageRepo: https://github.com/dinoallo/sealos-package-repository.git
packages:
  - ref: kubernetes@v1.28.15
    remote:
      image: ghcr.io/dinoallo/sealos-platform/kubernetes:v1.28.15
`)
	manifest, err := LoadDistributionFromYAML(data)
	require.NoError(t, err)
	require.Equal(t, "platform", manifest.Name)
	require.Len(t, manifest.Packages, 1)
	require.Equal(t, "https://github.com/dinoallo/sealos-package-repository.git", manifest.PackageRepo)
	require.Equal(t, "kubernetes", manifest.Packages[0].Name())
	require.Equal(t, "v1.28.15", manifest.Packages[0].Version())
}

func writeRepositoryFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	write(filepath.Join(root, "packages", "base", "v1.0.0.yaml"), "name: base\nversion: v1.0.0\ndependsOn: []\n")
	write(filepath.Join(root, "packages", "app", "v1.0.0.yaml"), "name: app\nversion: v1.0.0\ndependsOn:\n  - slot: base\n    version: \">=v1 <v2\"\n")
	write(filepath.Join(root, "packages", "app", "v1.1.0.yaml"), "name: app\nversion: v1.1.0\ndependsOn:\n  - slot: base\n    version: \">=v1 <v2\"\n")
	write(filepath.Join(root, "packages", "extra", "v1.0.0.yaml"), "name: extra\nversion: v1.0.0\ndependsOn: []\n")
	write(filepath.Join(root, "distributions", "platform", "v0.1.0.yaml"), `name: platform
version: v0.1.0
packageRepo: https://example.com/repo.git
packages:
  - ref: base@v1.0.0
    remote:
      image: ghcr.io/example/base:v1.0.0
    dependsOn: []
  - ref: app@v1.0.0
    remote:
      image: ghcr.io/example/app:v1.0.0
    dependsOn:
      - slot: base
        version: ">=v1 <v2"
`)
	write(filepath.Join(root, "distributions", "platform", "v0.2.0.yaml"), `name: platform
version: v0.2.0
packageRepo: https://example.com/repo.git
packages:
  - ref: base@v1.0.0
    remote:
      image: ghcr.io/example/base:v1.0.0
    dependsOn: []
  - ref: app@v1.1.0
    remote:
      image: ghcr.io/example/app:v1.1.0
    dependsOn:
      - slot: base
        version: ">=v1 <v2"
  - ref: extra@v1.0.0
    remote:
      image: ghcr.io/example/extra:v1.0.0
    dependsOn: []
`)
	return root
}

func TestOpenRepositorySyncsLocalGitCheckout(t *testing.T) {
	source := writeRepositoryFixture(t)
	runGitTest(t, source, "init")
	runGitTest(t, source, "symbolic-ref", "HEAD", "refs/heads/master")
	runGitTest(t, source, "config", "user.email", "test@example.com")
	runGitTest(t, source, "config", "user.name", "Sealos Test")
	runGitTest(t, source, "config", "commit.gpgsign", "false")
	runGitTest(t, source, "add", ".")
	runGitTest(t, source, "commit", "-m", "initial repository")

	cache := filepath.Join(t.TempDir(), "cache")
	repo, err := OpenRepository(context.Background(), RepositoryConfig{URL: source, Ref: "master", CacheDir: cache})
	require.NoError(t, err)

	summaries, err := repo.List()
	require.NoError(t, err)
	require.Equal(t, []Summary{{Name: "platform", Version: "v0.1.0"}, {Name: "platform", Version: "v0.2.0"}}, summaries)

	manifest, err := repo.Load("platform@v0.1.0")
	require.NoError(t, err)
	require.Equal(t, repo.Root, manifest.PackageRepo)
	require.Equal(t, "platform@v0.1.0", manifest.Ref())

	images, err := repo.Resolve("platform@v0.1.0")
	require.NoError(t, err)
	require.Equal(t, []string{"ghcr.io/example/base:v1.0.0", "ghcr.io/example/app:v1.0.0"}, images)

	status, err := repo.Status()
	require.NoError(t, err)
	require.NotEmpty(t, status.Commit)
	require.False(t, status.LastSync.IsZero())

	offlineRepo, err := OpenRepository(context.Background(), RepositoryConfig{URL: source, Ref: "master", CacheDir: cache, Offline: true})
	require.NoError(t, err)
	require.Equal(t, repo.Root, offlineRepo.Root)
}

func TestOpenRepositoryOfflineRequiresCache(t *testing.T) {
	_, err := OpenRepository(context.Background(), RepositoryConfig{
		URL:      "https://example.com/repo.git",
		Ref:      "master",
		CacheDir: filepath.Join(t.TempDir(), "missing"),
		Offline:  true,
	})
	require.Error(t, err)
}

func TestRepositoryCachePathSeparatesRefs(t *testing.T) {
	root := t.TempDir()
	require.NotEqual(t,
		RepositoryCachePathForRef("https://example.com/repo.git", "master", root),
		RepositoryCachePathForRef("https://example.com/repo.git", "stable", root),
	)
}

func TestRepositoryStatusReportsMissingCache(t *testing.T) {
	status, err := RepositoryStatusFor(RepositoryConfig{URL: "https://example.com/repo.git", CacheDir: filepath.Join(t.TempDir(), "missing")})
	require.NoError(t, err)
	require.False(t, status.Available)
	require.True(t, status.Stale)
}

func TestLoadBundle(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "packages", "base"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "packages", "base", "v1.0.0.yaml"), []byte("name: base\nversion: v1.0.0\ndependsOn: []\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "distribution.yaml"), []byte(`name: platform
version: v0.1.0
packageRepo: packages
packages:
  - ref: base@v1.0.0
    remote:
      image: ghcr.io/example/base:v1.0.0
    dependsOn: []
`), 0o644))
	manifest, bundleRoot, cleanup, err := LoadBundle(root)
	require.NoError(t, err)
	defer cleanup()
	require.Equal(t, root, bundleRoot)
	require.Equal(t, root, manifest.PackageRepo)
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
