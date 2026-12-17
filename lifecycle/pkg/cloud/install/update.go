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
	"strconv"
	"strings"

	"github.com/labring/sealos/pkg/distribution"
)

var ErrIncrementalPackageUnsupported = errors.New("package does not support incremental installation")

// SupportsIncrementalPackage reports whether a package can be installed with
// the standalone Sealos image lifecycle. Cloud bootstrap and aggregate Cloud
// packages must be upgraded as a coordinated set and are not supported here.
func SupportsIncrementalPackage(name string) bool {
	switch name {
	case "kubernetes", "cilium", "helm", "sealos-cloud", "sealos-finish", "sealos-certs":
		return false
	default:
		return !strings.HasPrefix(name, "sealos-cloud-")
	}
}

func IncrementalPackageBlockReason(name string) string {
	if SupportsIncrementalPackage(name) {
		return ""
	}
	return "package requires coordinated distribution bootstrap"
}

// InstallIncrementalPackage executes one independently installable package.
// The caller is responsible for transaction and package-state persistence.
func (i *Installer) InstallIncrementalPackage(ctx context.Context, item distribution.ResolvedPackage) error {
	if err := i.Config.ValidateForManifest(nil); err != nil {
		return err
	}
	if i.Runner == nil {
		return errors.New("installer command runner is nil")
	}
	if !SupportsIncrementalPackage(item.Package.Name) {
		return fmt.Errorf("%w: %s (%s)", ErrIncrementalPackageUnsupported, item.Package.Ref(), IncrementalPackageBlockReason(item.Package.Name))
	}
	if i.Stdout == nil {
		i.Stdout = io.Discard
	}
	if item.Build != nil {
		if item.Build.CleanupDir != "" {
			defer os.RemoveAll(item.Build.CleanupDir)
		}
		for _, command := range item.Build.Commands {
			if err := i.run(ctx, Command{Name: command.Name, Args: command.Args, Dir: command.Dir}); err != nil {
				return err
			}
		}
	}
	image := item.Image
	if i.Config.Proxy && i.Config.PackageMode == distribution.ResolveRemote && strings.HasPrefix(image, "ghcr.io/") {
		image = "ghcr.dockerproxy.net/" + strings.TrimPrefix(image, "ghcr.io/")
	}
	env := incrementalPackageEnv(i.Config, item.Package.Name)
	if err := i.runDistributionPackage(ctx, item.Package.Name, image, env); err != nil {
		return err
	}
	if item.Package.Name == "sealos-oss" {
		if err := i.waitForConfigMap(ctx, "sealos-config", "sealos-system"); err != nil {
			return err
		}
	}
	return nil
}

// runDistributionPackage runs one add-on package image. Images that declare
// the package init label run through the package lifecycle: a plain
// `sealos run` only executes the image CMD and never reaches the init hook.
func (i *Installer) runDistributionPackage(ctx context.Context, name, image string, env map[string]string) error {
	if err := i.pullImage(ctx, image, ""); err != nil {
		return err
	}
	packageImage, err := i.imageHasPackageInit(ctx, image)
	if err != nil {
		return err
	}
	if packageImage {
		recorded, found, err := i.recordedPackageByName(name)
		if err != nil {
			return err
		}
		if err := i.retryIncompleteInit(recorded, found); err != nil {
			return err
		}
		return i.runPulledPackage(ctx, i.packageImageWithEnvs(image, env))
	}
	return i.runPulledPackage(ctx, i.imageWithEnvs(image, env))
}

// incrementalPackageEnv returns the environment the standalone package
// installer passes to a package image.
func incrementalPackageEnv(cfg Config, name string) map[string]string {
	switch name {
	case "openebs":
		return openebsPackageEnv(cfg)
	case "higress":
		return map[string]string{
			"SEALOS_CLOUD_PORT":   strconv.Itoa(int(cfg.CloudPort)),
			"SEALOS_CLOUD_DOMAIN": cfg.CloudDomain,
		}
	case "sealos-oss":
		return map[string]string{"SEALOS_V2_SERVICE_NODEPORT_RANGE": cfg.ServiceNodePortRange}
	default:
		return nil
	}
}

func (i *Installer) recordInstalledState(ctx context.Context, manifest *distribution.Manifest) error {
	if i.Config.DryRun {
		return nil
	}
	store, err := i.stateStore()
	if err != nil {
		return err
	}
	unlock, err := store.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return i.recordInstalledStateLocked(manifest, store)
}

// recordInstalledStateLocked records every package of the manifest as
// installed. The caller must hold the StateStore lock.
func (i *Installer) recordInstalledStateLocked(manifest *distribution.Manifest, store *distribution.StateStore) error {
	packages, err := InstalledPackages(manifest, i.Config.PackageMode, i.Config.CiliumVersion)
	if err != nil {
		return err
	}
	previous, err := recordedPackages(store)
	if err != nil {
		return err
	}
	for index := range packages {
		if artifact, ok := i.cleanupArtifactForImage(packages[index].Image); ok {
			relative, err := store.SaveCleanupArtifact(packages[index].Ref(), artifact.Script)
			if err != nil {
				return fmt.Errorf("save cleanup hook for %s: %w", packages[index].Ref(), err)
			}
			packages[index].Cleanup = &distribution.CleanupHook{Path: artifact.Path, Artifact: relative}
			continue
		}
		// An unchanged package whose init was skipped did not get its hook
		// captured again; keep the hook recorded by its original installation.
		if prior, ok := previous[packages[index].Name]; ok && prior.Cleanup != nil && satisfiesPackage(prior, packages[index]) {
			packages[index].Cleanup = &distribution.CleanupHook{Path: prior.Cleanup.Path, Artifact: prior.Cleanup.Artifact}
		}
	}
	state := &distribution.State{
		Target: distribution.TargetMetadata{
			Cluster: clusterName(i.Config),
			Masters: i.Config.Masters,
			Nodes:   i.Config.Nodes,
			User:    i.Config.User,
			SSHPort: i.Config.SSHPort,
		},
		Distribution:        manifest.Ref(),
		ManifestFingerprint: manifest.Fingerprint(),
		RepositoryCommit:    i.Config.RepositoryCommit,
		Packages:            packages,
	}
	if err := store.Save(state); err != nil {
		return fmt.Errorf("save package state: %w", err)
	}
	return nil
}

// InstalledPackage returns state for one package and persists its cleanup
// artifact when the package image declares a cleanup hook. The caller must
// hold the StateStore lock while calling this method.
func (i *Installer) InstalledPackage(item distribution.ResolvedPackage, mode distribution.ResolveMode, store *distribution.StateStore) (distribution.InstalledPackage, error) {
	installed := distribution.NewInstalledPackage(item.Package, item.Image, mode, distribution.PackageStatusInstalled, item.Dependencies...)
	artifact, ok := i.cleanupArtifactForImage(item.Image)
	if !ok {
		return installed, nil
	}
	if store == nil {
		return distribution.InstalledPackage{}, errors.New("package state store is nil")
	}
	relative, err := store.SaveCleanupArtifact(installed.Ref(), artifact.Script)
	if err != nil {
		return distribution.InstalledPackage{}, fmt.Errorf("save cleanup hook for %s: %w", installed.Ref(), err)
	}
	installed.Cleanup = &distribution.CleanupHook{Path: artifact.Path, Artifact: relative}
	return installed, nil
}

// satisfiesPackage reports whether a recorded package was completely
// installed, already reflects the desired manifest, and was not cleaned up by
// a reset.
func satisfiesPackage(recorded, desired distribution.InstalledPackage) bool {
	return recorded.IsInstalled() && recorded.Fingerprint == desired.Fingerprint && !recorded.CleanupDone
}

// installedPackages returns the packages recorded for this target, keyed by
// package name. A target without state is a fresh installation.
func (i *Installer) installedPackages() (map[string]distribution.InstalledPackage, error) {
	store, err := i.stateStore()
	if err != nil {
		return nil, err
	}
	return recordedPackages(store)
}

func recordedPackages(store *distribution.StateStore) (map[string]distribution.InstalledPackage, error) {
	state, err := store.Load()
	if errors.Is(err, distribution.ErrPackageStateNotFound) {
		return map[string]distribution.InstalledPackage{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load package state: %w", err)
	}
	packages := make(map[string]distribution.InstalledPackage, len(state.Packages))
	for _, pkg := range state.Packages {
		packages[pkg.Name] = pkg
	}
	return packages, nil
}

func (i *Installer) stateStore() (*distribution.StateStore, error) {
	targetID := strings.TrimSpace(i.Config.TargetID)
	if targetID == "" {
		targetID = clusterName(i.Config)
	}
	return distribution.NewStateStore(i.Config.StateDir, targetID)
}

func clusterName(cfg Config) string {
	if name := strings.TrimSpace(cfg.ClusterName); name != "" {
		return name
	}
	return "default"
}

// InstalledPackages returns the package set that the Cloud installer actually
// considers installed. For Cloud-Pro manifests only the selected Cilium
// version is recorded when multiple candidates are present.
func InstalledPackages(manifest *distribution.Manifest, mode distribution.ResolveMode, ciliumVersion string) ([]distribution.InstalledPackage, error) {
	resolved, err := ResolveInstalledPackages(manifest, distribution.ResolveOptions{Mode: distribution.ResolveRemote}, ciliumVersion)
	if err != nil {
		return nil, err
	}
	packages := make([]distribution.InstalledPackage, 0, len(resolved))
	seen := make(map[string]struct{}, len(resolved))
	for _, item := range resolved {
		if _, ok := seen[item.Package.Name]; ok {
			return nil, fmt.Errorf("distribution %s contains duplicate installed package name %q", manifest.Ref(), item.Package.Name)
		}
		seen[item.Package.Name] = struct{}{}
		packages = append(packages, distribution.NewInstalledPackage(item.Package, item.Image, mode, distribution.PackageStatusInstalled, item.Dependencies...))
	}
	return packages, nil
}

// ResolveInstalledPackages returns the package set relevant to the actual
// Cloud installation. A distribution may publish several Cilium candidates,
// but only the configured candidate participates in state and diff operations.
func ResolveInstalledPackages(manifest *distribution.Manifest, options distribution.ResolveOptions, ciliumVersion string) ([]distribution.ResolvedPackage, error) {
	resolved, err := distribution.ResolvePackages(manifest, options)
	if err != nil {
		return nil, err
	}
	if manifest.Name == "cloud" {
		return resolved, nil
	}
	selected, err := selectCiliumPackage(resolved, ciliumVersion)
	if err != nil {
		return nil, err
	}
	filtered := make([]distribution.ResolvedPackage, 0, len(resolved))
	for _, item := range resolved {
		if item.Package.Name == "cilium" && item.Package.Ref() != selected.Package.Ref() {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}
