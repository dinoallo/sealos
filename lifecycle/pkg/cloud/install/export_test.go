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
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/labring/sealos/pkg/distribution"
	"github.com/stretchr/testify/require"
)

func TestExportBundle(t *testing.T) {
	manifest := &distribution.Manifest{
		Name:    "platform",
		Version: "v0.1.0",
		Packages: []distribution.DistributionPackage{{
			Ref:       "base@v1.0.0",
			Remote:    &distribution.Remote{Image: "ghcr.io/example/base:v1.0.0"},
			DependsOn: []distribution.PackageDependency{},
		}},
	}
	resolved := []distribution.ResolvedPackage{{
		Package:      distribution.Package{Name: "base", Version: "v1.0.0", DependsOn: []distribution.PackageDependency{}},
		Image:        "ghcr.io/example/base:v1.0.0",
		Dependencies: []string{},
	}}
	repoRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(repoRoot, "packages", "base"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repoRoot, "packages", "base", "v1.0.0.yaml"), []byte("name: base\nversion: v1.0.0\ndependsOn: []\n"), 0o644))

	output := filepath.Join(t.TempDir(), "bundle.tar")
	runner := &recordingRunner{}
	var stdout bytes.Buffer
	require.NoError(t, ExportBundle(context.Background(), manifest, resolved, repoRoot, BundleOptions{
		Output:   output,
		Prefetch: true,
		Runner:   runner,
		Stdout:   &stdout,
	}))
	require.Contains(t, stdout.String(), "exported platform@v0.1.0")
	require.Len(t, runner.commands, 2)
	require.Contains(t, runner.commands[0], "pull")
	require.Contains(t, runner.commands[0], "ghcr.io/example/base:v1.0.0")
	require.Contains(t, runner.commands[1], "save")

	file, err := os.Open(output)
	require.NoError(t, err)
	defer file.Close()
	reader := tar.NewReader(file)
	entries := map[string]bool{}
	for {
		header, err := reader.Next()
		if err != nil {
			break
		}
		entries[header.Name] = true
	}
	require.True(t, entries["distribution.yaml"])
	require.True(t, entries["images.txt"])
	require.True(t, entries["README.md"])
	require.True(t, entries["packages/base/v1.0.0.yaml"])
}

func TestExportBundleRejectsMissingOutput(t *testing.T) {
	require.ErrorContains(t, ExportBundle(context.Background(), &distribution.Manifest{Name: "platform"}, nil, t.TempDir(), BundleOptions{}), "output path is required")
}
