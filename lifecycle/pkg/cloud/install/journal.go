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
	"strings"
	"time"

	"github.com/labring/sealos/pkg/distribution"
)

// installJournal persists the progress of one distribution installation so
// that a failed installation can be reset and resumed. The target and the
// full package plan are written before any package runs; every package init
// is recorded as installing before it runs and as installed or failed after
// it returns. The caller holds the StateStore lock for the whole installation,
// as the update path does.
type installJournal struct {
	store   *distribution.StateStore
	state   *distribution.State
	byImage map[string]distribution.InstalledPackage
}

// Journal makes the installer record the progress of the packages it runs
// into state, which the caller loaded while holding the store lock. Packages
// that are not in state yet are added when their init starts, so an update
// that fails midway leaves a record that reset can act on.
func (i *Installer) Journal(store *distribution.StateStore, state *distribution.State) {
	i.journal = &installJournal{store: store, state: state, byImage: make(map[string]distribution.InstalledPackage)}
}

// indexPackages maps the images the installer executes to the desired package
// records. It must be called with the images after proxy rewriting.
func (i *Installer) indexPackages(resolved []distribution.ResolvedPackage) {
	for _, item := range resolved {
		i.Track(item)
	}
}

// Track maps the image of a resolved package to its desired record so the
// journal can follow the package when it runs.
func (i *Installer) Track(item distribution.ResolvedPackage) {
	if i.journal == nil {
		return
	}
	i.journal.byImage[item.Image] = distribution.NewInstalledPackage(item.Package, item.Image, i.Config.PackageMode, distribution.PackageStatusPlanned, item.Dependencies...)
}

// lookup resolves the desired record of the package owning an image. The
// installer may rewrite ghcr.io images through the proxy after the images
// were indexed, so both forms are accepted.
func (j *installJournal) lookup(image string) (distribution.InstalledPackage, bool) {
	if pkg, ok := j.byImage[image]; ok {
		return pkg, true
	}
	switch {
	case strings.HasPrefix(image, "ghcr.dockerproxy.net/"):
		pkg, ok := j.byImage["ghcr.io/"+strings.TrimPrefix(image, "ghcr.dockerproxy.net/")]
		return pkg, ok
	case strings.HasPrefix(image, "ghcr.io/"):
		pkg, ok := j.byImage[rewriteProxyImage(image)]
		return pkg, ok
	}
	return distribution.InstalledPackage{}, false
}

// record returns the record of the package owning image and its index in
// state. The index is -1 when the package is tracked but not in state yet.
func (j *installJournal) record(image string) (distribution.InstalledPackage, int) {
	desired, ok := j.lookup(image)
	if !ok {
		return distribution.InstalledPackage{}, -1
	}
	for index := range j.state.Packages {
		if j.state.Packages[index].Name == desired.Name {
			return j.state.Packages[index], index
		}
	}
	return desired, -1
}

func (j *installJournal) byName() map[string]distribution.InstalledPackage {
	packages := make(map[string]distribution.InstalledPackage, len(j.state.Packages))
	for _, pkg := range j.state.Packages {
		packages[pkg.Name] = pkg
	}
	return packages
}

// commit stores a package record and persists the state.
func (j *installJournal) commit(index int, pkg distribution.InstalledPackage, action string) error {
	j.state.Packages[index] = pkg
	if err := j.store.Save(j.state); err != nil {
		return fmt.Errorf("record package %s as %s: %w", pkg.Ref(), action, err)
	}
	return nil
}

// beginInstall records the target and the full package plan before any
// package runs and locks the target until the returned function is called.
// Progress recorded by an earlier attempt is kept so the installation can be
// resumed.
func (i *Installer) beginInstall(ctx context.Context, manifest *distribution.Manifest) (func(), error) {
	noop := func() {}
	if i.Config.DryRun {
		return noop, nil
	}
	packages, err := InstalledPackages(manifest, i.Config.PackageMode, i.Config.CiliumVersion)
	if err != nil {
		return nil, err
	}
	store, err := i.stateStore()
	if err != nil {
		return nil, err
	}
	unlock, err := store.Lock(ctx)
	if err != nil {
		return nil, err
	}
	prior, err := store.Load()
	if err != nil && !errors.Is(err, distribution.ErrPackageStateNotFound) {
		unlock()
		return nil, fmt.Errorf("load package state: %w", err)
	}
	recorded := make(map[string]distribution.InstalledPackage)
	if prior != nil {
		for _, pkg := range prior.Packages {
			recorded[pkg.Name] = pkg
		}
	}
	for index := range packages {
		packages[index].Status = distribution.PackageStatusPlanned
		previous, ok := recorded[packages[index].Name]
		if !ok {
			continue
		}
		// Keep the hook of a superseded version: the old package stays on the
		// target until the new version has run, and reset must still be able
		// to clean it.
		packages[index].Cleanup, packages[index].CleanupDone = previous.Cleanup, previous.CleanupDone
		if previous.Fingerprint != packages[index].Fingerprint {
			continue
		}
		packages[index].Status = previous.Status
		packages[index].Error = previous.Error
		packages[index].InstalledAt = previous.InstalledAt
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
		unlock()
		return nil, fmt.Errorf("save package state: %w", err)
	}
	i.Journal(store, state)
	return unlock, nil
}

// finishInstall finalizes the package state after every package succeeded.
func (i *Installer) finishInstall(ctx context.Context, manifest *distribution.Manifest) error {
	if i.journal == nil {
		return i.recordInstalledState(ctx, manifest)
	}
	return i.recordInstalledStateLocked(manifest, i.journal.store)
}

// startPackage records that the init of the package owning image is about to
// run. Its cleanup hook is persisted first so reset can clean up a partial
// installation.
func (i *Installer) startPackage(image string) error {
	j := i.journal
	if j == nil {
		return nil
	}
	desired, ok := j.lookup(image)
	if !ok {
		return nil
	}
	pkg, index := j.record(image)
	if index < 0 {
		// A package that is not in state yet, for example one added by an
		// update, gets its record when its init starts.
		pkg = desired
		index = len(j.state.Packages)
		j.state.Packages = append(j.state.Packages, distribution.InstalledPackage{})
	} else if pkg.Ref() != desired.Ref() {
		// The record still describes a superseded version that is on the
		// target; follow the desired package from now on and keep the old hook
		// until the new one has been captured.
		hook, cleanupDone := pkg.Cleanup, pkg.CleanupDone
		pkg = desired
		pkg.Cleanup, pkg.CleanupDone = hook, cleanupDone
	}
	if artifact, ok := i.cleanupArtifactForImage(image); ok {
		relative, err := j.store.SaveCleanupArtifact(pkg.Ref(), artifact.Script)
		if err != nil {
			return fmt.Errorf("save cleanup hook for %s: %w", pkg.Ref(), err)
		}
		pkg.Cleanup = &distribution.CleanupHook{Path: artifact.Path, Artifact: relative}
	}
	pkg.Status = distribution.PackageStatusInstalling
	pkg.Error = ""
	pkg.CleanupDone = false
	return j.commit(index, pkg, distribution.PackageStatusInstalling)
}

// donePackage records the successful completion of the package owning image.
func (i *Installer) donePackage(image string) error {
	j := i.journal
	if j == nil {
		return nil
	}
	pkg, index := j.record(image)
	if index < 0 {
		return nil
	}
	pkg.Status = distribution.PackageStatusInstalled
	pkg.Error = ""
	pkg.InstalledAt = time.Now().UTC()
	return j.commit(index, pkg, distribution.PackageStatusInstalled)
}

// failPackage records the failed init of the package owning image and returns
// the failure together with any error that prevented recording it.
func (i *Installer) failPackage(image string, err error) error {
	j := i.journal
	if j == nil {
		return err
	}
	pkg, index := j.record(image)
	if index < 0 {
		return err
	}
	pkg.Status = distribution.PackageStatusFailed
	pkg.Error = err.Error()
	if commitErr := j.commit(index, pkg, distribution.PackageStatusFailed); commitErr != nil {
		return errors.Join(err, commitErr)
	}
	return err
}

// runJournaled runs the commands of one package with the same journal
// transitions as runPulledPackage. It is for packages that are executed
// directly with sealos run instead of through the package lifecycle.
func (i *Installer) runJournaled(ctx context.Context, image string, commands ...Command) error {
	if err := i.startPackage(image); err != nil {
		return err
	}
	for _, command := range commands {
		if err := i.run(ctx, command); err != nil {
			return i.failPackage(image, err)
		}
	}
	return i.donePackage(image)
}

// recordedPackagesByName returns the packages recorded for this target. The
// journal is authoritative while an installation is in progress.
func (i *Installer) recordedPackagesByName() (map[string]distribution.InstalledPackage, error) {
	if i.journal != nil {
		return i.journal.byName(), nil
	}
	return i.installedPackages()
}

// recordedPackageByName returns the record of one package.
func (i *Installer) recordedPackageByName(name string) (distribution.InstalledPackage, bool, error) {
	packages, err := i.recordedPackagesByName()
	if err != nil {
		return distribution.InstalledPackage{}, false, err
	}
	pkg, found := packages[name]
	return pkg, found, nil
}

// retryIncompleteInit refuses to execute the init hook of a package whose
// previous attempt did not complete unless the user opted in. Re-running an
// infrastructure init on a partially initialized target rewrites systemd
// units, which has been observed to crash PID 1 on Ubuntu 24.04.
func (i *Installer) retryIncompleteInit(recorded distribution.InstalledPackage, found bool) error {
	if !found || i.Config.RetryFailed || !recorded.IsIncomplete() {
		return nil
	}
	return fmt.Errorf("package %s did not complete its previous init (status %q); re-running its init hook on a partially initialized target rewrites systemd units and has been observed to crash PID 1 on Ubuntu 24.04. Run `sealos distribution reset` and retry, or pass --retry-failed", recorded.Ref(), recorded.Status)
}
