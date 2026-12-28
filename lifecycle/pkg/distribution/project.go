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
	"regexp"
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
	Image string `json:"image" yaml:"image"`
	// Tag is an optional image tag template. It is resolved from the source
	// state before the image is built, so a source change produces a new tag
	// even when the declared image reference does not change. The only
	// supported placeholder is {{ .Commit }}. When Tag is set, Image must be
	// a repository without a tag or digest.
	Tag    string        `json:"tag,omitempty" yaml:"tag,omitempty"`
	Source ProjectSource `json:"source" yaml:"source"`
}

// projectTagCommitPlaceholder matches the only placeholder allowed in a
// project image tag template.
var projectTagCommitPlaceholder = regexp.MustCompile(`\{\{\s*\.Commit\s*\}\}`)

// projectTagRegexp is the anchored form of the Docker tag grammar. The
// exported TagRegexp is intentionally unanchored.
var projectTagRegexp = regexp.MustCompile(`^` + reference.TagRegexp.String() + `$`)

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
		tag := strings.TrimSpace(image.Tag)
		if image.Tag != "" {
			if tag == "" {
				return fmt.Errorf("images[%d].tag must not be empty", index)
			}
			if !reference.IsNameOnly(ref) {
				return fmt.Errorf("images[%d].image %q must not include a tag or digest when tag is set", index, image.Image)
			}
			if err := validateProjectTagTemplate(tag); err != nil {
				return fmt.Errorf("images[%d].tag %q: %w", index, image.Tag, err)
			}
			if projectTagCommitPlaceholder.MatchString(tag) &&
				image.Source.Type == ProjectSourceGit &&
				!fullCommitSHA.MatchString(strings.TrimSpace(image.Source.Ref)) {
				return fmt.Errorf("images[%d].tag requires source.ref to be a full 40-character commit SHA for git sources, got %q", index, image.Source.Ref)
			}
		} else if reference.IsNameOnly(ref) {
			return fmt.Errorf("images[%d].image %q must include a tag or digest", index, image.Image)
		}
		identity := image.Image
		if tag != "" {
			identity = image.Image + ":" + tag
		}
		if _, exists := seen[identity]; exists {
			return fmt.Errorf("images[%d].image %q is declared more than once", index, identity)
		}
		seen[identity] = struct{}{}
		if err := image.Source.Validate(); err != nil {
			return fmt.Errorf("images[%d].source: %w", index, err)
		}
	}
	return nil
}

// validateProjectTagTemplate checks the static part of a tag template. The
// placeholder is replaced by a valid tag character so the rest of the
// template is still validated.
func validateProjectTagTemplate(tag string) error {
	if strings.TrimSpace(tag) == "" {
		return errors.New("must not be empty")
	}
	static := projectTagCommitPlaceholder.ReplaceAllString(tag, "x")
	if strings.Contains(static, "{{") || strings.Contains(static, "}}") {
		return errors.New(`may only use the {{ .Commit }} placeholder`)
	}
	if !projectTagRegexp.MatchString(static) {
		return fmt.Errorf("%q is not a valid image tag", tag)
	}
	return nil
}

// ExpandProjectTag resolves a tag template with the commit of its source.
func ExpandProjectTag(tag, commit string) (string, error) {
	if strings.TrimSpace(tag) == "" {
		return "", errors.New("tag is required")
	}
	if strings.TrimSpace(commit) == "" {
		return "", errors.New("commit is required")
	}
	expanded := projectTagCommitPlaceholder.ReplaceAllString(tag, commit)
	if !projectTagRegexp.MatchString(expanded) {
		return "", fmt.Errorf("resolved tag %q is not a valid image tag", expanded)
	}
	return expanded, nil
}

// ProjectImageRepository returns the normalized repository of an image
// reference. A tag or digest is ignored.
func ProjectImageRepository(image string) (string, error) {
	ref, err := reference.ParseNormalizedNamed(strings.TrimSpace(image))
	if err != nil {
		return "", err
	}
	return ref.Name(), nil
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
