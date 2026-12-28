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
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/labring/sealos/pkg/distribution"
)

const (
	planTestProjectImage = "ghcr.io/labring/sealos-user-controller:v5.1.2-rc6"
	planTestPackageImage = "sealos-pkg/user-controller:v5.1.2-rc6"
)

// buildPlanRunner records commands and simulates successful builds by writing
// the artifact that `sealos save -o` would produce.
type buildPlanRunner struct {
	commands []Command
	hook     func(Command) error
}

func (r *buildPlanRunner) Run(_ context.Context, command Command) error {
	r.commands = append(r.commands, command)
	if r.hook != nil {
		if err := r.hook(command); err != nil {
			return err
		}
	}
	if command.Name == "sealos" && len(command.Args) == 4 && command.Args[0] == "save" && command.Args[1] == "-o" {
		return os.WriteFile(command.Args[2], []byte("image"), 0o600)
	}
	return nil
}

func (r *buildPlanRunner) Output(context.Context, Command) ([]byte, error) {
	return nil, nil
}

// steps summarizes recorded commands as "name verb" labels in order.
func (r *buildPlanRunner) steps() []string {
	steps := make([]string, 0, len(r.commands))
	for _, command := range r.commands {
		switch {
		case command.Name == "sealos" && len(command.Args) > 0:
			steps = append(steps, "sealos "+command.Args[0])
		case command.Name == "env":
			steps = append(steps, "build script")
		default:
			steps = append(steps, command.Name)
		}
	}
	return steps
}

func (r *buildPlanRunner) images(verb string) []string {
	images := make([]string, 0)
	for _, command := range r.commands {
		if command.Name != "sealos" || len(command.Args) == 0 || command.Args[0] != verb {
			continue
		}
		if verb == "save" {
			images = append(images, command.Args[len(command.Args)-1])
			continue
		}
		if image, ok := extractImageFromBuildArgs(command.Args); ok {
			images = append(images, image)
		}
	}
	return images
}

// localFullSourcePlan resolves a full-source plan whose package and project
// both come from local sources, so it runs without git or a container store.
// It returns the plan, the project context directory and the repository root.
func localFullSourcePlan(t *testing.T) (distribution.BuildPlan, string, string) {
	t.Helper()
	repo := t.TempDir()
	packageDir := filepath.Join(repo, "packages", "user-controller", "v5.1.2-rc6")
	require.NoError(t, os.MkdirAll(packageDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(packageDir, "Kubefile"), []byte("FROM scratch\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(packageDir, "project.yaml"), []byte(`images:
  - image: ghcr.io/labring/sealos-user-controller:v5.1.2-rc6
    source:
      type: local
      path: sources/sealos
      context: controllers/user
      build: make build
`), 0o644))
	contextDir := filepath.Join(repo, "sources", "sealos", "controllers", "user")
	require.NoError(t, os.MkdirAll(contextDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextDir, "Dockerfile"), []byte("FROM scratch\n"), 0o644))

	manifest := &distribution.Manifest{
		Name:        "cloud",
		Version:     "v1.0.0",
		PackageRepo: repo,
		Packages: []distribution.DistributionPackage{{
			Ref:       "user-controller@v5.1.2-rc6",
			DependsOn: []distribution.PackageDependency{},
		}},
	}
	resolved, err := distribution.ResolvePackages(manifest, distribution.ResolveOptions{Mode: distribution.ResolveFullSource})
	require.NoError(t, err)
	require.Len(t, resolved, 1)
	require.NotNil(t, resolved[0].Build)
	return *resolved[0].Build, contextDir, repo
}

func planInstaller(cacheDir string, runner Runner) *Installer {
	return &Installer{
		Config: Config{BuildCache: cacheDir, PackageMode: distribution.ResolveFullSource},
		Runner: runner,
		Stdout: &bytes.Buffer{},
	}
}

// simulateProjectBuild writes a build artifact into the project context the
// way a real build script does, so the cache key is taken from the tree the
// image build actually consumes.
func simulateProjectBuild(contextDir string) func(Command) error {
	return func(command Command) error {
		if command.Name == "env" {
			return os.WriteFile(filepath.Join(contextDir, "manager"), []byte("binary"), 0o600)
		}
		return nil
	}
}

func TestRunBuildPlanFullSourceBuildsThenLoadsFromCache(t *testing.T) {
	plan, contextDir, _ := localFullSourcePlan(t)
	cacheDir := t.TempDir()

	first := &buildPlanRunner{hook: simulateProjectBuild(contextDir)}
	require.NoError(t, planInstaller(cacheDir, first).runBuildPlan(context.Background(), plan))
	require.Equal(t, []string{"build script", "sealos build", "sealos save", "sealos build", "sealos save"}, first.steps())
	require.Equal(t, []string{planTestProjectImage, planTestPackageImage}, first.images("build"))
	require.Equal(t, []string{planTestProjectImage, planTestPackageImage}, first.images("save"))
	// Only the package build embeds the locally built project image.
	require.NotContains(t, first.commands[1].Args, "--prefer-local-images")
	require.Contains(t, first.commands[3].Args, "--prefer-local-images")
	entries, err := os.ReadDir(cacheDir)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	require.FileExists(t, filepath.Join(cacheDir, entries[0].Name()))

	// The second run finds both artifacts and only loads them.
	second := &buildPlanRunner{hook: simulateProjectBuild(contextDir)}
	require.NoError(t, planInstaller(cacheDir, second).runBuildPlan(context.Background(), plan))
	require.Equal(t, []string{"build script", "sealos load", "sealos load"}, second.steps())

	third := &buildPlanRunner{hook: simulateProjectBuild(contextDir)}
	require.NoError(t, planInstaller(cacheDir, third).runBuildPlan(context.Background(), plan))
	require.Equal(t, second.steps(), third.steps())
}

func TestRunBuildPlanInvalidatesPackageCacheWhenProjectSourceChanges(t *testing.T) {
	plan, contextDir, _ := localFullSourcePlan(t)
	cacheDir := t.TempDir()
	require.NoError(t, planInstaller(cacheDir, &buildPlanRunner{hook: simulateProjectBuild(contextDir)}).runBuildPlan(context.Background(), plan))
	require.Len(t, mustCacheEntries(t, cacheDir), 2)

	require.NoError(t, os.WriteFile(filepath.Join(contextDir, "Dockerfile"), []byte("FROM scratch\nLABEL changed=true\n"), 0o644))
	second := &buildPlanRunner{hook: simulateProjectBuild(contextDir)}
	require.NoError(t, planInstaller(cacheDir, second).runBuildPlan(context.Background(), plan))
	// The project image is rebuilt, and because the package embeds it the
	// package image is rebuilt as well.
	require.Equal(t, []string{"build script", "sealos build", "sealos save", "sealos build", "sealos save"}, second.steps())
	require.Len(t, mustCacheEntries(t, cacheDir), 4)
}

func TestRunBuildPlanInvalidatesPackageCacheWhenPackageContextChanges(t *testing.T) {
	plan, contextDir, repo := localFullSourcePlan(t)
	cacheDir := t.TempDir()
	require.NoError(t, planInstaller(cacheDir, &buildPlanRunner{hook: simulateProjectBuild(contextDir)}).runBuildPlan(context.Background(), plan))

	require.NoError(t, os.WriteFile(filepath.Join(repo, "packages", "user-controller", "v5.1.2-rc6", "Kubefile"), []byte("FROM scratch\nLABEL changed=true\n"), 0o644))
	second := &buildPlanRunner{hook: simulateProjectBuild(contextDir)}
	require.NoError(t, planInstaller(cacheDir, second).runBuildPlan(context.Background(), plan))
	require.Equal(t, []string{"build script", "sealos load", "sealos build", "sealos save"}, second.steps())
}

func TestRunBuildPlanIgnoresGeneratedRegistryInPackageContext(t *testing.T) {
	plan, contextDir, repo := localFullSourcePlan(t)
	cacheDir := t.TempDir()
	require.NoError(t, planInstaller(cacheDir, &buildPlanRunner{hook: simulateProjectBuild(contextDir)}).runBuildPlan(context.Background(), plan))

	// sealos build writes registry/ into the package context; it must not
	// change the package cache key.
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "packages", "user-controller", "v5.1.2-rc6", "registry", "docker", "io"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "packages", "user-controller", "v5.1.2-rc6", "registry", "docker", "io", "layer.tar"), []byte("layer"), 0o600))
	second := &buildPlanRunner{hook: simulateProjectBuild(contextDir)}
	require.NoError(t, planInstaller(cacheDir, second).runBuildPlan(context.Background(), plan))
	require.Equal(t, []string{"build script", "sealos load", "sealos load"}, second.steps())
}

func TestRunBuildPlanDryRunPrintsProjectStagesBeforePackageBuild(t *testing.T) {
	plan, _, _ := localFullSourcePlan(t)
	runner := &buildPlanRunner{}
	installer := planInstaller(t.TempDir(), runner)
	installer.Config.DryRun = true

	require.NoError(t, installer.runBuildPlan(context.Background(), plan))
	require.Empty(t, runner.commands)
	output := installer.Stdout.(*bytes.Buffer).String()
	script := strings.Index(output, "Running: env GOOS=")
	projectBuild := strings.Index(output, "Running: sealos build -t "+planTestProjectImage+" ")
	packageBuild := strings.Index(output, "Running: sealos build -t "+planTestPackageImage+" --prefer-local-images")
	require.Greater(t, script, -1)
	require.Greater(t, projectBuild, script)
	require.Greater(t, packageBuild, projectBuild)
	require.NotContains(t, output, "sealos load")
	require.NotContains(t, output, "sealos save")
}

func TestRunBuildPlanReportsProjectImages(t *testing.T) {
	plan, contextDir, _ := localFullSourcePlan(t)
	installer := planInstaller(t.TempDir(), &buildPlanRunner{hook: simulateProjectBuild(contextDir)})
	require.NoError(t, installer.runBuildPlan(context.Background(), plan))
	require.Contains(t, installer.Stdout.(*bytes.Buffer).String(), "Building 1 project image(s) for user-controller@v5.1.2-rc6: "+planTestProjectImage)
}

func TestRunBuildPlanPackageBuildFailureHintsAtProjectImages(t *testing.T) {
	plan, contextDir, _ := localFullSourcePlan(t)
	runner := &buildPlanRunner{hook: func(command Command) error {
		if err := simulateProjectBuild(contextDir)(command); err != nil {
			return err
		}
		if command.Name == "sealos" && command.Args[0] == "build" && command.Args[len(command.Args)-1] != contextDir {
			return errors.New("exit status 1")
		}
		return nil
	}}
	err := planInstaller(t.TempDir(), runner).runBuildPlan(context.Background(), plan)
	require.ErrorContains(t, err, "exit status 1")
	require.ErrorContains(t, err, "hint:")
	require.ErrorContains(t, err, "project.yaml")
}

func TestRunBuildPlanCleansUpCloneDirectories(t *testing.T) {
	cloneDir := t.TempDir()
	plan := distribution.BuildPlan{PackageRef: "user-controller@v5.1.2-rc6", CleanupDirs: []string{cloneDir}}
	installer := &Installer{Config: Config{}, Runner: &buildPlanRunner{}, Stdout: &bytes.Buffer{}}
	require.NoError(t, installer.runBuildPlan(context.Background(), plan))
	require.NoDirExists(t, cloneDir)
}

func TestRunBuildPlanBuildsWithoutCacheWhenStableKeyIsUnresolvable(t *testing.T) {
	contextDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(contextDir, "Kubefile"), []byte("FROM scratch\n"), 0o644))
	cacheDir := t.TempDir()
	image := planTestPackageImage
	plan := distribution.BuildPlan{PackageRef: "user-controller@v5.1.2-rc6", Image: image}
	command := distribution.BuildCommand{
		Name:     "sealos",
		Args:     []string{"build", "-t", image, "-f", filepath.Join(contextDir, "Kubefile"), contextDir},
		Dir:      contextDir,
		CacheKey: "stable",
		CacheKeyInputs: distribution.CacheKeyInputs{
			Files: []string{filepath.Join(contextDir, "missing", "HEAD")},
		},
	}
	plan.Commands = []distribution.BuildCommand{command}

	runner := &buildPlanRunner{}
	installer := planInstaller(cacheDir, runner)
	installer.Config.PackageMode = distribution.ResolveSource
	require.NoError(t, installer.runBuildPlan(context.Background(), plan))
	// The build runs, nothing is saved, and the legacy context hash is not
	// consulted for the cache lookup.
	require.Equal(t, []string{"sealos build"}, runner.steps())
	require.Empty(t, mustCacheEntries(t, cacheDir))
	require.Contains(t, installer.Stdout.(*bytes.Buffer).String(), "building without cache")
}

func TestCachedBuildCommandFallsBackToContextHash(t *testing.T) {
	contextDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(contextDir, "Kubefile"), []byte("FROM scratch\n"), 0o644))
	cacheDir := t.TempDir()
	plan := distribution.BuildPlan{PackageRef: "user-controller@v5.1.2-rc6", Image: planTestPackageImage}
	command := Command{Name: "sealos", Args: []string{"build", "-t", planTestPackageImage, "-f", filepath.Join(contextDir, "Kubefile"), contextDir}, Dir: contextDir}

	first := &buildPlanRunner{}
	require.NoError(t, planInstaller(cacheDir, first).cachedBuildCommand(context.Background(), plan, command, ""))
	require.Equal(t, []string{"sealos build", "sealos save"}, first.steps())

	second := &buildPlanRunner{}
	require.NoError(t, planInstaller(cacheDir, second).cachedBuildCommand(context.Background(), plan, command, ""))
	require.Equal(t, []string{"sealos load"}, second.steps())

	require.NoError(t, os.WriteFile(filepath.Join(contextDir, "Kubefile"), []byte("FROM scratch\nLABEL changed=true\n"), 0o644))
	third := &buildPlanRunner{}
	require.NoError(t, planInstaller(cacheDir, third).cachedBuildCommand(context.Background(), plan, command, ""))
	require.Equal(t, []string{"sealos build", "sealos save"}, third.steps())
}

func TestHashDirectoryExcluding(t *testing.T) {
	writeTree := func(root string) {
		for path, content := range map[string]string{
			"a.txt":                    "a",
			".git/HEAD":                "ref: refs/heads/main",
			"registry/docker/io/x":     "layer",
			"nested/.git/HEAD":         "ref: refs/heads/main",
			"nested/registry/docker/y": "layer",
		} {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(root, path), []byte(content), 0o600))
		}
	}
	root := t.TempDir()
	writeTree(root)

	baseline, err := hashDirectoryExcluding(root, ".git", "registry")
	require.NoError(t, err)

	// Excluded top-level entries do not affect the hash, nested ones do.
	require.NoError(t, os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("0123abcd"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "registry", "docker", "io", "x"), []byte("other"), 0o600))
	same, err := hashDirectoryExcluding(root, ".git", "registry")
	require.NoError(t, err)
	require.Equal(t, baseline, same)

	require.NoError(t, os.WriteFile(filepath.Join(root, "nested", ".git", "HEAD"), []byte("0123abcd"), 0o600))
	nested, err := hashDirectoryExcluding(root, ".git", "registry")
	require.NoError(t, err)
	require.NotEqual(t, baseline, nested)

	// The hash is relative to the root, so identical trees hash alike.
	other := t.TempDir()
	writeTree(other)
	require.NoError(t, os.WriteFile(filepath.Join(other, "nested", ".git", "HEAD"), []byte("0123abcd"), 0o600))
	moved, err := hashDirectoryExcluding(other, ".git", "registry")
	require.NoError(t, err)
	require.Equal(t, nested, moved)

	// Without exclusions the VCS metadata is part of the hash.
	full, err := hashDirectory(other)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(other, ".git", "HEAD"), []byte("5678abcd"), 0o600))
	fullChanged, err := hashDirectory(other)
	require.NoError(t, err)
	require.NotEqual(t, full, fullChanged)
}

func TestBuildCacheKeysMemoizesInputsAndDerivesKeys(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\n"), 0o644))
	head := filepath.Join(root, "HEAD")
	require.NoError(t, os.WriteFile(head, []byte("0123abcd\n"), 0o600))
	dir := distribution.CacheKeyDir{Path: root, Exclude: []string{".git"}}
	command := distribution.BuildCommand{
		CacheKey:       "static",
		CacheKeyInputs: distribution.CacheKeyInputs{Dirs: []distribution.CacheKeyDir{dir}, Files: []string{head}},
	}

	keys := newBuildCacheKeys()
	key, err := keys.key(command)
	require.NoError(t, err)
	require.Equal(t, distribution.CacheKeyHash("static", mustHashDirectoryExcluding(t, root, ".git"), mustHashFile(t, head)), key)

	// The memoized hashes are reused even if the inputs change afterwards.
	require.NoError(t, os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\nLABEL changed=true\n"), 0o644))
	require.NoError(t, os.WriteFile(head, []byte("5678abcd\n"), 0o600))
	again, err := keys.key(command)
	require.NoError(t, err)
	require.Equal(t, key, again)

	// A different exclusion is a different input.
	_, err = keys.key(distribution.BuildCommand{CacheKey: "static", CacheKeyInputs: distribution.CacheKeyInputs{Dirs: []distribution.CacheKeyDir{{Path: root}}}})
	require.NoError(t, err)

	// Missing inputs are reported.
	_, err = newBuildCacheKeys().key(distribution.BuildCommand{CacheKey: "static", CacheKeyInputs: distribution.CacheKeyInputs{Files: []string{filepath.Join(root, "missing")}}})
	require.ErrorContains(t, err, "missing")

	// Without a stable key nothing is hashed.
	key, err = newBuildCacheKeys().key(distribution.BuildCommand{CacheKeyInputs: distribution.CacheKeyInputs{Files: []string{filepath.Join(root, "missing")}}})
	require.NoError(t, err)
	require.Empty(t, key)
}

func mustCacheEntries(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	return entries
}

func mustHashDirectoryExcluding(t *testing.T, dir string, exclude ...string) string {
	t.Helper()
	hash, err := hashDirectoryExcluding(dir, exclude...)
	require.NoError(t, err)
	return hash
}

func mustHashFile(t *testing.T, path string) string {
	t.Helper()
	hash, err := hashFile(path)
	require.NoError(t, err)
	return hash
}

func chartTagBuildPlan(t *testing.T) (distribution.BuildPlan, string, []byte) {
	t.Helper()
	buildCtx := t.TempDir()
	chartDir := filepath.Join(buildCtx, "charts", "rearguard")
	require.NoError(t, os.MkdirAll(chartDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(chartDir, "Chart.yaml"), []byte("apiVersion: v2\nname: rearguard\n"), 0o644))
	valuesPath := filepath.Join(chartDir, "values.yaml")
	original := []byte("image:\n  repository: ghcr.io/labring/sealos-user-controller\n  tag: \"\"\n")
	require.NoError(t, os.WriteFile(valuesPath, original, 0o644))

	plan := distribution.BuildPlan{
		PackageRef: "user-controller@v5.1.2-rc6",
		Image:      planTestPackageImage,
		Commands: []distribution.BuildCommand{{
			Name:           "sealos",
			Args:           []string{"build", "-t", planTestPackageImage, "-f", filepath.Join(buildCtx, "Kubefile"), buildCtx},
			Dir:            buildCtx,
			CacheKey:       "test-chart-tags",
			ChartImageTags: map[string]string{"ghcr.io/labring/sealos-user-controller": "0.1.0-0123456789ab"},
		}},
	}
	return plan, valuesPath, original
}

func TestRunBuildPlanInjectsChartImageTags(t *testing.T) {
	plan, valuesPath, original := chartTagBuildPlan(t)
	patchedDuringBuild := false
	runner := &buildPlanRunner{hook: func(command Command) error {
		if command.Name == "sealos" && len(command.Args) > 0 && command.Args[0] == "build" {
			data, err := os.ReadFile(valuesPath)
			require.NoError(t, err)
			patchedDuringBuild = strings.Contains(string(data), "0.1.0-0123456789ab")
		}
		return nil
	}}

	require.NoError(t, planInstaller(t.TempDir(), runner).runBuildPlan(context.Background(), plan))
	require.True(t, patchedDuringBuild)
	restored, err := os.ReadFile(valuesPath)
	require.NoError(t, err)
	require.Equal(t, original, restored)
}

func TestRunBuildPlanInjectsChartImageTagsWithoutCacheKey(t *testing.T) {
	plan, valuesPath, original := chartTagBuildPlan(t)
	// An unresolvable cache key makes the installer build without the cache;
	// chart tag injection must still happen around that direct build.
	plan.Commands[0].CacheKey = "unresolvable"
	plan.Commands[0].CacheKeyInputs = distribution.CacheKeyInputs{Files: []string{filepath.Join(t.TempDir(), "missing")}}

	patchedDuringBuild := false
	runner := &buildPlanRunner{hook: func(command Command) error {
		if command.Name == "sealos" && len(command.Args) > 0 && command.Args[0] == "build" {
			data, err := os.ReadFile(valuesPath)
			require.NoError(t, err)
			patchedDuringBuild = strings.Contains(string(data), "0.1.0-0123456789ab")
		}
		return nil
	}}

	require.NoError(t, planInstaller(t.TempDir(), runner).runBuildPlan(context.Background(), plan))
	require.True(t, patchedDuringBuild)
	restored, err := os.ReadFile(valuesPath)
	require.NoError(t, err)
	require.Equal(t, original, restored)
}

func TestRunBuildPlanSkipsChartTagInjectionOnCacheHit(t *testing.T) {
	plan, valuesPath, original := chartTagBuildPlan(t)
	cacheDir := t.TempDir()
	require.NoError(t, planInstaller(cacheDir, &buildPlanRunner{}).runBuildPlan(context.Background(), plan))

	second := &buildPlanRunner{hook: func(command Command) error {
		if command.Name == "sealos" && len(command.Args) > 0 && command.Args[0] == "build" {
			t.Fatal("package build must be loaded from the cache")
		}
		return nil
	}}
	require.NoError(t, planInstaller(cacheDir, second).runBuildPlan(context.Background(), plan))
	unchanged, err := os.ReadFile(valuesPath)
	require.NoError(t, err)
	require.Equal(t, original, unchanged)
}

func TestRunBuildPlanDryRunDoesNotPatchCharts(t *testing.T) {
	plan, valuesPath, original := chartTagBuildPlan(t)
	installer := &Installer{
		Config: Config{DryRun: true, BuildCache: t.TempDir()},
		Runner: &buildPlanRunner{},
		Stdout: &bytes.Buffer{},
	}
	require.NoError(t, installer.runBuildPlan(context.Background(), plan))
	unchanged, err := os.ReadFile(valuesPath)
	require.NoError(t, err)
	require.Equal(t, original, unchanged)
}

func TestRunBuildPlanFailsWhenChartTagHasNoMatch(t *testing.T) {
	plan, _, _ := chartTagBuildPlan(t)
	emptyCtx := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(emptyCtx, "charts"), 0o755))
	plan.Commands[0].Dir = emptyCtx
	err := planInstaller(t.TempDir(), &buildPlanRunner{}).runBuildPlan(context.Background(), plan)
	require.ErrorContains(t, err, "no chart values file")
	require.ErrorContains(t, err, "ghcr.io/labring/sealos-user-controller")
}
