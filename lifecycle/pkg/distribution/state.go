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

package distribution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	DefaultPackageStateDir = "/var/lib/sealos/package-state"
	PackageStateSchema     = 1

	// PackageStatusInstalled and PackageStatusAdopted describe packages that
	// are on the target. The remaining statuses record the progress of an
	// installation that has not completed yet: planned packages were never
	// executed, installing packages are being executed, and failed packages
	// returned an error and may have left partial state on the target.
	PackageStatusInstalled  = "installed"
	PackageStatusAdopted    = "adopted"
	PackageStatusPlanned    = "planned"
	PackageStatusInstalling = "installing"
	PackageStatusFailed     = "failed"

	TransactionPending   = "pending"
	TransactionApplying  = "applying"
	TransactionSucceeded = "succeeded"
	TransactionFailed    = "failed"
)

var ErrPackageStateNotFound = errors.New("package state not found")

type CleanupHook struct {
	Path     string `json:"path"`
	Artifact string `json:"artifact"`
}

// InstalledPackage describes one package of a target. Its status tells
// whether the package is on the target or whether an installation attempt is
// still in progress; Error holds the failure of the last attempt.
type InstalledPackage struct {
	Name        string       `json:"name"`
	Version     string       `json:"version"`
	Fingerprint string       `json:"fingerprint"`
	Image       string       `json:"image,omitempty"`
	DependsOn   []string     `json:"dependsOn,omitempty"`
	Cleanup     *CleanupHook `json:"cleanup,omitempty"`
	CleanupDone bool         `json:"cleanupDone,omitempty"`
	Mode        ResolveMode  `json:"mode,omitempty"`
	Status      string       `json:"status"`
	Error       string       `json:"error,omitempty"`
	InstalledAt time.Time    `json:"installedAt"`
}

// TargetMetadata contains the non-sensitive connection data needed to manage
// a distribution target after installation. Credentials are intentionally not
// persisted here.
type TargetMetadata struct {
	Cluster string `json:"cluster,omitempty"`
	Masters string `json:"masters,omitempty"`
	Nodes   string `json:"nodes,omitempty"`
	User    string `json:"user,omitempty"`
	SSHPort uint16 `json:"sshPort,omitempty"`
}

func (p InstalledPackage) Ref() string {
	return p.Name + "@" + p.Version
}

// IsInstalled reports whether the package reached a completed installation or
// an explicit adoption. State written before statuses were tracked has an
// empty status and is treated as installed.
func (p InstalledPackage) IsInstalled() bool {
	switch p.Status {
	case "", PackageStatusInstalled, PackageStatusAdopted:
		return true
	default:
		return false
	}
}

// HasStarted reports whether an init of the package was executed on the
// target. Planned packages were never executed.
func (p InstalledPackage) HasStarted() bool {
	return p.Status != PackageStatusPlanned
}

// IsIncomplete reports whether an installation attempt started but did not
// complete and the target was not reset afterwards, so the target may hold
// partial state of this package.
func (p InstalledPackage) IsIncomplete() bool {
	return !p.IsInstalled() && p.HasStarted() && !p.CleanupDone
}

// NewInstalledPackage creates state for a package. Dependencies must be the
// exact refs produced by distribution resolution; manifest slot constraints
// must not be persisted in package state.
func NewInstalledPackage(pkg Package, image string, mode ResolveMode, status string, dependencies ...string) InstalledPackage {
	if status == "" {
		status = PackageStatusInstalled
	}
	return InstalledPackage{
		Name:        pkg.Name,
		Version:     pkg.Version,
		Fingerprint: pkg.Fingerprint(),
		Image:       image,
		DependsOn:   append([]string(nil), dependencies...),
		Mode:        mode,
		Status:      status,
		InstalledAt: time.Now().UTC(),
	}
}

// State is the package database for one target environment.
type State struct {
	SchemaVersion       int                `json:"schemaVersion"`
	TargetID            string             `json:"targetID"`
	Target              TargetMetadata     `json:"target,omitempty"`
	Distribution        string             `json:"distribution"`
	ManifestFingerprint string             `json:"manifestFingerprint"`
	RepositoryCommit    string             `json:"repositoryCommit,omitempty"`
	Packages            []InstalledPackage `json:"packages"`
	UpdatedAt           time.Time          `json:"updatedAt"`
}

// Transaction records progress so a failed update can be retried without
// rerunning packages that already completed.
type Transaction struct {
	ID                  string               `json:"id"`
	TargetID            string               `json:"targetID"`
	Distribution        string               `json:"distribution"`
	ManifestFingerprint string               `json:"manifestFingerprint"`
	Status              string               `json:"status"`
	Packages            []TransactionPackage `json:"packages"`
	Error               string               `json:"error,omitempty"`
	StartedAt           time.Time            `json:"startedAt"`
	UpdatedAt           time.Time            `json:"updatedAt"`
}

type TransactionPackage struct {
	Ref    string `json:"ref"`
	Action string `json:"action"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type StateStore struct {
	Root     string
	TargetID string
}

func DefaultPackageStatePath() string {
	return DefaultPackageStateDir
}

func NewStateStore(root, targetID string) (*StateStore, error) {
	if strings.TrimSpace(root) == "" {
		root = DefaultPackageStateDir
	}
	if strings.TrimSpace(targetID) == "" {
		return nil, errors.New("target ID is required")
	}
	if filepath.Base(targetID) != targetID || targetID == "." || targetID == ".." {
		return nil, fmt.Errorf("invalid target ID %q", targetID)
	}
	return &StateStore{Root: root, TargetID: targetID}, nil
}

func (s *StateStore) targetDir() string {
	return filepath.Join(s.Root, "targets", s.TargetID)
}

func (s *StateStore) statePath() string {
	return filepath.Join(s.targetDir(), "state.json")
}

func (s *StateStore) transactionDir() string {
	return filepath.Join(s.targetDir(), "transactions")
}

func (s *StateStore) Load() (*State, error) {
	if s == nil {
		return nil, errors.New("state store is nil")
	}
	data, err := os.ReadFile(s.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrPackageStateNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read package state: %w", err)
	}
	state := &State{}
	if err := json.Unmarshal(data, state); err != nil {
		return nil, fmt.Errorf("decode package state: %w", err)
	}
	if err := validateState(state, s.TargetID); err != nil {
		return nil, err
	}
	return state, nil
}

// FindStateStore locates the package state for a stable cluster name or ID.
// New state uses the cluster name as its directory. The scan retains
// compatibility with state written by older versions, which used a hash of
// the master addresses as the directory name.
func FindStateStore(root, cluster string) (*StateStore, *State, error) {
	cluster = strings.TrimSpace(cluster)
	if cluster == "" {
		return nil, nil, errors.New("cluster name or ID is required")
	}
	preferred, err := NewStateStore(root, cluster)
	if err != nil {
		return nil, nil, err
	}
	state, err := preferred.Load()
	if err == nil {
		return preferred, state, nil
	}
	if !errors.Is(err, ErrPackageStateNotFound) {
		return nil, nil, err
	}

	entries, err := os.ReadDir(filepath.Join(preferred.Root, "targets"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, ErrPackageStateNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list package state targets: %w", err)
	}
	var matchStore *StateStore
	var matchState *State
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == cluster {
			continue
		}
		candidate, candidateErr := NewStateStore(preferred.Root, entry.Name())
		if candidateErr != nil {
			continue
		}
		candidateState, candidateErr := candidate.Load()
		if errors.Is(candidateErr, ErrPackageStateNotFound) {
			continue
		}
		if candidateErr != nil {
			return nil, nil, candidateErr
		}
		if candidateState.Target.Cluster != cluster {
			continue
		}
		if matchStore != nil {
			return nil, nil, fmt.Errorf("multiple package states found for cluster %q", cluster)
		}
		matchStore = candidate
		matchState = candidateState
	}
	if matchStore == nil {
		return nil, nil, ErrPackageStateNotFound
	}
	return matchStore, matchState, nil
}

func (s *StateStore) Save(state *State) error {
	if s == nil {
		return errors.New("state store is nil")
	}
	if state == nil {
		return errors.New("package state is nil")
	}
	state.SchemaVersion = PackageStateSchema
	state.TargetID = s.TargetID
	state.UpdatedAt = time.Now().UTC()
	if err := validateState(state, s.TargetID); err != nil {
		return err
	}
	return writeJSONAtomically(s.statePath(), state)
}

// SaveCleanupArtifact stores a package cleanup script below the target state
// directory and returns the relative artifact path persisted in State.
func (s *StateStore) SaveCleanupArtifact(packageRef string, script []byte) (string, error) {
	if s == nil {
		return "", errors.New("state store is nil")
	}
	if strings.TrimSpace(packageRef) == "" {
		return "", errors.New("package reference is required")
	}
	if len(script) == 0 {
		return "", errors.New("package cleanup script is empty")
	}
	name := fingerprint(packageRef)[len("sha256:"):]
	relative := filepath.ToSlash(filepath.Join("cleanup", name+".sh"))
	path, err := s.artifactPath(relative)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create package cleanup directory: %w", err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".cleanup-*")
	if err != nil {
		return "", fmt.Errorf("create package cleanup artifact: %w", err)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(0o700); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("set package cleanup artifact permissions: %w", err)
	}
	if _, err := temporary.Write(script); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("write package cleanup artifact: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return "", fmt.Errorf("close package cleanup artifact: %w", err)
	}
	if err := os.Rename(temporaryName, path); err != nil {
		return "", fmt.Errorf("save package cleanup artifact: %w", err)
	}
	return relative, nil
}

func (s *StateStore) ReadCleanupArtifact(hook CleanupHook) ([]byte, error) {
	if s == nil {
		return nil, errors.New("state store is nil")
	}
	path, err := s.artifactPath(hook.Artifact)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("package cleanup artifact %q not found", hook.Artifact)
	}
	if err != nil {
		return nil, fmt.Errorf("read package cleanup artifact: %w", err)
	}
	return data, nil
}

func (s *StateStore) artifactPath(relative string) (string, error) {
	if strings.TrimSpace(relative) == "" || filepath.IsAbs(relative) {
		return "", fmt.Errorf("invalid package cleanup artifact path %q", relative)
	}
	clean := filepath.Clean(filepath.FromSlash(relative))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.ToSlash(clean) != relative {
		return "", fmt.Errorf("invalid package cleanup artifact path %q", relative)
	}
	return filepath.Join(s.targetDir(), clean), nil
}

// Remove deletes all local package state for this target. It must only be
// called after the remote reset has completed successfully.
func (s *StateStore) Remove() error {
	if s == nil {
		return errors.New("state store is nil")
	}
	unlock, err := s.Lock(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.RemoveAll(s.targetDir()); err != nil {
		return fmt.Errorf("remove package state: %w", err)
	}
	return nil
}

func (s *StateStore) SaveTransaction(transaction *Transaction) error {
	if s == nil {
		return errors.New("state store is nil")
	}
	if transaction == nil {
		return errors.New("transaction is nil")
	}
	transaction.TargetID = s.TargetID
	transaction.UpdatedAt = time.Now().UTC()
	if transaction.StartedAt.IsZero() {
		transaction.StartedAt = transaction.UpdatedAt
	}
	if strings.TrimSpace(transaction.ID) == "" {
		return errors.New("transaction ID is required")
	}
	if filepath.Base(transaction.ID) != transaction.ID {
		return fmt.Errorf("invalid transaction ID %q", transaction.ID)
	}
	return writeJSONAtomically(filepath.Join(s.transactionDir(), transaction.ID+".json"), transaction)
}

func (s *StateStore) Lock(ctx context.Context) (func(), error) {
	if s == nil {
		return nil, errors.New("state store is nil")
	}
	if err := os.MkdirAll(s.targetDir(), 0o700); err != nil {
		return nil, fmt.Errorf("create package state directory: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	file, err := os.OpenFile(filepath.Join(s.targetDir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open package state lock: %w", err)
	}
	for {
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			var once sync.Once
			return func() {
				once.Do(func() {
					_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
					_ = file.Close()
				})
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			return nil, fmt.Errorf("lock package state: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func validateState(state *State, targetID string) error {
	if state.SchemaVersion != 0 && state.SchemaVersion != PackageStateSchema {
		return fmt.Errorf("unsupported package state schema %d", state.SchemaVersion)
	}
	if state.TargetID != "" && state.TargetID != targetID {
		return fmt.Errorf("package state target ID %q does not match %q", state.TargetID, targetID)
	}
	seen := make(map[string]struct{}, len(state.Packages))
	for _, pkg := range state.Packages {
		if strings.TrimSpace(pkg.Name) == "" || strings.TrimSpace(pkg.Version) == "" {
			return errors.New("package state contains package without name or version")
		}
		if _, ok := seen[pkg.Name]; ok {
			return fmt.Errorf("package state contains duplicate package %q", pkg.Name)
		}
		seen[pkg.Name] = struct{}{}
		if pkg.Cleanup == nil {
			continue
		}
		if err := ValidateCleanupPath(pkg.Cleanup.Path); err != nil {
			return fmt.Errorf("package state cleanup for %s: %w", pkg.Ref(), err)
		}
		if _, err := (&StateStore{Root: "", TargetID: targetID}).artifactPath(pkg.Cleanup.Artifact); err != nil {
			return fmt.Errorf("package state cleanup for %s: %w", pkg.Ref(), err)
		}
	}
	return nil
}

// OrderInstalledPackages returns a stable dependency-aware order for package
// state. It intentionally accepts missing dependsOn values as no dependency so
// older or manually adopted state remains usable.
func OrderInstalledPackages(packages []InstalledPackage) ([]InstalledPackage, error) {
	byRef := make(map[string]int, len(packages))
	for index, pkg := range packages {
		byRef[pkg.Ref()] = index
	}
	indegree := make([]int, len(packages))
	dependents := make([][]int, len(packages))
	for index, pkg := range packages {
		seen := make(map[string]struct{}, len(pkg.DependsOn))
		for _, dependency := range pkg.DependsOn {
			dependency = strings.TrimSpace(dependency)
			if dependency == "" {
				return nil, fmt.Errorf("package %s has an empty dependency", pkg.Ref())
			}
			if _, ok := seen[dependency]; ok {
				return nil, fmt.Errorf("package %s contains duplicate dependency %q", pkg.Ref(), dependency)
			}
			seen[dependency] = struct{}{}
			dependencyIndex, ok := byRef[dependency]
			if !ok {
				return nil, fmt.Errorf("package %s depends on missing package %q", pkg.Ref(), dependency)
			}
			if dependencyIndex == index {
				return nil, fmt.Errorf("package %s cannot depend on itself", pkg.Ref())
			}
			indegree[index]++
			dependents[dependencyIndex] = append(dependents[dependencyIndex], index)
		}
	}
	ready := make([]int, 0, len(packages))
	for index, degree := range indegree {
		if degree == 0 {
			ready = append(ready, index)
		}
	}
	ordered := make([]InstalledPackage, 0, len(packages))
	for len(ready) > 0 {
		index := ready[0]
		ready = ready[1:]
		ordered = append(ordered, packages[index])
		for _, dependent := range dependents[index] {
			indegree[dependent]--
			if indegree[dependent] == 0 {
				insertStableIndex(&ready, dependent)
			}
		}
	}
	if len(ordered) != len(packages) {
		return nil, errors.New("package dependency cycle detected in package state")
	}
	return ordered, nil
}

func writeJSONAtomically(path string, value interface{}) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create package state directory: %w", err)
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("encode package state: %w", err)
	}
	data = append(data, '\n')
	temporary, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return fmt.Errorf("create temporary package state: %w", err)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("set package state permissions: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write package state: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync package state: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close package state: %w", err)
	}
	if err := os.Rename(temporaryName, path); err != nil {
		return fmt.Errorf("replace package state: %w", err)
	}
	return nil
}

// TargetID returns the legacy deterministic identifier without storing
// credentials. New callers should use a stable cluster name or ID instead.
func TargetID(masters string, sshPort uint16) string {
	items := strings.FieldsFunc(masters, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
	for index := range items {
		items[index] = strings.TrimSpace(items[index])
	}
	sort.Strings(items)
	return fingerprint(struct {
		Masters []string `json:"masters"`
		Port    uint16   `json:"port"`
	}{Masters: items, Port: sshPort})[len("sha256:"):]
}
