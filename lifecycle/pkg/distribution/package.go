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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/containers/image/v5/docker/reference"

	"github.com/labring/sealos/pkg/constants"
)

const (
	// excludedVCSDir is left out of cache-key hashes: it changes with every
	// clone without changing the build inputs.
	excludedVCSDir = ".git"
	// vcsHeadFile identifies the checked-out commit of a git clone; hashing it
	// keys a source by commit independently of the clone path and of build
	// outputs.
	vcsHeadFile = "HEAD"
)

var ErrPackageNotFound = errors.New("package definition not found")
var ErrSourceUnavailable = errors.New("no usable package source")

// PackageRef is a minimal name+version reference.
type PackageRef struct {
	Name    string `json:"name" yaml:"name"`
	Version string `json:"version" yaml:"version"`
}

func (r PackageRef) Ref() string {
	return r.Name + "@" + r.Version
}

// Remote identifies a container image optionally pinned by content digest.
type Remote struct {
	Image  string `json:"image" yaml:"image"`
	Digest string `json:"digest,omitempty" yaml:"digest,omitempty"`
}

func (r Remote) Reference() string {
	if r.Digest == "" {
		return r.Image
	}
	return r.Image + "@" + r.Digest
}

const (
	PackageInitLabel    = "init"
	PackageCleanupLabel = "sealos.io/package-clean"
)

// ValidateCleanupPath validates the path declared by PackageCleanupLabel.
func ValidateCleanupPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("package cleanup path is empty")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("package cleanup path %q must be absolute", path)
	}
	clean := filepath.Clean(path)
	if clean != path || clean == string(filepath.Separator) || strings.Contains(clean, string(filepath.Separator)+".."+string(filepath.Separator)) || strings.HasSuffix(clean, string(filepath.Separator)+"..") {
		return fmt.Errorf("package cleanup path %q is invalid", path)
	}
	return nil
}

// PackageDependency expresses a SemVer-constrained dependency on a package slot.
type PackageDependency struct {
	Slot    string `json:"slot" yaml:"slot"`
	Version string `json:"version" yaml:"version"`
}

// Package is the pure metadata of a package. It contains no remote image or
// source information; those are provided by the distribution manifest.
type Package struct {
	Name        string              `json:"name" yaml:"name"`
	Version     string              `json:"version" yaml:"version"`
	Description string              `json:"description,omitempty" yaml:"description,omitempty"`
	DependsOn   []PackageDependency `json:"dependsOn,omitempty" yaml:"dependsOn,omitempty"`
}

func (p Package) Ref() string {
	return p.Name + "@" + p.Version
}

// DistributionPackage is a package reference inside a distribution manifest.
// The Ref field uses "name@version" format. The optional Remote field pins
// the package to a specific container image; when omitted the package is
// resolved from source. DependsOn is optional inline dependency metadata.
// When present it makes remote resolution self-contained; when the package
// repository is also available, the inline metadata must match it.
type DistributionPackage struct {
	Ref       string              `json:"ref" yaml:"ref"`
	Remote    *Remote             `json:"remote,omitempty" yaml:"remote,omitempty"`
	DependsOn []PackageDependency `json:"dependsOn,omitempty" yaml:"dependsOn,omitempty"`
}

func (dp DistributionPackage) Name() string {
	name, _, _ := ParseRef(dp.Ref)
	return name
}

func (dp DistributionPackage) Version() string {
	_, version, _ := ParseRef(dp.Ref)
	return version
}

type PackageSummary struct {
	Name    string `json:"name" yaml:"name"`
	Version string `json:"version" yaml:"version"`
}

func (s PackageSummary) Ref() string {
	return s.Name + "@" + s.Version
}

type ResolveMode string

const (
	ResolveRemote ResolveMode = "remote"
	ResolveSource ResolveMode = "source"
	// ResolveFullSource builds both the package image and the project images
	// declared in packages/<name>/<version>/project.yaml from source.
	ResolveFullSource ResolveMode = "full-source"
	ResolveHybrid     ResolveMode = "hybrid"
)

// Valid reports whether mode is a supported package resolution mode.
func (m ResolveMode) Valid() bool {
	switch m {
	case ResolveRemote, ResolveSource, ResolveFullSource, ResolveHybrid:
		return true
	}
	return false
}

type ResolveOptions struct {
	Mode ResolveMode
	// SourceRoot is only used as a base for relative local source paths.
	SourceRoot string
	// BuildCacheDir stores cached build artifacts (container images) by source hash.
	BuildCacheDir string
	WorkDir       string
}

// CacheKeyDir is a directory whose content hash becomes part of a build
// command's cache key. Exclude lists top-level entries, relative to Path,
// that are skipped, for example VCS metadata or generated output.
type CacheKeyDir struct {
	Path    string
	Exclude []string
}

// CacheKeyInputs are hashed at execution time, after sources are
// materialized, to complete a build cache key. Git sources are identified by
// the checked-out commit; local sources by the content hash of their context.
type CacheKeyInputs struct {
	Dirs  []CacheKeyDir
	Files []string
}

type BuildCommand struct {
	Name string
	Args []string
	Dir  string
	// CacheKey is an optional stable component of the build cache key. When
	// set, the key is derived from it plus CacheKeyInputs instead of hashing
	// Dir.
	CacheKey       string
	CacheKeyInputs CacheKeyInputs
	// ChartImageTags maps image repositories to the tags their chart values
	// must use. The installer injects them into the chart values files of the
	// build context before the command runs and restores the files afterwards.
	ChartImageTags map[string]string
}

// ProjectImagePlan describes one project image stage of a BuildPlan. Its
// commands are flattened into BuildPlan.Commands ahead of the package build.
type ProjectImagePlan struct {
	Image string
	// Tag is the resolved dynamic tag. It is empty when the declaration is
	// static.
	Tag     string
	Source  ProjectSource
	Context string
	// CacheKey and CacheKeyInputs identify the project image in the build
	// cache; the package build folds them into its own key.
	CacheKey       string
	CacheKeyInputs CacheKeyInputs
}

type BuildPlan struct {
	PackageRef    string
	Image         string
	ProjectImages []ProjectImagePlan
	Commands      []BuildCommand
	// CleanupDirs lists temporary directories owned by the plan, such as
	// source clones, that are removed after the commands ran.
	CleanupDirs []string
}

// CacheKeyHash derives a build cache key from its parts. Parts are NUL
// separated so a multi-line build script cannot be confused with adjacent
// parts.
func CacheKeyHash(parts ...string) string {
	h := sha256.New()
	for index, part := range parts {
		if index > 0 {
			_, _ = h.Write([]byte{0})
		}
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CleanupBuildPlan removes the temporary directories owned by a build plan.
func CleanupBuildPlan(plan *BuildPlan) {
	if plan == nil {
		return
	}
	for _, dir := range plan.CleanupDirs {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
	}
}

type ResolvedPackage struct {
	Package      Package
	Image        string
	Dependencies []string
	Build        *BuildPlan
}

// DefaultBuildCacheDir returns the default cache directory for build artifacts.
func DefaultBuildCacheDir() string {
	if cacheHome := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); cacheHome != "" {
		return filepath.Join(cacheHome, "sealos", "build")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".cache", "sealos", "build")
	}
	return filepath.Join(os.TempDir(), "sealos", "build")
}

// ResolvePackages resolves a distribution manifest into an ordered list of
// ResolvedPackages. For remote mode, each DistributionPackage must provide a
// Remote image. For source mode, packages are loaded from the packageRepo and
// their build context is prepared. For full-source mode, the project images
// declared in project.yaml are built from source before the package image. For
// hybrid mode, remote is preferred and source is used as a fallback when no
// remote is available.
func ResolvePackages(manifest *Manifest, options ResolveOptions) ([]ResolvedPackage, error) {
	if manifest == nil {
		return nil, errors.New("distribution manifest is nil")
	}
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	if options.Mode == "" {
		options.Mode = ResolveRemote
	}
	if !options.Mode.Valid() {
		return nil, fmt.Errorf("unsupported package resolution mode %q", options.Mode)
	}

	// Resolve all DistributionPackage refs into full Package metadata.
	// Dependency metadata comes from inline dependsOn or the packageRepo.
	packages, err := resolveDistributionPackages(manifest)
	if err != nil {
		return nil, err
	}

	graph, err := resolvePackageGraph(packages)
	if err != nil {
		return nil, err
	}
	resolved := make([]ResolvedPackage, 0, len(graph))
	cleanupBuildPlans := func() {
		for index := range resolved {
			CleanupBuildPlan(resolved[index].Build)
		}
	}
	for _, node := range graph {
		// Find the corresponding DistributionPackage to get the remote image
		dp := findDistributionPackage(manifest.Packages, node.Package.Ref())

		item := ResolvedPackage{
			Package:      node.Package,
			Image:        "",
			Dependencies: append([]string(nil), node.Dependencies...),
		}

		// Determine the image source
		useRemote := false
		useSource := false
		switch options.Mode {
		case ResolveRemote:
			if dp == nil || dp.Remote == nil {
				cleanupBuildPlans()
				return nil, fmt.Errorf("package %s: remote mode requires a remote image in the distribution", node.Package.Ref())
			}
			useRemote = true
		case ResolveSource, ResolveFullSource:
			useSource = true
		case ResolveHybrid:
			if dp != nil && dp.Remote != nil {
				useRemote = true
			} else {
				useSource = true
			}
		}

		if useRemote {
			item.Image = dp.Remote.Reference()
		}

		if useSource {
			// In source or hybrid mode, prepare the build plan
			plan, err := buildPlanFromRepo(manifest.PackageRepo, node.Package, options)
			if err != nil {
				if options.Mode == ResolveHybrid && errors.Is(err, ErrSourceUnavailable) {
					// Hybrid: if source is unavailable but remote was already set, use remote
					if item.Image != "" {
						resolved = append(resolved, item)
						continue
					}
				}
				cleanupBuildPlans()
				return nil, fmt.Errorf("prepare package %s source: %w", node.Package.Ref(), err)
			}
			item.Image = plan.Image
			item.Build = &plan
		}

		resolved = append(resolved, item)
	}
	return resolved, nil
}

// resolveDistributionPackages converts DistributionPackage refs to full Package
// metadata. Dependency metadata comes from the inline dependsOn field when
// present; otherwise it is loaded from the packageRepo. When both are
// available, the inline metadata must match the repository metadata.
func resolveDistributionPackages(manifest *Manifest) ([]Package, error) {
	packages := make([]Package, 0, len(manifest.Packages))
	for _, dp := range manifest.Packages {
		name, version, err := ParseRef(dp.Ref)
		if err != nil {
			return nil, fmt.Errorf("invalid package ref %q: %w", dp.Ref, err)
		}
		pkg := Package{
			Name:      name,
			Version:   version,
			DependsOn: dp.DependsOn,
		}

		if manifest.PackageRepo != "" {
			loaded, err := loadPackageFromRepo(manifest.PackageRepo, name, version)
			switch {
			case err == nil:
				if dp.DependsOn != nil && !dependenciesEqual(dp.DependsOn, loaded.DependsOn) {
					return nil, fmt.Errorf("package %s: inline dependsOn does not match package repository metadata", dp.Ref)
				}
				if dp.DependsOn == nil {
					pkg.DependsOn = loaded.DependsOn
				}
				pkg.Description = loaded.Description
			case dp.DependsOn == nil:
				// Without inline dependency metadata the repository is the only
				// source of ordering information. Failing here prevents a remote
				// packageRepo URL from silently resolving packages with no
				// dependencies and installing them out of order.
				return nil, fmt.Errorf("load package %s metadata: %w; add dependsOn to the distribution package entry or use a local packageRepo checkout", dp.Ref, err)
			}
		}
		packages = append(packages, pkg)
	}
	return packages, nil
}

// dependenciesEqual compares dependency sets by slot and version constraint.
func dependenciesEqual(left, right []PackageDependency) bool {
	if len(left) != len(right) {
		return false
	}
	bySlot := make(map[string]string, len(left))
	for _, dependency := range left {
		bySlot[strings.TrimSpace(dependency.Slot)] = strings.TrimSpace(dependency.Version)
	}
	for _, dependency := range right {
		version, ok := bySlot[strings.TrimSpace(dependency.Slot)]
		if !ok || version != strings.TrimSpace(dependency.Version) {
			return false
		}
	}
	return true
}

func findDistributionPackage(dps []DistributionPackage, ref string) *DistributionPackage {
	for i := range dps {
		if dps[i].Ref == ref {
			return &dps[i]
		}
	}
	return nil
}

// buildPlanFromRepo constructs a BuildPlan for a package by finding its build
// context inside the packageRepo. In full-source mode the plan also contains
// the project image stages declared in project.yaml, which run before the
// package build.
func buildPlanFromRepo(repo string, pkg Package, options ResolveOptions) (BuildPlan, error) {
	if strings.TrimSpace(repo) == "" {
		return BuildPlan{}, fmt.Errorf("%w: package %s has no packageRepo and no remote image", ErrSourceUnavailable, pkg.Ref())
	}

	fullSource := options.Mode == ResolveFullSource

	// Resolve the repository path
	repoRoot, isRemote, err := resolveRepoPath(repo)
	if err != nil {
		return BuildPlan{}, fmt.Errorf("resolve package repo for %s: %w", pkg.Ref(), err)
	}

	// Project image declarations are read while the plan is built, so
	// full-source mode requires a local package repository checkout.
	if isRemote && fullSource {
		return BuildPlan{}, fmt.Errorf("package %s: %s mode requires a local package repository checkout, but packageRepo %q is a git URL", pkg.Ref(), ResolveFullSource, repo)
	}

	// If remote (git URL), clone it
	if isRemote {
		tmpDir, err := os.MkdirTemp(os.TempDir(), "sealos-pkgrepo-*")
		if err != nil {
			return BuildPlan{}, fmt.Errorf("create temp directory for package repo clone: %w", err)
		}
		buildCtx := filepath.Join(tmpDir, "packages", pkg.Name, pkg.Version)
		image := packageImageRef(pkg, "")
		plan := BuildPlan{
			PackageRef:  pkg.Ref(),
			Image:       image,
			CleanupDirs: []string{tmpDir},
			Commands: []BuildCommand{
				{Name: "git", Args: []string{"clone", "--depth", "1", "--no-checkout", repo, tmpDir}},
				{Name: "git", Args: []string{"-C", tmpDir, "checkout", "--detach", "HEAD"}},
				packageBuildCommand(pkg, image, buildCtx, false, nil),
			},
		}
		return plan, nil
	}

	// Local path
	buildCtx := filepath.Join(repoRoot, "packages", pkg.Name, pkg.Version)
	if _, err := os.Stat(buildCtx); err != nil {
		return BuildPlan{}, fmt.Errorf("%w: package %s build context not found at %s: %v", ErrSourceUnavailable, pkg.Ref(), buildCtx, err)
	}
	kubefile := filepath.Join(buildCtx, "Kubefile")
	if _, err := os.Stat(kubefile); err != nil {
		return BuildPlan{}, fmt.Errorf("%w: package %s Kubefile not found at %s: %v", ErrSourceUnavailable, pkg.Ref(), kubefile, err)
	}

	image := packageImageRef(pkg, "")
	plan := BuildPlan{PackageRef: pkg.Ref(), Image: image}
	if fullSource {
		projects, err := LoadProjectImages(repoRoot, pkg.Name, pkg.Version)
		if err != nil {
			return BuildPlan{}, fmt.Errorf("package %s: %w", pkg.Ref(), err)
		}
		if err := appendProjectImagePlans(&plan, projects, pkg.Ref(), buildCtx, repoRoot, options.SourceRoot); err != nil {
			CleanupBuildPlan(&plan)
			return BuildPlan{}, err
		}
	}
	// Locally built project images exist only in the containers store, so the
	// package build must embed them from there instead of pulling them.
	plan.Commands = append(plan.Commands, packageBuildCommand(pkg, image, buildCtx, len(plan.ProjectImages) > 0, plan.ProjectImages))
	return plan, nil
}

// appendProjectImagePlans adds the project image stages of a package to the
// plan: each stage materializes its source, runs the optional build script,
// and builds the image.
// repoRoot is the package repository root, used as the base of relative local
// source paths when sourceRoot is empty.
func appendProjectImagePlans(plan *BuildPlan, projects *ProjectImages, pkgRef, buildCtx, repoRoot, sourceRoot string) error {
	if projects == nil {
		return nil
	}
	plan.ProjectImages = make([]ProjectImagePlan, 0, len(projects.Images))
	tagsByRepo := make(map[string]string, len(projects.Images))
	resolvedImages := make(map[string]string, len(projects.Images))
	for _, project := range projects.Images {
		// Errors carry the package and image so a declaration problem is
		// attributable before any command runs.
		contextDir, inputs, materialize, cleanupDir, err := projectSourceContext(project.Source, sourceRoot, repoRoot)
		if err != nil {
			return fmt.Errorf("package %s project image %s: %w", pkgRef, project.Image, err)
		}
		if cleanupDir != "" {
			plan.CleanupDirs = append(plan.CleanupDirs, cleanupDir)
		}
		tag, err := ResolveProjectImageTag(project, contextDir)
		if err != nil {
			return fmt.Errorf("package %s project image %s: %w", pkgRef, project.Image, err)
		}
		image := project.Image
		if tag != "" {
			repo, err := ProjectImageRepository(project.Image)
			if err != nil {
				return fmt.Errorf("package %s project image %s: %w", pkgRef, project.Image, err)
			}
			image = repo + ":" + tag
			if previous, exists := tagsByRepo[repo]; exists && previous != tag {
				return fmt.Errorf("package %s declares project images with conflicting tags %q and %q for repository %s", pkgRef, previous, tag, repo)
			}
			tagsByRepo[repo] = tag
		}
		if previous, exists := resolvedImages[image]; exists {
			return fmt.Errorf("package %s project images %s and %s resolve to the same reference %s", pkgRef, previous, project.Image, image)
		}
		resolvedImages[image] = project.Image
		imagePlan := ProjectImagePlan{
			Image:          image,
			Tag:            tag,
			Source:         project.Source,
			Context:        contextDir,
			CacheKey:       projectCacheKey(image, tag, project.Source),
			CacheKeyInputs: inputs,
		}
		plan.Commands = append(plan.Commands, materialize...)
		if script := project.Source.Build; script != "" {
			plan.Commands = append(plan.Commands, projectBuildScriptCommand(script, contextDir, buildCtx))
		}
		file := project.Source.File
		if file == "" {
			file = DefaultProjectDockerfile
		}
		plan.Commands = append(plan.Commands, BuildCommand{
			Name:           "sealos",
			Args:           buildArgs(image, contextDir, file, false),
			Dir:            contextDir,
			CacheKey:       imagePlan.CacheKey,
			CacheKeyInputs: inputs,
		})
		plan.ProjectImages = append(plan.ProjectImages, imagePlan)
	}
	return nil
}

// projectSourceContext resolves the build context and cache-key inputs of a
// project source, plus the commands that materialize it. Git sources are
// cloned into a temporary directory at execution time, so cleanupDir is set
// for them.
func projectSourceContext(source ProjectSource, sourceRoot, repoRoot string) (contextDir string, inputs CacheKeyInputs, materialize []BuildCommand, cleanupDir string, err error) {
	switch source.Type {
	case ProjectSourceGit:
		cloneDir, err := os.MkdirTemp(os.TempDir(), "sealos-project-src-*")
		if err != nil {
			return "", CacheKeyInputs{}, nil, "", fmt.Errorf("create temp directory for project source clone: %w", err)
		}
		// Fetch the ref explicitly: unlike clone --branch this also accepts a
		// commit SHA.
		materialize = []BuildCommand{
			{Name: "git", Args: []string{"clone", "--depth", "1", "--no-checkout", source.URL, cloneDir}},
			{Name: "git", Args: []string{"-C", cloneDir, "fetch", "--depth", "1", "origin", source.Ref}},
			{Name: "git", Args: []string{"-C", cloneDir, "checkout", "--detach", "FETCH_HEAD"}},
		}
		inputs = CacheKeyInputs{Files: []string{filepath.Join(cloneDir, excludedVCSDir, vcsHeadFile)}}
		return filepath.Join(cloneDir, source.Context), inputs, materialize, cloneDir, nil
	case ProjectSourceLocal:
		root, err := resolveLocalProjectPath(source.Path, sourceRoot, repoRoot)
		if err != nil {
			return "", CacheKeyInputs{}, nil, "", err
		}
		contextDir = filepath.Join(root, source.Context)
		if info, err := os.Stat(contextDir); err != nil {
			return "", CacheKeyInputs{}, nil, "", fmt.Errorf("build context not found at %s: %w", contextDir, err)
		} else if !info.IsDir() {
			return "", CacheKeyInputs{}, nil, "", fmt.Errorf("build context %s is not a directory", contextDir)
		}
		inputs = CacheKeyInputs{Dirs: []CacheKeyDir{{Path: contextDir, Exclude: []string{excludedVCSDir}}}}
		return contextDir, inputs, nil, "", nil
	default:
		return "", CacheKeyInputs{}, nil, "", fmt.Errorf("unsupported source type %q", source.Type)
	}
}

// resolveLocalProjectPath resolves a local project source path. Relative
// paths are resolved against sourceRoot when set, otherwise against the
// package repository root.
func resolveLocalProjectPath(path, sourceRoot, repoRoot string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	base := strings.TrimSpace(sourceRoot)
	if base == "" {
		base = repoRoot
	}
	abs, err := filepath.Abs(filepath.Join(base, path))
	if err != nil {
		return "", fmt.Errorf("resolve local source path %q: %w", path, err)
	}
	return abs, nil
}

// projectBuildScriptCommand returns the command that runs a project build
// script inside the project context.
func projectBuildScriptCommand(script, contextDir, buildCtx string) BuildCommand {
	return BuildCommand{
		Name: "env",
		Args: []string{
			"GOOS=" + runtime.GOOS,
			"GOARCH=" + runtime.GOARCH,
			"TARGETARCH=" + runtime.GOARCH,
			"SEALOS_PROJECT_CONTEXT=" + contextDir,
			"SEALOS_PACKAGE_CONTEXT=" + buildCtx,
			"sh", "-c", script,
		},
		Dir: contextDir,
	}
}

// packageBuildCommand returns the package image build command. Its cache key
// covers the package build context and every project image the package
// embeds, so a changed project source invalidates the package image cache.
func packageBuildCommand(pkg Package, image, buildCtx string, preferLocal bool, projects []ProjectImagePlan) BuildCommand {
	command := BuildCommand{
		Name:           "sealos",
		Args:           buildArgs(image, buildCtx, "Kubefile", preferLocal),
		Dir:            buildCtx,
		CacheKey:       packageCacheKey(pkg, projects),
		ChartImageTags: chartImageTags(projects),
		CacheKeyInputs: CacheKeyInputs{Dirs: []CacheKeyDir{{
			Path:    buildCtx,
			Exclude: []string{excludedVCSDir, constants.RegistryDirName},
		}}},
	}
	for _, project := range projects {
		command.CacheKeyInputs.Dirs = append(command.CacheKeyInputs.Dirs, project.CacheKeyInputs.Dirs...)
		command.CacheKeyInputs.Files = append(command.CacheKeyInputs.Files, project.CacheKeyInputs.Files...)
	}
	return command
}

// chartImageTags returns the repository-to-tag map of the project images of a
// package that declare a tag. Declarations without a tag are omitted because
// the chart already references the declared image reference.
func chartImageTags(projects []ProjectImagePlan) map[string]string {
	var tags map[string]string
	for _, project := range projects {
		if project.Tag == "" {
			continue
		}
		repo, err := ProjectImageRepository(project.Image)
		if err != nil {
			continue
		}
		if tags == nil {
			tags = make(map[string]string, len(projects))
		}
		tags[repo] = project.Tag
	}
	return tags
}

// projectCacheKey identifies a project image by its resolved reference and
// source declaration. The source content is folded in at execution time
// through CacheKeyInputs.
func projectCacheKey(image, tag string, source ProjectSource) string {
	parts := []string{
		"project-image-v1",
		image,
	}
	if tag != "" {
		// The resolved tag is part of the key even though image already
		// contains it: a rebase can move the commit without changing the
		// source hash, and the cached image must still be rebuilt under the
		// new tag.
		parts = append(parts, "tag="+tag)
	}
	parts = append(parts,
		string(source.Type),
		source.URL,
		source.Ref,
		source.Path,
		source.Context,
		source.File,
		source.Build,
	)
	return CacheKeyHash(parts...)
}

// packageCacheKey identifies a package image by its reference and the project
// images it embeds. The package build context is folded in at execution time
// through CacheKeyInputs.
func packageCacheKey(pkg Package, projects []ProjectImagePlan) string {
	parts := []string{"package-image-v1", pkg.Ref()}
	for _, project := range projects {
		parts = append(parts, project.CacheKey)
	}
	return CacheKeyHash(parts...)
}

func buildArgs(image, contextDir, file string, preferLocal bool) []string {
	args := []string{"build", "-t", image}
	if preferLocal {
		args = append(args, "--prefer-local-images")
	}
	return append(args, "-f", filepath.Join(contextDir, file), contextDir)
}

func packageImageRef(pkg Package, fallbackImage string) string {
	if fallbackImage != "" {
		return fallbackImage
	}
	return fmt.Sprintf("sealos-pkg/%s:%s", pkg.Name, pkg.Version)
}

type packageGraphNode struct {
	Package      Package
	Dependencies []string
}

func resolvePackageGraph(packages []Package) ([]packageGraphNode, error) {
	byRef := make(map[string]int, len(packages))
	bySlot := make(map[string][]int, len(packages))
	versions := make([]*semver.Version, len(packages))
	for index, pkg := range packages {
		if _, ok := byRef[pkg.Ref()]; ok {
			return nil, fmt.Errorf("duplicate package %q", pkg.Ref())
		}
		byRef[pkg.Ref()] = index
		bySlot[pkg.Name] = append(bySlot[pkg.Name], index)
		version, err := semver.NewVersion(strings.TrimSpace(pkg.Version))
		if err != nil {
			return nil, fmt.Errorf("package %s has invalid SemVer version %q: %w", pkg.Ref(), pkg.Version, err)
		}
		versions[index] = version
	}

	indegree := make([]int, len(packages))
	dependents := make([][]int, len(packages))
	dependencies := make([][]string, len(packages))
	for index, pkg := range packages {
		seenSlots := make(map[string]struct{}, len(pkg.DependsOn))
		for _, dependency := range pkg.DependsOn {
			slot := strings.TrimSpace(dependency.Slot)
			constraintText := strings.TrimSpace(dependency.Version)
			if slot == "" {
				return nil, fmt.Errorf("package %s has an empty dependency slot", pkg.Ref())
			}
			if constraintText == "" {
				return nil, fmt.Errorf("package %s has an empty version constraint for dependency slot %q", pkg.Ref(), slot)
			}
			if _, ok := seenSlots[slot]; ok {
				return nil, fmt.Errorf("package %s contains duplicate dependency slot %q", pkg.Ref(), slot)
			}
			seenSlots[slot] = struct{}{}
			if slot == pkg.Name {
				return nil, fmt.Errorf("package %s cannot depend on itself", pkg.Ref())
			}

			constraint, err := semver.NewConstraint(constraintText)
			if err != nil {
				return nil, fmt.Errorf("package %s has invalid version constraint %q for dependency slot %q: %w", pkg.Ref(), constraintText, slot, err)
			}
			candidates := bySlot[slot]
			matches := make([]int, 0, len(candidates))
			for _, candidate := range candidates {
				if constraint.Check(versions[candidate]) {
					matches = append(matches, candidate)
				}
			}
			switch len(matches) {
			case 0:
				if len(candidates) == 0 {
					return nil, fmt.Errorf("package %s depends on missing package slot %q", pkg.Ref(), slot)
				}
				return nil, fmt.Errorf("package %s has no selected package in slot %q matching version constraint %q", pkg.Ref(), slot, constraintText)
			case 1:
				dependencyIndex := matches[0]
				dependencyRef := packages[dependencyIndex].Ref()
				dependencies[index] = append(dependencies[index], dependencyRef)
				indegree[index]++
				dependents[dependencyIndex] = append(dependents[dependencyIndex], index)
			default:
				refs := make([]string, 0, len(matches))
				for _, match := range matches {
					refs = append(refs, packages[match].Ref())
				}
				return nil, fmt.Errorf("package %s dependency slot %q with constraint %q matches multiple selected packages: %s", pkg.Ref(), slot, constraintText, strings.Join(refs, ", "))
			}
		}
	}

	ready := make([]int, 0, len(packages))
	for index, degree := range indegree {
		if degree == 0 {
			ready = append(ready, index)
		}
	}
	ordered := make([]packageGraphNode, 0, len(packages))
	for len(ready) > 0 {
		index := ready[0]
		ready = ready[1:]
		ordered = append(ordered, packageGraphNode{
			Package:      packages[index],
			Dependencies: dependencies[index],
		})
		for _, dependent := range dependents[index] {
			indegree[dependent]--
			if indegree[dependent] == 0 {
				insertStableIndex(&ready, dependent)
			}
		}
	}
	if len(ordered) != len(packages) {
		cycle := make([]string, 0)
		for index, degree := range indegree {
			if degree > 0 {
				cycle = append(cycle, packages[index].Ref())
			}
		}
		return nil, fmt.Errorf("package dependency cycle detected: %s", strings.Join(cycle, ", "))
	}
	return ordered, nil
}

// orderPackages returns a stable topological ordering.
func orderPackages(packages []Package) ([]Package, error) {
	graph, err := resolvePackageGraph(packages)
	if err != nil {
		return nil, err
	}
	ordered := make([]Package, 0, len(graph))
	for _, node := range graph {
		ordered = append(ordered, node.Package)
	}
	return ordered, nil
}

func insertStableIndex(values *[]int, value int) {
	items := *values
	position := sort.SearchInts(items, value)
	items = append(items, 0)
	copy(items[position+1:], items[position:])
	items[position] = value
	*values = items
}

func (p Package) Validate() error {
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("package name is required")
	}
	if strings.TrimSpace(p.Version) == "" {
		return errors.New("package version is required")
	}
	if _, err := semver.NewVersion(strings.TrimSpace(p.Version)); err != nil {
		return fmt.Errorf("package %s has invalid SemVer version %q: %w", p.Ref(), p.Version, err)
	}
	seenDependencySlots := make(map[string]struct{}, len(p.DependsOn))
	for _, dependency := range p.DependsOn {
		slot := strings.TrimSpace(dependency.Slot)
		if slot == "" {
			return fmt.Errorf("package %s has an empty dependency slot", p.Ref())
		}
		if !validRefComponent(slot) || strings.ContainsRune(slot, '@') {
			return fmt.Errorf("package %s has invalid dependency slot %q", p.Ref(), dependency.Slot)
		}
		if _, ok := seenDependencySlots[slot]; ok {
			return fmt.Errorf("package %s contains duplicate dependency slot %q", p.Ref(), slot)
		}
		seenDependencySlots[slot] = struct{}{}
		if slot == strings.TrimSpace(p.Name) {
			return fmt.Errorf("package %s cannot depend on itself", p.Ref())
		}
		constraint := strings.TrimSpace(dependency.Version)
		if constraint == "" {
			return fmt.Errorf("package %s has an empty version constraint for dependency slot %q", p.Ref(), slot)
		}
		if _, err := semver.NewConstraint(constraint); err != nil {
			return fmt.Errorf("package %s has invalid version constraint %q for dependency slot %q: %w", p.Ref(), constraint, slot, err)
		}
	}
	if len(p.DependsOn) > 0 {
		if _, err := semver.NewVersion(strings.TrimSpace(p.Version)); err != nil {
			return fmt.Errorf("package %s self-version is not SemVer when dependsOn is set: %w", p.Ref(), err)
		}
	}
	return nil
}

func validateRemote(r Remote) error {
	if strings.TrimSpace(r.Image) == "" {
		return errors.New("image reference is required")
	}
	ref, err := reference.ParseNormalizedNamed(r.Image)
	if err != nil {
		return fmt.Errorf("invalid image reference %q: %w", r.Image, err)
	}
	if !reference.IsNameOnly(ref) {
		return nil
	}
	return nil
}
