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

	"github.com/labring/sealos/pkg/sreg/buildimage"
)

func writeChart(t *testing.T, buildCtx, name, values string) string {
	t.Helper()
	dir := filepath.Join(buildCtx, chartDirName, name)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, chartMetadataFileName), []byte("apiVersion: v2\nname: "+name+"\n"), 0o644))
	path := filepath.Join(dir, chartValuesFileName)
	require.NoError(t, os.WriteFile(path, []byte(values), 0o644))
	return path
}

func TestInjectChartImageTagsRepositoryAndTag(t *testing.T) {
	buildCtx := t.TempDir()
	path := writeChart(t, buildCtx, "rearguard", `# Default values.
image:
  repository: ghcr.io/sealos-apps/rearguard
  tag: ""
  pullPolicy: IfNotPresent
`)
	original, err := os.ReadFile(path)
	require.NoError(t, err)

	restore, err := InjectChartImageTags(buildCtx, map[string]string{
		"ghcr.io/sealos-apps/rearguard": "0.1.0-0123456789ab",
	})
	require.NoError(t, err)

	patched, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(patched), "# Default values.")
	require.Contains(t, string(patched), "repository: ghcr.io/sealos-apps/rearguard")
	require.Contains(t, string(patched), `tag: "0.1.0-0123456789ab"`)

	require.NoError(t, restore())
	restored, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, restored)
}

func TestInjectChartImageTagsImageString(t *testing.T) {
	buildCtx := t.TempDir()
	path := writeChart(t, buildCtx, "user-controller", "image: ghcr.io/labring/sealos-user-controller:v5.1.2-rc6\n")
	original, err := os.ReadFile(path)
	require.NoError(t, err)

	restore, err := InjectChartImageTags(buildCtx, map[string]string{
		"ghcr.io/labring/sealos-user-controller": "v5.1.2-rc6-0123456789ab",
	})
	require.NoError(t, err)

	patched, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(patched), "image: ghcr.io/labring/sealos-user-controller:v5.1.2-rc6-0123456789ab")

	require.NoError(t, restore())
	restored, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, restored)
}

func TestInjectChartImageTagsSiblingOverride(t *testing.T) {
	buildCtx := t.TempDir()
	writeChart(t, buildCtx, "app", "image:\n  repository: ghcr.io/example/app\n  tag: \"\"\n")
	override := filepath.Join(buildCtx, chartDirName, "app.values.yaml")
	require.NoError(t, os.WriteFile(override, []byte("image:\n  tag: old\n"), 0o644))
	original, err := os.ReadFile(override)
	require.NoError(t, err)

	restore, err := InjectChartImageTags(buildCtx, map[string]string{"ghcr.io/example/app": "new"})
	require.NoError(t, err)

	patched, err := os.ReadFile(override)
	require.NoError(t, err)
	require.Contains(t, string(patched), "tag: new")

	require.NoError(t, restore())
	restored, err := os.ReadFile(override)
	require.NoError(t, err)
	require.Equal(t, original, restored)
}

func TestInjectChartImageTagsRejectsUnmatchedRepository(t *testing.T) {
	buildCtx := t.TempDir()
	path := writeChart(t, buildCtx, "app", "image:\n  repository: ghcr.io/example/other\n  tag: \"\"\n")
	original, err := os.ReadFile(path)
	require.NoError(t, err)

	restore, err := InjectChartImageTags(buildCtx, map[string]string{"ghcr.io/example/app": "new"})
	require.ErrorContains(t, err, "no chart values file")
	require.Nil(t, restore)

	unchanged, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, unchanged)
}

func TestInjectChartImageTagsNestedChart(t *testing.T) {
	buildCtx := t.TempDir()
	nested := filepath.Join(buildCtx, chartDirName, "parent", chartDirName, "child")
	require.NoError(t, os.MkdirAll(nested, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(nested, chartMetadataFileName), []byte("apiVersion: v2\nname: child\n"), 0o644))
	path := filepath.Join(nested, chartValuesFileName)
	require.NoError(t, os.WriteFile(path, []byte("image:\n  repository: ghcr.io/example/child\n  tag: \"\"\n"), 0o644))

	restore, err := InjectChartImageTags(buildCtx, map[string]string{"ghcr.io/example/child": "v1"})
	require.NoError(t, err)
	require.NoError(t, restore())

	restored, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(restored), `tag: ""`)
}

func TestFormatChartImageTags(t *testing.T) {
	require.Equal(t, "ghcr.io/a:1, ghcr.io/b:2", FormatChartImageTags(map[string]string{
		"ghcr.io/b": "2",
		"ghcr.io/a": "1",
	}))
}

func TestInjectChartImageTagsMakesChartScanUseDynamicTag(t *testing.T) {
	buildCtx := t.TempDir()
	dir := filepath.Join(buildCtx, chartDirName, "app")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "templates"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, chartMetadataFileName), []byte(`apiVersion: v2
name: app
version: 0.1.0
appVersion: "0.1.0"
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, chartValuesFileName), []byte(`image:
  repository: ghcr.io/example/app
  tag: ""
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "templates", "deployment.yaml"), []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: app
spec:
  template:
    spec:
      containers:
        - name: app
          image: "{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}"
`), 0o644))

	restore, err := InjectChartImageTags(buildCtx, map[string]string{"ghcr.io/example/app": "0.1.0-0123456789ab"})
	require.NoError(t, err)
	defer func() { require.NoError(t, restore()) }()

	images, err := buildimage.ParseChartImages(filepath.Join(buildCtx, chartDirName))
	require.NoError(t, err)
	require.Equal(t, []string{"ghcr.io/example/app:0.1.0-0123456789ab"}, images)
}
