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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/containers/image/v5/docker/reference"
	"sigs.k8s.io/yaml"
)

const (
	// ProjectImageFileName is the project image declaration inside a package
	// build context.
	ProjectImageFileName = "project.yaml"
	// DefaultProjectDockerfile is the build file used by a project image when
	// its source does not declare one.
	DefaultProjectDockerfile = "Dockerfile"
)

type ProjectSourceType string

const (
	ProjectSourceGit   ProjectSourceType = "git"
	ProjectSourceLocal ProjectSourceType = "local"
)

// ProjectSource describes where a project image's build context comes from and
// how to prepare it before the image build.
type ProjectSource struct {
	Type ProjectSourceType `json:"type" yaml:"type"`
	// URL and Ref are required for git sources. Ref may be a branch, tag, or
	// commit.
	URL  string `json:"url,omitempty" yaml:"url,omitempty"`
	Ref  string `json:"ref,omitempty" yaml:"ref,omitempty"`
	Path string `json:"path,omitempty" yaml:"path,omitempty"`
	// Context is the build context relative to the source root. File is the
	// Dockerfile or Containerfile relative to the context; it defaults to
	// Dockerfile.
	Context string `json:"context" yaml:"context"`
	File    string `json:"file,omitempty" yaml:"file,omitempty"`
	// Build is an optional shell script run inside the context before
	// `sealos build`.
	Build string `json:"build,omitempty" yaml:"build,omitempty"`
}

// ProjectImage is one application image produced from source.
type ProjectImage struct {
	Image  string        `json:"image" yaml:"image"`
	Source ProjectSource `json:"source" yaml:"source"`
}

// ProjectImages is the project.yaml document.
type ProjectImages struct {
	Images []ProjectImage `json:"images" yaml:"images"`
}

// LoadProjectImages reads packages/<name>/<version>/project.yaml from a local
// package repository checkout. It returns nil when the file does not exist.
func LoadProjectImages(repoRoot, name, version string) (*ProjectImages, error) {
	path := filepath.Join(repoRoot, "packages", name, version, ProjectImageFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read project image declaration %s: %w", path, err)
	}
	var images ProjectImages
	if err := yaml.UnmarshalStrict(data, &images); err != nil {
		return nil, fmt.Errorf("decode project image declaration %s: %w", path, err)
	}
	if err := images.Validate(); err != nil {
		return nil, fmt.Errorf("invalid project image declaration %s: %w", path, err)
	}
	return &images, nil
}

// Validate checks the project image declaration.
func (p *ProjectImages) Validate() error {
	if p == nil {
		return nil
	}
	if len(p.Images) == 0 {
		return errors.New("images is required")
	}
	seen := make(map[string]struct{}, len(p.Images))
	for index, image := range p.Images {
		if strings.TrimSpace(image.Image) == "" {
			return fmt.Errorf("images[%d].image is required", index)
		}
		ref, err := reference.ParseNormalizedNamed(image.Image)
		if err != nil {
			return fmt.Errorf("images[%d].image %q is invalid: %w", index, image.Image, err)
		}
		if reference.IsNameOnly(ref) {
			return fmt.Errorf("images[%d].image %q must include a tag or digest", index, image.Image)
		}
		if _, exists := seen[image.Image]; exists {
			return fmt.Errorf("images[%d].image %q is declared more than once", index, image.Image)
		}
		seen[image.Image] = struct{}{}
		if err := image.Source.Validate(); err != nil {
			return fmt.Errorf("images[%d].source: %w", index, err)
		}
	}
	return nil
}

// Validate checks one project source.
func (s ProjectSource) Validate() error {
	switch s.Type {
	case ProjectSourceGit:
		if strings.TrimSpace(s.URL) == "" {
			return errors.New("url is required for git sources")
		}
		if strings.TrimSpace(s.Ref) == "" {
			return errors.New("ref is required for git sources")
		}
	case ProjectSourceLocal:
		if strings.TrimSpace(s.Path) == "" {
			return errors.New("path is required for local sources")
		}
	default:
		return fmt.Errorf("unsupported source type %q", s.Type)
	}
	if strings.TrimSpace(s.Context) == "" {
		return errors.New("context is required")
	}
	if err := validateProjectRelativePath("context", s.Context); err != nil {
		return err
	}
	if file := strings.TrimSpace(s.File); file != "" {
		if file == "." {
			return errors.New(`file "." must name a Dockerfile or Containerfile`)
		}
		if err := validateProjectRelativePath("file", file); err != nil {
			return err
		}
	}
	if s.Build != "" && strings.TrimSpace(s.Build) == "" {
		return errors.New("build must not be whitespace-only")
	}
	return nil
}

// validateProjectRelativePath accepts a relative path that stays inside the
// source root. "." is allowed so the source root itself can be the context.
func validateProjectRelativePath(field, value string) error {
	if filepath.IsAbs(value) {
		return fmt.Errorf("%s %q must be a relative path", field, value)
	}
	clean := filepath.Clean(value)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s %q must not escape the source root", field, value)
	}
	return nil
}
