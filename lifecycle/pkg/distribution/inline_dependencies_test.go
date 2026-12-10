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
	"testing"

	"github.com/stretchr/testify/require"
)

func resolvedRefs(items []ResolvedPackage) []string {
	refs := make([]string, 0, len(items))
	for _, item := range items {
		refs = append(refs, item.Package.Ref())
	}
	return refs
}

func TestResolvePackagesUsesInlineDependenciesWithoutRepo(t *testing.T) {
	manifest := &Manifest{
		Name:    "platform",
		Version: "v0.1.0",
		Packages: []DistributionPackage{
			{
				Ref:       "containerd@v1",
				Remote:    &Remote{Image: "ghcr.io/example/containerd:v1"},
				DependsOn: []PackageDependency{},
			},
			{
				Ref:    "kubernetes@v1",
				Remote: &Remote{Image: "ghcr.io/example/kubernetes:v1"},
				DependsOn: []PackageDependency{
					{Slot: "containerd", Version: ">=v1 <v2"},
				},
			},
		},
	}

	resolved, err := ResolvePackages(manifest, ResolveOptions{Mode: ResolveRemote})
	require.NoError(t, err)
	require.Equal(t, []string{"containerd@v1", "kubernetes@v1"}, resolvedRefs(resolved))
	require.Equal(t, []string{"containerd@v1"}, resolved[1].Dependencies)
}

func TestResolvePackagesUsesInlineDependenciesWithUnreadableRepo(t *testing.T) {
	manifest := &Manifest{
		Name:        "platform",
		Version:     "v0.1.0",
		PackageRepo: "https://example.com/unavailable.git",
		Packages: []DistributionPackage{
			{
				Ref:       "containerd@v1",
				Remote:    &Remote{Image: "ghcr.io/example/containerd:v1"},
				DependsOn: []PackageDependency{},
			},
			{
				Ref:    "kubernetes@v1",
				Remote: &Remote{Image: "ghcr.io/example/kubernetes:v1"},
				DependsOn: []PackageDependency{
					{Slot: "containerd", Version: ">=v1 <v2"},
				},
			},
		},
	}

	resolved, err := ResolvePackages(manifest, ResolveOptions{Mode: ResolveRemote})
	require.NoError(t, err)
	require.Equal(t, []string{"containerd@v1", "kubernetes@v1"}, resolvedRefs(resolved))
	require.Equal(t, []string{"containerd@v1"}, resolved[1].Dependencies)
}

func TestResolvePackagesRejectsUnreadableRepoWithoutInlineDependencies(t *testing.T) {
	manifest := &Manifest{
		Name:        "platform",
		Version:     "v0.1.0",
		PackageRepo: "https://example.com/unavailable.git",
		Packages: []DistributionPackage{
			{Ref: "kubernetes@v1", Remote: &Remote{Image: "ghcr.io/example/kubernetes:v1"}},
		},
	}

	_, err := ResolvePackages(manifest, ResolveOptions{Mode: ResolveRemote})
	require.ErrorContains(t, err, "add dependsOn to the distribution package entry")
}

func TestResolvePackagesRejectsInlineDependencyMismatch(t *testing.T) {
	repo := t.TempDir()
	packageDir := filepath.Join(repo, "packages", "kubernetes")
	require.NoError(t, os.MkdirAll(packageDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(packageDir, "v1.yaml"), []byte(`
name: kubernetes
version: v1
dependsOn:
  - slot: containerd
    version: ">=v1 <v2"
`), 0o600))

	manifest := &Manifest{
		Name:        "platform",
		Version:     "v0.1.0",
		PackageRepo: repo,
		Packages: []DistributionPackage{
			{
				Ref:       "containerd@v1",
				Remote:    &Remote{Image: "ghcr.io/example/containerd:v1"},
				DependsOn: []PackageDependency{},
			},
			{
				Ref:    "kubernetes@v1",
				Remote: &Remote{Image: "ghcr.io/example/kubernetes:v1"},
				DependsOn: []PackageDependency{
					{Slot: "containerd", Version: ">=v2 <v3"},
				},
			},
		},
	}

	_, err := ResolvePackages(manifest, ResolveOptions{Mode: ResolveRemote})
	require.ErrorContains(t, err, "inline dependsOn does not match package repository metadata")
}

func TestLoadDistributionFromYAMLWithInlineDependencies(t *testing.T) {
	data := []byte(`
name: platform
version: v0.1.0
packages:
  - ref: containerd@v1
    remote:
      image: ghcr.io/example/containerd:v1
    dependsOn: []
  - ref: kubernetes@v1
    remote:
      image: ghcr.io/example/kubernetes:v1
    dependsOn:
      - slot: containerd
        version: ">=v1 <v2"
`)
	manifest, err := LoadDistributionFromYAML(data)
	require.NoError(t, err)
	require.Len(t, manifest.Packages, 2)
	require.NotNil(t, manifest.Packages[0].DependsOn)
	require.Empty(t, manifest.Packages[0].DependsOn)
	require.Len(t, manifest.Packages[1].DependsOn, 1)
	require.Equal(t, "containerd", manifest.Packages[1].DependsOn[0].Slot)
	require.Equal(t, ">=v1 <v2", manifest.Packages[1].DependsOn[0].Version)
}

func TestManifestValidateRejectsInvalidInlineDependencies(t *testing.T) {
	manifest := Manifest{
		Name:    "platform",
		Version: "v0.1.0",
		Packages: []DistributionPackage{
			{
				Ref: "kubernetes@v1",
				DependsOn: []PackageDependency{
					{Slot: "", Version: "v1"},
				},
			},
		},
	}

	require.ErrorContains(t, manifest.Validate(), "empty dependency slot")
}
