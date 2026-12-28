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

package distribution

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	testPackageRef     = "user-controller@v5.1.2-rc6"
	testPackageImage   = "sealos-pkg/user-controller:v5.1.2-rc6"
	testProjectImage   = "ghcr.io/labring/sealos-user-controller:v5.1.2-rc6"
	testProjectGitURL  = "https://github.com/labring/sealos.git"
	testProjectGitRef  = "v5.1.2-rc6"
	testProjectContext = "controllers/user"
)

var testPackage = Package{Name: "user-controller", Version: "v5.1.2-rc6"}

func fullSourceOptions() ResolveOptions {
	return ResolveOptions{Mode: ResolveFullSource}
}

// writeFullSourceRepo writes a local package repository checkout with the
// user-controller build context and, when projectYAML is not empty, a
// project.yaml declaration.
func writeFullSourceRepo(t *testing.T, projectYAML string) string {
	t.Helper()
	repo := t.TempDir()
	dir := filepath.Join(repo, "packages", testPackage.Name, testPackage.Version)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Kubefile"), []byte("FROM scratch\n"), 0o644))
	if projectYAML != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, ProjectImageFileName), []byte(projectYAML), 0o644))
	}
	return repo
}

func fullSourceManifest(repo string) *Manifest {
	return &Manifest{
		Name:        "cloud",
		Version:     "v1.0.0",
		PackageRepo: repo,
		Packages: []DistributionPackage{{
			Ref:       testPackageRef,
			DependsOn: []PackageDependency{},
		}},
	}
}

func TestResolveModeValid(t *testing.T) {
	for _, mode := range []ResolveMode{ResolveRemote, ResolveSource, ResolveFullSource, ResolveHybrid} {
		require.True(t, mode.Valid(), mode)
	}
	for _, mode := range []ResolveMode{"", "source-all", "project-source"} {
		require.False(t, mode.Valid(), mode)
	}
}

func TestResolvePackagesFullSourceBuildsProjectImages(t *testing.T) {
	repo := writeFullSourceRepo(t, validProjectYAML)

	resolved, err := ResolvePackages(fullSourceManifest(repo), fullSourceOptions())
	require.NoError(t, err)
	require.Len(t, resolved, 1)
	require.Equal(t, testPackageImage, resolved[0].Image)
	plan := resolved[0].Build
	require.NotNil(t, plan)
	t.Cleanup(func() { CleanupBuildPlan(plan) })

	require.Len(t, plan.ProjectImages, 1)
	project := plan.ProjectImages[0]
	require.Equal(t, testProjectImage, project.Image)
	require.Equal(t, ProjectSourceGit, project.Source.Type)
	require.NotEmpty(t, project.CacheKey)

	require.Len(t, plan.CleanupDirs, 1)
	cloneDir := plan.CleanupDirs[0]
	require.DirExists(t, cloneDir)
	contextDir := filepath.Join(cloneDir, testProjectContext)
	require.Equal(t, contextDir, project.Context)

	commands := plan.Commands
	require.Len(t, commands, 6)

	// The git source is materialized before anything is built. The ref is
	// fetched explicitly so a commit SHA works as well as a branch or tag.
	require.Equal(t, "git", commands[0].Name)
	require.Equal(t, []string{"clone", "--depth", "1", "--no-checkout", testProjectGitURL, cloneDir}, commands[0].Args)
	require.Equal(t, "git", commands[1].Name)
	require.Equal(t, []string{"-C", cloneDir, "fetch", "--depth", "1", "origin", testProjectGitRef}, commands[1].Args)
	require.Equal(t, "git", commands[2].Name)
	require.Equal(t, []string{"-C", cloneDir, "checkout", "--detach", "FETCH_HEAD"}, commands[2].Args)

	// The build script runs inside the project context with the documented
	// environment.
	buildCtx := filepath.Join(repo, "packages", testPackage.Name, testPackage.Version)
	script := commands[3]
	require.Equal(t, "env", script.Name)
	require.Equal(t, contextDir, script.Dir)
	require.Equal(t, []string{
		"GOOS=" + runtime.GOOS,
		"GOARCH=" + runtime.GOARCH,
		"TARGETARCH=" + runtime.GOARCH,
		"SEALOS_PROJECT_CONTEXT=" + contextDir,
		"SEALOS_PACKAGE_CONTEXT=" + buildCtx,
		"sh", "-c", "make build\nmv bin/manager bin/controller-user-$TARGETARCH\n",
	}, script.Args)

	// The project image is built under the exact reference the package
	// expects, and is keyed by the checked-out commit.
	projectBuild := commands[4]
	require.Equal(t, "sealos", projectBuild.Name)
	require.Equal(t, []string{"build", "-t", testProjectImage, "-f", filepath.Join(contextDir, "Dockerfile"), contextDir}, projectBuild.Args)
	require.Equal(t, contextDir, projectBuild.Dir)
	require.Equal(t, project.CacheKey, projectBuild.CacheKey)
	require.Equal(t, CacheKeyInputs{Files: []string{filepath.Join(cloneDir, ".git", "HEAD")}}, projectBuild.CacheKeyInputs)

	// The package build embeds the local project image and is keyed by the
	// package context plus every project source.
	packageBuild := commands[5]
	require.Equal(t, "sealos", packageBuild.Name)
	require.Equal(t, []string{"build", "-t", testPackageImage, "--prefer-local-images", "-f", filepath.Join(buildCtx, "Kubefile"), buildCtx}, packageBuild.Args)
	require.Equal(t, buildCtx, packageBuild.Dir)
	require.NotEmpty(t, packageBuild.CacheKey)
	require.NotEqual(t, projectBuild.CacheKey, packageBuild.CacheKey)
	require.Equal(t, []CacheKeyDir{{Path: buildCtx, Exclude: []string{".git", "registry"}}}, packageBuild.CacheKeyInputs.Dirs)
	require.Equal(t, projectBuild.CacheKeyInputs.Files, packageBuild.CacheKeyInputs.Files)
}

func TestBuildPlanFullSourceWithoutProjectImages(t *testing.T) {
	repo := writeFullSourceRepo(t, "")

	plan, err := buildPlanFromRepo(repo, testPackage, fullSourceOptions())
	require.NoError(t, err)
	require.Empty(t, plan.ProjectImages)
	require.Empty(t, plan.CleanupDirs)
	require.Len(t, plan.Commands, 1)
	require.Equal(t, []string{"build", "-t", testPackageImage, "-f", filepath.Join(repo, "packages", testPackage.Name, testPackage.Version, "Kubefile"), filepath.Join(repo, "packages", testPackage.Name, testPackage.Version)}, plan.Commands[0].Args)
	require.NotContains(t, plan.Commands[0].Args, "--prefer-local-images")
	require.NotEmpty(t, plan.Commands[0].CacheKey)
}

func TestBuildPlanSourceModeIgnoresProjectImages(t *testing.T) {
	repo := writeFullSourceRepo(t, validProjectYAML)

	plan, err := buildPlanFromRepo(repo, testPackage, ResolveOptions{Mode: ResolveSource})
	require.NoError(t, err)
	require.Empty(t, plan.ProjectImages)
	require.Len(t, plan.Commands, 1)
	require.NotContains(t, plan.Commands[0].Args, "--prefer-local-images")
}

func TestBuildPlanFullSourceRequiresLocalPackageRepo(t *testing.T) {
	const remoteRepo = "https://example.com/sealos-package-repository.git"

	_, err := buildPlanFromRepo(remoteRepo, testPackage, fullSourceOptions())
	require.ErrorContains(t, err, "requires a local package repository checkout")
	require.ErrorContains(t, err, remoteRepo)
	require.NotErrorIs(t, err, ErrSourceUnavailable)

	_, err = ResolvePackages(fullSourceManifest(remoteRepo), fullSourceOptions())
	require.ErrorContains(t, err, "prepare package "+testPackageRef+" source")
	require.ErrorContains(t, err, "requires a local package repository checkout")
}

func TestBuildPlanFullSourceRejectsInvalidProjectImages(t *testing.T) {
	repo := writeFullSourceRepo(t, "images:\n  - image: ghcr.io/labring/sealos-user-controller\n    source:\n      type: git\n      url: https://example.com/repo.git\n      ref: v1\n      context: .\n")

	_, err := buildPlanFromRepo(repo, testPackage, fullSourceOptions())
	require.ErrorContains(t, err, "package "+testPackageRef)
	require.ErrorContains(t, err, "must include a tag or digest")
}

const localProjectYAML = `images:
  - image: ghcr.io/labring/sealos-user-controller:v5.1.2-rc6
    source:
      type: local
      path: sources/sealos
      context: controllers/user
`

func writeLocalProjectContext(t *testing.T, base string) string {
	t.Helper()
	contextDir := filepath.Join(base, "sources", "sealos", testProjectContext)
	require.NoError(t, os.MkdirAll(contextDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextDir, "Dockerfile"), []byte("FROM scratch\n"), 0o644))
	return contextDir
}

func TestBuildPlanFullSourceLocalProjectSourceUsesSourceRoot(t *testing.T) {
	repo := writeFullSourceRepo(t, localProjectYAML)
	sourceRoot := t.TempDir()
	contextDir := writeLocalProjectContext(t, sourceRoot)

	plan, err := buildPlanFromRepo(repo, testPackage, ResolveOptions{Mode: ResolveFullSource, SourceRoot: sourceRoot})
	require.NoError(t, err)
	require.Empty(t, plan.CleanupDirs)
	require.Len(t, plan.ProjectImages, 1)
	require.Equal(t, contextDir, plan.ProjectImages[0].Context)
	require.Len(t, plan.Commands, 2)
	// No build script: only the image build, then the package build.
	require.Equal(t, []string{"build", "-t", testProjectImage, "-f", filepath.Join(contextDir, "Dockerfile"), contextDir}, plan.Commands[0].Args)
	require.Equal(t, contextDir, plan.Commands[0].Dir)
	require.Equal(t, CacheKeyInputs{Dirs: []CacheKeyDir{{Path: contextDir, Exclude: []string{".git"}}}}, plan.Commands[0].CacheKeyInputs)
	require.Contains(t, plan.Commands[1].Args, "--prefer-local-images")
	require.Contains(t, plan.Commands[1].CacheKeyInputs.Dirs, CacheKeyDir{Path: contextDir, Exclude: []string{".git"}})
}

func TestBuildPlanFullSourceLocalProjectSourceFallsBackToPackageRepo(t *testing.T) {
	repo := writeFullSourceRepo(t, localProjectYAML)
	contextDir := writeLocalProjectContext(t, repo)

	// Without --source-root a relative path is resolved against the package
	// repository root.
	plan, err := buildPlanFromRepo(repo, testPackage, fullSourceOptions())
	require.NoError(t, err)
	require.Equal(t, contextDir, plan.ProjectImages[0].Context)

	// An absolute path is used as-is, whatever --source-root points at.
	absoluteRepo := writeFullSourceRepo(t, "")
	contextDir = writeLocalProjectContext(t, absoluteRepo)
	absolute := strings.Replace(localProjectYAML, "path: sources/sealos", "path: "+filepath.Join(absoluteRepo, "sources", "sealos"), 1)
	require.NoError(t, os.WriteFile(filepath.Join(absoluteRepo, "packages", testPackage.Name, testPackage.Version, ProjectImageFileName), []byte(absolute), 0o644))
	plan, err = buildPlanFromRepo(absoluteRepo, testPackage, ResolveOptions{Mode: ResolveFullSource, SourceRoot: t.TempDir()})
	require.NoError(t, err)
	require.Equal(t, contextDir, plan.ProjectImages[0].Context)
}

func TestBuildPlanFullSourceRejectsMissingLocalContext(t *testing.T) {
	repo := writeFullSourceRepo(t, localProjectYAML)

	_, err := buildPlanFromRepo(repo, testPackage, fullSourceOptions())
	require.ErrorContains(t, err, "package "+testPackageRef+" project image "+testProjectImage)
	require.ErrorContains(t, err, "build context not found")
}

func TestFullSourceCacheKeys(t *testing.T) {
	planFor := func(t *testing.T, projectYAML string) BuildPlan {
		t.Helper()
		plan, err := buildPlanFromRepo(writeFullSourceRepo(t, projectYAML), testPackage, fullSourceOptions())
		require.NoError(t, err)
		t.Cleanup(func() { CleanupBuildPlan(&plan) })
		return plan
	}
	packageKey := func(plan BuildPlan) string { return plan.Commands[len(plan.Commands)-1].CacheKey }

	// The same declaration in two checkouts yields the same keys: the clone
	// path is not part of the key, the checked-out commit is.
	first := planFor(t, validProjectYAML)
	second := planFor(t, validProjectYAML)
	require.Equal(t, first.ProjectImages[0].CacheKey, second.ProjectImages[0].CacheKey)
	require.Equal(t, packageKey(first), packageKey(second))

	// A changed build script changes the project key and, through it, the
	// package key.
	changed := planFor(t, strings.Replace(validProjectYAML, "make build", "make release", 1))
	require.NotEqual(t, first.ProjectImages[0].CacheKey, changed.ProjectImages[0].CacheKey)
	require.NotEqual(t, packageKey(first), packageKey(changed))

	// A package without project images has its own key.
	plain := planFor(t, "")
	require.NotEqual(t, packageKey(first), packageKey(plain))

	// Source mode keeps the package image keyed by the package reference, so
	// the mode itself does not split the cache.
	source, err := buildPlanFromRepo(writeFullSourceRepo(t, validProjectYAML), testPackage, ResolveOptions{Mode: ResolveSource})
	require.NoError(t, err)
	require.Equal(t, packageKey(plain), source.Commands[0].CacheKey)
}

func TestBuildPlanRemoteRepoSourceModeUsesStableCacheKey(t *testing.T) {
	plan, err := buildPlanFromRepo("https://example.com/sealos-package-repository.git", testPackage, ResolveOptions{Mode: ResolveSource})
	require.NoError(t, err)
	t.Cleanup(func() { CleanupBuildPlan(&plan) })
	require.Len(t, plan.Commands, 3)
	build := plan.Commands[2]
	require.NotEmpty(t, build.CacheKey)
	// registry/ is generated by the build itself and must not affect the key.
	require.Equal(t, []CacheKeyDir{{Path: build.Dir, Exclude: []string{".git", "registry"}}}, build.CacheKeyInputs.Dirs)
	require.NotContains(t, build.Args, "--prefer-local-images")
}

const dynamicProjectYAML = `images:
  - image: ghcr.io/labring/sealos-user-controller
    tag: 0.1.0-{{ .Commit }}
    source:
      type: local
      path: .
      context: controllers/user
`

func writeDynamicProjectSource(t *testing.T) (sourceRoot, contextDir, commit string) {
	t.Helper()
	sourceRoot = t.TempDir()
	runTestGit(t, sourceRoot, "init", "-q")
	runTestGit(t, sourceRoot, "config", "user.email", "test@example.com")
	runTestGit(t, sourceRoot, "config", "user.name", "Test")
	runTestGit(t, sourceRoot, "config", "commit.gpgsign", "false")
	contextDir = filepath.Join(sourceRoot, testProjectContext)
	require.NoError(t, os.MkdirAll(contextDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(contextDir, "Dockerfile"), []byte("FROM scratch\n"), 0o644))
	runTestGit(t, sourceRoot, "add", ".")
	runTestGit(t, sourceRoot, "commit", "-q", "-m", "initial")
	commit = runTestGit(t, sourceRoot, "rev-parse", "HEAD")
	return sourceRoot, contextDir, commit
}

func TestBuildPlanFullSourceDynamicTag(t *testing.T) {
	repo := writeFullSourceRepo(t, dynamicProjectYAML)
	sourceRoot, contextDir, commit := writeDynamicProjectSource(t)
	wantTag := "0.1.0-" + commit[:projectCommitLength]

	plan, err := buildPlanFromRepo(repo, testPackage, ResolveOptions{Mode: ResolveFullSource, SourceRoot: sourceRoot})
	require.NoError(t, err)
	require.Empty(t, plan.CleanupDirs)
	require.Len(t, plan.ProjectImages, 1)
	project := plan.ProjectImages[0]
	require.Equal(t, "ghcr.io/labring/sealos-user-controller:"+wantTag, project.Image)
	require.Equal(t, wantTag, project.Tag)
	require.Equal(t, contextDir, project.Context)
	require.Len(t, plan.Commands, 2)
	projectBuild := plan.Commands[0]
	require.Equal(t, []string{"build", "-t", project.Image, "-f", filepath.Join(contextDir, "Dockerfile"), contextDir}, projectBuild.Args)
	packageBuild := plan.Commands[1]
	require.Equal(t, map[string]string{"ghcr.io/labring/sealos-user-controller": wantTag}, packageBuild.ChartImageTags)
	require.Contains(t, packageBuild.Args, "--prefer-local-images")
}

func TestBuildPlanFullSourceDynamicTagFollowsSourceCommit(t *testing.T) {
	repo := writeFullSourceRepo(t, dynamicProjectYAML)
	sourceRoot, contextDir, firstCommit := writeDynamicProjectSource(t)

	first, err := buildPlanFromRepo(repo, testPackage, ResolveOptions{Mode: ResolveFullSource, SourceRoot: sourceRoot})
	require.NoError(t, err)
	require.Equal(t, "0.1.0-"+firstCommit[:projectCommitLength], first.ProjectImages[0].Tag)

	require.NoError(t, os.WriteFile(filepath.Join(contextDir, "Dockerfile"), []byte("FROM alpine\n"), 0o644))
	runTestGit(t, sourceRoot, "add", ".")
	runTestGit(t, sourceRoot, "commit", "-q", "-m", "changed")
	secondCommit := runTestGit(t, sourceRoot, "rev-parse", "HEAD")

	second, err := buildPlanFromRepo(repo, testPackage, ResolveOptions{Mode: ResolveFullSource, SourceRoot: sourceRoot})
	require.NoError(t, err)
	require.Equal(t, "0.1.0-"+secondCommit[:projectCommitLength], second.ProjectImages[0].Tag)
	require.NotEqual(t, first.ProjectImages[0].CacheKey, second.ProjectImages[0].CacheKey)
	require.NotEqual(t, first.Commands[len(first.Commands)-1].CacheKey, second.Commands[len(second.Commands)-1].CacheKey)
}

func TestBuildPlanFullSourceStaticTagHasNoChartTags(t *testing.T) {
	repo := writeFullSourceRepo(t, localProjectYAML)
	sourceRoot := t.TempDir()
	contextDir := writeLocalProjectContext(t, sourceRoot)

	plan, err := buildPlanFromRepo(repo, testPackage, ResolveOptions{Mode: ResolveFullSource, SourceRoot: sourceRoot})
	require.NoError(t, err)
	require.Equal(t, testProjectImage, plan.ProjectImages[0].Image)
	require.Empty(t, plan.ProjectImages[0].Tag)
	require.Empty(t, plan.Commands[len(plan.Commands)-1].ChartImageTags)
	require.Equal(t, contextDir, plan.ProjectImages[0].Context)
}

func TestBuildPlanFullSourceRejectsDynamicTagOnGitBranch(t *testing.T) {
	repo := writeFullSourceRepo(t, `images:
  - image: ghcr.io/labring/sealos-user-controller
    tag: 0.1.0-{{ .Commit }}
    source:
      type: git
      url: https://example.com/repo.git
      ref: main
      context: .
`)

	_, err := buildPlanFromRepo(repo, testPackage, fullSourceOptions())
	require.ErrorContains(t, err, "package "+testPackageRef)
	require.ErrorContains(t, err, "full 40-character commit SHA")
}
