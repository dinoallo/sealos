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
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// chartValuesFileName and chartOverrideSuffix follow the layout `sealos
// build` scans: chart directories live under charts/, their values are in
// values.yaml, and optional build-time overrides sit next to the chart as
// <chart>.values.yaml.
const (
	chartValuesFileName   = "values.yaml"
	chartOverrideSuffix   = ".values.yaml"
	chartDirName          = "charts"
	chartMetadataFileName = "Chart.yaml"
)

// chartFileBackup is the original content and mode of a chart values file
// modified by InjectChartImageTags.
type chartFileBackup struct {
	data []byte
	mode fs.FileMode
}

// InjectChartImageTags sets the tag of every chart values file under
// buildCtx/charts that references one of the tagged image repositories. Both
// the chart defaults (image.repository + image.tag) and a full image string
// are supported. It returns a function that restores the original files.
//
// The package build scans charts to collect images and copies the same chart
// directories into the package image, so patching the values files makes the
// dynamic tag visible to both the scan and the installed release.
func InjectChartImageTags(buildCtx string, tags map[string]string) (func() error, error) {
	if len(tags) == 0 {
		return func() error { return nil }, nil
	}
	chartsDir := filepath.Join(buildCtx, chartDirName)
	if _, err := os.Stat(chartsDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no charts directory under %s", buildCtx)
		}
		return nil, err
	}
	backups := make(map[string]chartFileBackup)
	matched := make(map[string]bool)
	restore := func(cause error) error {
		var errs []error
		for path, backup := range backups {
			if err := os.WriteFile(path, backup.data, backup.mode); err != nil {
				errs = append(errs, fmt.Errorf("restore %s: %w", path, err))
			}
		}
		if cause != nil {
			errs = append(errs, cause)
		}
		return errors.Join(errs...)
	}

	err := filepath.WalkDir(chartsDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			// Do not follow a symlink out of the build context.
			return nil
		}
		if !isChartValuesFile(path, entry.Name()) {
			return nil
		}
		original, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		patched, changed, hit, err := patchChartValues(original, tags, strings.HasSuffix(path, chartOverrideSuffix))
		if err != nil {
			return fmt.Errorf("patch %s: %w", path, err)
		}
		if !changed {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, patched, info.Mode()); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
		backups[path] = chartFileBackup{data: original, mode: info.Mode()}
		for repo := range hit {
			matched[repo] = true
		}
		return nil
	})
	if err != nil {
		return nil, restore(err)
	}
	missing := make([]string, 0, len(tags))
	for repo := range tags {
		if !matched[repo] {
			missing = append(missing, repo)
		}
	}
	if len(missing) != 0 {
		sort.Strings(missing)
		return nil, restore(fmt.Errorf("no chart values file under %s references %s; declare the image in a chart or use a static tag", chartsDir, strings.Join(missing, ", ")))
	}
	return func() error { return restore(nil) }, nil
}

// isChartValuesFile reports whether path is a chart values file that
// `sealos build` renders: values.yaml next to a Chart.yaml, or a sibling
// <chart>.values.yaml override.
func isChartValuesFile(path, name string) bool {
	switch {
	case name == chartValuesFileName:
		_, err := os.Stat(filepath.Join(filepath.Dir(path), chartMetadataFileName))
		return err == nil
	case strings.HasSuffix(name, chartOverrideSuffix):
		return filepath.Base(filepath.Dir(path)) == chartDirName
	default:
		return false
	}
}

// patchChartValues returns the patched YAML document, whether it changed, and
// the repositories it matched. The original content is returned unchanged
// when nothing matched.
func patchChartValues(data []byte, tags map[string]string, siblingOverride bool) ([]byte, bool, map[string]bool, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, false, nil, err
	}
	if len(document.Content) == 0 {
		return data, false, nil, nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return data, false, nil, nil
	}
	image := mappingValue(root, "image")
	if image == nil {
		return data, false, nil, nil
	}
	matched := make(map[string]bool)
	changed := false
	switch image.Kind {
	case yaml.ScalarNode:
		repo, err := ProjectImageRepository(image.Value)
		if err != nil {
			return data, false, nil, nil
		}
		if tag, ok := tags[repo]; ok {
			image.Value = repo + ":" + tag
			matched[repo] = true
			changed = true
		}
	case yaml.MappingNode:
		repository := mappingValue(image, "repository")
		if repository != nil && repository.Kind == yaml.ScalarNode {
			repo, err := ProjectImageRepository(repository.Value)
			if err != nil {
				return data, false, nil, nil
			}
			if tag, ok := tags[repo]; ok {
				// Strip a tag or digest from the repository so the chart
				// does not concatenate it with the new tag.
				repository.Value = repo
				setMappingScalar(image, "tag", tag)
				matched[repo] = true
				changed = true
			}
		} else if siblingOverride && mappingValue(image, "tag") != nil {
			if len(tags) != 1 {
				return nil, false, nil, errors.New("sibling values file sets image.tag but the package declares multiple dynamic images; set image.repository too")
			}
			// A build-time override file may set only the tag; the
			// repository comes from the chart values patched separately.
			for _, tag := range tags {
				setMappingScalar(image, "tag", tag)
				changed = true
			}
		}
	default:
		return data, false, nil, nil
	}
	if !changed {
		return data, false, nil, nil
	}
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return nil, false, nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, false, nil, err
	}
	return buffer.Bytes(), true, matched, nil
}

// mappingValue returns the value node of key in a mapping node.
func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key {
			return node.Content[index+1]
		}
	}
	return nil
}

// setMappingScalar sets a scalar mapping value, creating the key when it is
// missing.
func setMappingScalar(node *yaml.Node, key, value string) {
	if existing := mappingValue(node, key); existing != nil {
		if existing.Kind != yaml.ScalarNode {
			*existing = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
			return
		}
		existing.Value = value
		existing.Tag = "!!str"
		return
	}
	node.Content = append(node.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value},
	)
}

// FormatChartImageTags renders a repository-to-tag map for logs.
func FormatChartImageTags(tags map[string]string) string {
	parts := make([]string, 0, len(tags))
	for repo, tag := range tags {
		parts = append(parts, repo+":"+tag)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
