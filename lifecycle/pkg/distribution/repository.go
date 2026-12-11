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
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

const (
	// DefaultRepositoryURL is the package repository used when no other
	// repository is configured. It matches the repository documented in
	// lifecycle/README.md.
	DefaultRepositoryURL = "https://github.com/dinoallo/sealos-package-repository.git"
	// DefaultRepositoryRef is the default branch of DefaultRepositoryURL.
	DefaultRepositoryRef = "master"
	// RepositoryMaxAge controls how often a cached repository is refreshed
	// when --refresh is not used explicitly.
	RepositoryMaxAge   = 24 * time.Hour
	repositorySyncFile = ".sealos-sync"
	repositoryRefFile  = ".sealos-ref"
)

var ErrRepositoryNotFound = errors.New("package repository not found")

// RepositoryConfig describes where a package repository comes from and how
// its local cache is managed. Refresh and Offline are runtime options and are
// not persisted to the configuration file.
type RepositoryConfig struct {
	URL      string `json:"url,omitempty" yaml:"url,omitempty"`
	Ref      string `json:"ref,omitempty" yaml:"ref,omitempty"`
	CacheDir string `json:"cacheDir,omitempty" yaml:"cacheDir,omitempty"`
	Refresh  bool   `json:"-" yaml:"-"`
	Offline  bool   `json:"-" yaml:"-"`
}

type repositoryConfigFile struct {
	Repository RepositoryConfig `json:"repository" yaml:"repository"`
}

// Repository is a readable package repository checkout.
type Repository struct {
	Root string
	URL  string
	Ref  string
}

// RepositoryStatus reports the state of a repository cache.
type RepositoryStatus struct {
	Root      string
	URL       string
	Ref       string
	Commit    string
	LastSync  time.Time
	Stale     bool
	Available bool
}

// distributionFile is the on-disk representation of a distribution. Package
// entries use the DistributionPackage format (ref + optional remote +
// optional inline dependsOn).
type distributionFile struct {
	Name        string            `json:"name" yaml:"name"`
	Version     string            `json:"version" yaml:"version"`
	Description string            `json:"description,omitempty" yaml:"description,omitempty"`
	PackageRepo string            `json:"packageRepo,omitempty" yaml:"packageRepo,omitempty"`
	Packages    []json.RawMessage `json:"packages" yaml:"packages"`
}

// DefaultRepositoryConfig returns the built-in repository configuration.
func DefaultRepositoryConfig() RepositoryConfig {
	return normalizeRepositoryConfig(RepositoryConfig{})
}

// DefaultRepositoryConfigPath returns the persistent repository configuration
// file path.
func DefaultRepositoryConfigPath() string {
	if configHome := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); configHome != "" {
		return filepath.Join(configHome, "sealos", "config.yaml")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "sealos", "config.yaml")
	}
	return filepath.Join(os.TempDir(), "sealos", "config.yaml")
}

// DefaultRepositoryCacheRoot returns the root directory for repository
// caches.
func DefaultRepositoryCacheRoot() string {
	if cacheHome := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); cacheHome != "" {
		return filepath.Join(cacheHome, "sealos", "package-repos")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "sealos", "package-repos")
	}
	return filepath.Join(os.TempDir(), "sealos", "package-repos")
}

// RepositoryConfigFromFile reads the repository section of a configuration
// file. A missing file is not an error.
func RepositoryConfigFromFile(path string) (RepositoryConfig, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return RepositoryConfig{}, nil
	}
	if err != nil {
		return RepositoryConfig{}, fmt.Errorf("read repository config %q: %w", path, err)
	}
	config := repositoryConfigFile{}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return RepositoryConfig{}, fmt.Errorf("decode repository config %q: %w", path, err)
	}
	return config.Repository, nil
}

// RepositoryConfigFromEnv reads repository overrides from the environment.
func RepositoryConfigFromEnv(lookup func(string) (string, bool)) RepositoryConfig {
	var config RepositoryConfig
	if lookup == nil {
		return config
	}
	get := func(key string) string {
		value, _ := lookup(key)
		return strings.TrimSpace(value)
	}
	config.URL = get("SEALOS_PACKAGE_REPO")
	config.Ref = get("SEALOS_PACKAGE_REPO_REF")
	config.CacheDir = get("SEALOS_PACKAGE_REPO_CACHE")
	return config
}

// LoadRepositoryConfig loads repository configuration from the persistent
// config file and the environment, then applies built-in defaults.
func LoadRepositoryConfig() (RepositoryConfig, error) {
	fileConfig, err := RepositoryConfigFromFile(DefaultRepositoryConfigPath())
	if err != nil {
		return RepositoryConfig{}, err
	}
	config := mergeRepositoryConfig(RepositoryConfig{}, fileConfig)
	config = mergeRepositoryConfig(config, RepositoryConfigFromEnv(os.LookupEnv))
	return normalizeRepositoryConfig(config), nil
}

func mergeRepositoryConfig(base, override RepositoryConfig) RepositoryConfig {
	if strings.TrimSpace(override.URL) != "" {
		base.URL = override.URL
	}
	if strings.TrimSpace(override.Ref) != "" {
		base.Ref = override.Ref
	}
	if strings.TrimSpace(override.CacheDir) != "" {
		base.CacheDir = override.CacheDir
	}
	base.Refresh = override.Refresh || base.Refresh
	base.Offline = override.Offline || base.Offline
	return base
}

func normalizeRepositoryConfig(config RepositoryConfig) RepositoryConfig {
	config.URL = strings.TrimSpace(config.URL)
	config.Ref = strings.TrimSpace(config.Ref)
	config.CacheDir = strings.TrimSpace(config.CacheDir)
	if config.URL == "" {
		config.URL = DefaultRepositoryURL
	}
	if config.Ref == "" {
		config.Ref = DefaultRepositoryRef
	}
	if config.CacheDir == "" {
		config.CacheDir = RepositoryCachePathForRef(config.URL, config.Ref, DefaultRepositoryCacheRoot())
	}
	return config
}

// RepositoryCachePath returns a stable cache path for a repository URL.
func RepositoryCachePath(url, cacheRoot string) string {
	return repositoryCachePathKey(url, cacheRoot)
}

// RepositoryCachePathForRef returns a stable cache path for a repository URL
// and ref. Different refs get independent caches.
func RepositoryCachePathForRef(url, ref, cacheRoot string) string {
	return repositoryCachePathKey(url+"\x00"+ref, cacheRoot)
}

func repositoryCachePathKey(key, cacheRoot string) string {
	if strings.TrimSpace(cacheRoot) == "" {
		cacheRoot = DefaultRepositoryCacheRoot()
	}
	hash := sha256.Sum256([]byte(key))
	return filepath.Join(cacheRoot, hex.EncodeToString(hash[:8]))
}

// OpenRepository returns a readable repository, syncing the cache when it is
// missing, stale, or when Refresh is set. With Offline set, only the existing
// cache is used and any missing or invalid cache is an error.
func OpenRepository(ctx context.Context, config RepositoryConfig) (*Repository, error) {
	config = normalizeRepositoryConfig(config)
	if config.Offline {
		return openCachedRepository(config)
	}

	needsSync, err := repositoryNeedsSync(config)
	if err != nil {
		return nil, err
	}
	if needsSync || config.Refresh {
		if err := syncRepository(ctx, config); err != nil {
			return nil, err
		}
	}
	return openCachedRepository(config)
}

// SyncRepository forces a repository fetch and returns the updated checkout.
func SyncRepository(ctx context.Context, config RepositoryConfig) (*Repository, error) {
	config = normalizeRepositoryConfig(config)
	config.Refresh = true
	config.Offline = false
	return OpenRepository(ctx, config)
}

// OpenLocalRepository opens an existing local repository checkout without
// syncing.
func OpenLocalRepository(root string) (*Repository, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve repository root %q: %w", root, err)
	}
	if err := validateRepositoryRoot(root); err != nil {
		return nil, err
	}
	return &Repository{Root: root}, nil
}

// RepositoryStatusFor reports cache status without modifying it.
func RepositoryStatusFor(config RepositoryConfig) (RepositoryStatus, error) {
	config = normalizeRepositoryConfig(config)
	status := RepositoryStatus{
		Root:  config.CacheDir,
		URL:   config.URL,
		Ref:   config.Ref,
		Stale: true,
	}
	if _, err := os.Stat(config.CacheDir); errors.Is(err, os.ErrNotExist) {
		return status, nil
	} else if err != nil {
		return status, fmt.Errorf("inspect repository cache %q: %w", config.CacheDir, err)
	}
	status.Available = validateRepositoryRoot(config.CacheDir) == nil
	if status.Available {
		status.Commit, _ = gitOutput(context.Background(), config.CacheDir, "rev-parse", "HEAD")
	}
	status.LastSync, _ = readSyncTime(config.CacheDir)
	cachedRef, refErr := readRepositoryRef(config.CacheDir)
	status.Stale = refErr != nil || cachedRef != config.Ref || status.LastSync.IsZero() || time.Since(status.LastSync) >= RepositoryMaxAge
	return status, nil
}

// Status reports the checkout commit and refresh state.
func (r *Repository) Status() (RepositoryStatus, error) {
	if r == nil {
		return RepositoryStatus{}, errors.New("repository is nil")
	}
	status := RepositoryStatus{Root: r.Root, URL: r.URL, Ref: r.Ref, Available: true}
	status.Commit, _ = gitOutput(context.Background(), r.Root, "rev-parse", "HEAD")
	status.LastSync, _ = readSyncTime(r.Root)
	cachedRef, refErr := readRepositoryRef(r.Root)
	status.Stale = r.Ref != "" && (refErr != nil || cachedRef != r.Ref || status.LastSync.IsZero() || time.Since(status.LastSync) >= RepositoryMaxAge)
	return status, nil
}

// List returns every distribution manifest in the repository.
func (r *Repository) List() ([]Summary, error) {
	if r == nil {
		return nil, errors.New("repository is nil")
	}
	root := filepath.Join(r.Root, "distributions")
	summaries := make([]Summary, 0)
	err := filepath.WalkDir(root, func(filePath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !isManifestFile(filePath) {
			return nil
		}
		ref, err := repositoryFileRef(root, filePath)
		if err != nil {
			return fmt.Errorf("invalid distribution manifest path %s: %w", filePath, err)
		}
		manifest, err := r.loadManifest(filePath)
		if err != nil {
			return err
		}
		if manifest.Ref() != ref {
			return fmt.Errorf("distribution manifest %s does not match its path %s", filePath, ref)
		}
		summaries = append(summaries, Summary{Name: manifest.Name, Version: manifest.Version})
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrRepositoryNotFound, root)
	}
	if err != nil {
		return nil, err
	}
	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].Name == summaries[j].Name {
			return summaries[i].Version < summaries[j].Version
		}
		return summaries[i].Name < summaries[j].Name
	})
	return summaries, nil
}

// Load reads and validates a distribution manifest from the repository. The
// returned manifest's PackageRepo points at the repository checkout so package
// metadata and build contexts resolve locally.
func (r *Repository) Load(ref string) (*Manifest, error) {
	name, version, err := ParseRef(ref)
	if err != nil {
		return nil, err
	}
	filePath := repositoryManifestPath(r.Root, "distributions", name, version)
	manifest, err := r.loadManifest(filePath)
	if err != nil {
		return nil, err
	}
	if manifest.Ref() != ref {
		return nil, fmt.Errorf("distribution manifest %s does not match its path %s", filePath, ref)
	}
	return manifest, nil
}

// Show returns the raw manifest YAML.
func (r *Repository) Show(ref string) (string, error) {
	name, version, err := ParseRef(ref)
	if err != nil {
		return "", err
	}
	filePath := repositoryManifestPath(r.Root, "distributions", name, version)
	if _, err := r.Load(ref); err != nil {
		return "", err
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return "", fmt.Errorf("read distribution manifest %s: %w", filePath, err)
	}
	return string(data), nil
}

// Resolve returns the remote image references for a distribution in
// installation order.
func (r *Repository) Resolve(ref string) ([]string, error) {
	manifest, err := r.Load(ref)
	if err != nil {
		return nil, err
	}
	resolved, err := ResolvePackages(manifest, ResolveOptions{Mode: ResolveRemote})
	if err != nil {
		return nil, err
	}
	images := make([]string, 0, len(resolved))
	for _, item := range resolved {
		images = append(images, item.Image)
	}
	return images, nil
}

func (r *Repository) loadManifest(filePath string) (*Manifest, error) {
	data, err := os.ReadFile(filePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, filePath)
	}
	if err != nil {
		return nil, fmt.Errorf("read distribution manifest %s: %w", filePath, err)
	}
	manifest, err := LoadDistributionFromYAML(data)
	if err != nil {
		return nil, fmt.Errorf("load distribution manifest %s: %w", filePath, err)
	}
	// The manifest lives inside this repository; package metadata and build
	// contexts must resolve from the checkout, not from the canonical URL.
	manifest.PackageRepo = r.Root
	return manifest, nil
}

// LoadDistributionFromYAML parses a distribution manifest directly from
// YAML bytes. Package entries use the DistributionPackage format
// (ref: name@version, remote: optional image reference).
func LoadDistributionFromYAML(data []byte) (*Manifest, error) {
	var doc distributionFile
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode distribution manifest: %w", err)
	}
	if len(doc.Packages) == 0 {
		return nil, fmt.Errorf("distribution manifest has no packages")
	}
	packages := make([]DistributionPackage, 0, len(doc.Packages))
	for index, raw := range doc.Packages {
		var dp DistributionPackage
		if err := json.Unmarshal(raw, &dp); err != nil {
			return nil, fmt.Errorf("decode distribution manifest package %d: %w", index, err)
		}
		packages = append(packages, dp)
	}
	manifest := &Manifest{
		Name:        doc.Name,
		Version:     doc.Version,
		Description: doc.Description,
		PackageRepo: doc.PackageRepo,
		Packages:    packages,
	}
	if err := manifest.Validate(); err != nil {
		return nil, fmt.Errorf("validate distribution manifest: %w", err)
	}
	return manifest, nil
}

// LoadDistributionFromFile reads and validates a distribution manifest file.
func LoadDistributionFromFile(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read distribution manifest %q: %w", path, err)
	}
	return LoadDistributionFromYAML(data)
}

func repositoryFileRef(root, filePath string) (string, error) {
	rel, err := filepath.Rel(root, filePath)
	if err != nil {
		return "", err
	}
	parts := strings.Split(rel, string(os.PathSeparator))
	if len(parts) != 2 || parts[0] == "" || !isManifestFile(filePath) {
		return "", errors.New("manifest must be stored as <name>/<version>.yaml")
	}
	version := strings.TrimSuffix(parts[1], filepath.Ext(parts[1]))
	name, version, err := ParseRef(parts[0] + "@" + version)
	if err != nil {
		return "", err
	}
	return name + "@" + version, nil
}

func repositoryManifestPath(root, category, name, version string) string {
	yamlPath := filepath.Join(root, category, name, version+".yaml")
	if _, err := os.Stat(yamlPath); errors.Is(err, os.ErrNotExist) {
		return filepath.Join(root, category, name, version+".yml")
	}
	return yamlPath
}

func validateRepositoryRoot(root string) error {
	info, err := os.Stat(filepath.Join(root, "distributions"))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrRepositoryNotFound, root)
	}
	if err != nil {
		return fmt.Errorf("inspect repository %q: %w", root, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("repository distributions path is not a directory: %s", root)
	}
	return nil
}

func openCachedRepository(config RepositoryConfig) (*Repository, error) {
	if err := validateRepositoryRoot(config.CacheDir); err != nil {
		return nil, fmt.Errorf("open package repository cache: %w; run `sealos repo sync` or use --offline with a valid cache", err)
	}
	return &Repository{Root: config.CacheDir, URL: config.URL, Ref: config.Ref}, nil
}

func repositoryNeedsSync(config RepositoryConfig) (bool, error) {
	if err := validateRepositoryRoot(config.CacheDir); err != nil {
		if errors.Is(err, ErrRepositoryNotFound) {
			return true, nil
		}
		return false, err
	}
	lastSync, err := readSyncTime(config.CacheDir)
	if err != nil {
		return false, err
	}
	cachedRef, err := readRepositoryRef(config.CacheDir)
	if err != nil {
		return false, err
	}
	return cachedRef != config.Ref || lastSync.IsZero() || time.Since(lastSync) >= RepositoryMaxAge, nil
}

func syncRepository(ctx context.Context, config RepositoryConfig) error {
	if err := os.MkdirAll(filepath.Dir(config.CacheDir), 0o755); err != nil {
		return fmt.Errorf("create repository cache parent: %w", err)
	}
	if _, err := os.Stat(filepath.Join(config.CacheDir, ".git")); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Stat(config.CacheDir); err == nil {
			entries, readErr := os.ReadDir(config.CacheDir)
			if readErr != nil {
				return fmt.Errorf("inspect repository cache %q: %w", config.CacheDir, readErr)
			}
			if len(entries) > 0 {
				return fmt.Errorf("repository cache %q exists but is not a Git checkout", config.CacheDir)
			}
		}
		if err := runGit(ctx, "", "clone", "--branch", config.Ref, "--depth", "1", config.URL, config.CacheDir); err != nil {
			return fmt.Errorf("clone package repository: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("inspect repository cache %q: %w", config.CacheDir, err)
	} else {
		if err := runGit(ctx, config.CacheDir, "fetch", "--depth", "1", "origin", config.Ref); err != nil {
			return fmt.Errorf("update package repository: %w", err)
		}
		if err := runGit(ctx, config.CacheDir, "checkout", "--detach", "FETCH_HEAD"); err != nil {
			return fmt.Errorf("checkout package repository %s: %w", config.Ref, err)
		}
	}
	if err := validateRepositoryRoot(config.CacheDir); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(config.CacheDir, repositorySyncFile), []byte(time.Now().UTC().Format(time.RFC3339Nano)), 0o600); err != nil {
		return fmt.Errorf("record package repository sync time: %w", err)
	}
	if err := os.WriteFile(filepath.Join(config.CacheDir, repositoryRefFile), []byte(config.Ref), 0o600); err != nil {
		return fmt.Errorf("record package repository ref: %w", err)
	}
	return nil
}

func readSyncTime(root string) (time.Time, error) {
	data, err := os.ReadFile(filepath.Join(root, repositorySyncFile))
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read repository sync time: %w", err)
	}
	value, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
	if err != nil {
		return time.Time{}, fmt.Errorf("parse repository sync time: %w", err)
	}
	return value, nil
}

func readRepositoryRef(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, repositoryRefFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read repository ref: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

func runGit(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	output, err := cmd.Output()
	return strings.TrimSpace(string(output)), err
}

// isManifestFile returns true if the file path has a YAML extension.
func isManifestFile(filePath string) bool {
	ext := filepath.Ext(filePath)
	return ext == ".yaml" || ext == ".yml"
}

// LoadBundle loads a distribution manifest from an exported bundle directory
// or tar archive. It returns the manifest, the bundle root, and a cleanup
// function for extracted archives.
func LoadBundle(path string) (*Manifest, string, func(), error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", nil, fmt.Errorf("inspect bundle %q: %w", path, err)
	}
	root := path
	cleanup := func() {}
	if !info.IsDir() {
		dir, err := os.MkdirTemp("", "sealos-distribution-bundle-*")
		if err != nil {
			return nil, "", nil, fmt.Errorf("create bundle extraction directory: %w", err)
		}
		cleanup = func() { _ = os.RemoveAll(dir) }
		if err := extractTar(path, dir); err != nil {
			cleanup()
			return nil, "", nil, fmt.Errorf("extract bundle %q: %w", path, err)
		}
		root = dir
	}
	manifest, err := LoadDistributionFromFile(filepath.Join(root, "distribution.yaml"))
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}
	packagesDir := filepath.Join(root, "packages")
	if info, err := os.Stat(packagesDir); err == nil && info.IsDir() {
		manifest.PackageRepo = root
	}
	return manifest, root, cleanup, nil
}

func extractTar(path, dest string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	cleanDest := filepath.Clean(dest)
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(cleanDest, filepath.Clean(header.Name))
		if target != cleanDest && !strings.HasPrefix(target, cleanDest+string(os.PathSeparator)) {
			return fmt.Errorf("bundle entry %q escapes the extraction directory", header.Name)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY, os.FileMode(header.Mode&0o755))
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, reader); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported bundle entry %q", header.Name)
		}
	}
}
