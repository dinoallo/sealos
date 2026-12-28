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

const validProjectYAML = `images:
  - image: ghcr.io/labring/sealos-user-controller:v5.1.2-rc6
    source:
      type: git
      url: https://github.com/labring/sealos.git
      ref: v5.1.2-rc6
      context: controllers/user
      file: Dockerfile
      build: |
        make build
        mv bin/manager bin/controller-user-$TARGETARCH
`

func writeProjectFile(t *testing.T, content string) string {
	t.Helper()
	repoRoot := t.TempDir()
	dir := filepath.Join(repoRoot, "packages", "user-controller", "v5.1.2-rc6")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ProjectImageFileName), []byte(content), 0o644))
	return repoRoot
}

func TestLoadProjectImages(t *testing.T) {
	repoRoot := writeProjectFile(t, validProjectYAML)

	images, err := LoadProjectImages(repoRoot, "user-controller", "v5.1.2-rc6")
	require.NoError(t, err)
	require.NotNil(t, images)
	require.Len(t, images.Images, 1)
	project := images.Images[0]
	require.Equal(t, "ghcr.io/labring/sealos-user-controller:v5.1.2-rc6", project.Image)
	require.Equal(t, ProjectSourceGit, project.Source.Type)
	require.Equal(t, "https://github.com/labring/sealos.git", project.Source.URL)
	require.Equal(t, "v5.1.2-rc6", project.Source.Ref)
	require.Equal(t, "controllers/user", project.Source.Context)
	require.Equal(t, "Dockerfile", project.Source.File)
	require.Contains(t, project.Source.Build, "$TARGETARCH")
}

func TestLoadProjectImagesWithoutDeclaration(t *testing.T) {
	images, err := LoadProjectImages(t.TempDir(), "user-controller", "v5.1.2-rc6")
	require.NoError(t, err)
	require.Nil(t, images)
}

func TestLoadProjectImagesDynamicTag(t *testing.T) {
	repoRoot := writeProjectFile(t, `images:
  - image: ghcr.io/sealos-apps/rearguard
    tag: 0.1.0-{{ .Commit }}
    source:
      type: local
      path: /root/rearguard
      context: .
`)

	images, err := LoadProjectImages(repoRoot, "user-controller", "v5.1.2-rc6")
	require.NoError(t, err)
	require.NotNil(t, images)
	require.Len(t, images.Images, 1)
	require.Equal(t, "ghcr.io/sealos-apps/rearguard", images.Images[0].Image)
	require.Equal(t, "0.1.0-{{ .Commit }}", images.Images[0].Tag)
}

func TestLoadProjectImagesRejectsUnknownFields(t *testing.T) {
	repoRoot := writeProjectFile(t, "images:\n  - image: ghcr.io/example/app:v1.0.0\n    typo: true\n")

	_, err := LoadProjectImages(repoRoot, "user-controller", "v5.1.2-rc6")
	require.ErrorContains(t, err, filepath.Join("packages", "user-controller", "v5.1.2-rc6", ProjectImageFileName))
	require.ErrorContains(t, err, `unknown field "typo"`)
}

func TestProjectImagesValidate(t *testing.T) {
	tests := []struct {
		name    string
		images  ProjectImages
		wantErr string
	}{
		{name: "empty list", images: ProjectImages{}, wantErr: "images is required"},
		{
			name:    "image without tag",
			images:  ProjectImages{Images: []ProjectImage{{Image: "ghcr.io/example/app", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "."}}}},
			wantErr: "must include a tag or digest",
		},
		{
			name:    "invalid image",
			images:  ProjectImages{Images: []ProjectImage{{Image: "NOT AN IMAGE!!:v1", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "."}}}},
			wantErr: "is invalid",
		},
		{
			name: "duplicate image",
			images: ProjectImages{Images: []ProjectImage{
				{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "."}},
				{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "."}},
			}},
			wantErr: "declared more than once",
		},
		{
			name:    "git without ref",
			images:  ProjectImages{Images: []ProjectImage{{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: ProjectSourceGit, URL: "https://example.com/repo.git", Context: "."}}}},
			wantErr: "ref is required for git sources",
		},
		{
			name:    "local without path",
			images:  ProjectImages{Images: []ProjectImage{{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: ProjectSourceLocal, Context: "."}}}},
			wantErr: "path is required for local sources",
		},
		{
			name:    "unsupported type",
			images:  ProjectImages{Images: []ProjectImage{{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: "svn", Context: "."}}}},
			wantErr: `unsupported source type "svn"`,
		},
		{
			name:    "absolute context",
			images:  ProjectImages{Images: []ProjectImage{{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "/etc"}}}},
			wantErr: `context "/etc" must be a relative path`,
		},
		{
			name:    "context escapes the source root",
			images:  ProjectImages{Images: []ProjectImage{{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "../app"}}}},
			wantErr: `context "../app" must not escape the source root`,
		},
		{
			name:    "file escapes the context",
			images:  ProjectImages{Images: []ProjectImage{{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "app", File: "../Dockerfile"}}}},
			wantErr: `file "../Dockerfile" must not escape the source root`,
		},
		{
			name:    "whitespace-only build",
			images:  ProjectImages{Images: []ProjectImage{{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "app", Build: "  \n"}}}},
			wantErr: "build must not be whitespace-only",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.images.Validate()
			if test.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.wantErr)
		})
	}
}

func TestProjectImagesValidateAcceptsDigestsAndDefaults(t *testing.T) {
	images := ProjectImages{Images: []ProjectImage{
		{Image: "ghcr.io/example/app@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Source: ProjectSource{Type: ProjectSourceGit, URL: "https://example.com/repo.git", Ref: "0123abcd", Context: "app"}},
		{Image: "ghcr.io/example/app:v1.0.0", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "./app/nested/"}},
	}}
	require.NoError(t, images.Validate())
}

func TestProjectImagesValidateDynamicTag(t *testing.T) {
	valid := func(tag string) ProjectImages {
		return ProjectImages{Images: []ProjectImage{{
			Image:  "ghcr.io/example/app",
			Tag:    tag,
			Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "."},
		}}}
	}
	for _, tag := range []string{"0.1.0-{{ .Commit }}", "9999-{{.Commit}}", "v1"} {
		images := valid(tag)
		require.NoError(t, images.Validate(), tag)
	}

	tests := []struct {
		name    string
		images  ProjectImages
		wantErr string
	}{
		{
			name: "image includes a tag",
			images: ProjectImages{Images: []ProjectImage{{
				Image:  "ghcr.io/example/app:v1",
				Tag:    "0.1.0-{{ .Commit }}",
				Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "."},
			}}},
			wantErr: "must not include a tag or digest when tag is set",
		},
		{
			name: "image includes a digest",
			images: ProjectImages{Images: []ProjectImage{{
				Image:  "ghcr.io/example/app@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Tag:    "0.1.0-{{ .Commit }}",
				Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "."},
			}}},
			wantErr: "must not include a tag or digest when tag is set",
		},
		{
			name:    "unknown placeholder",
			images:  valid("0.1.0-{{ .Version }}"),
			wantErr: "may only use the {{ .Commit }} placeholder",
		},
		{
			name:    "invalid resolved tag",
			images:  valid("0.1.0 {{ .Commit }}"),
			wantErr: "is not a valid image tag",
		},
		{
			name:    "empty tag",
			images:  valid("  "),
			wantErr: "must not be empty",
		},
		{
			name: "duplicate dynamic image",
			images: ProjectImages{Images: []ProjectImage{
				{Image: "ghcr.io/example/app", Tag: "0.1.0-{{ .Commit }}", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "."}},
				{Image: "ghcr.io/example/app", Tag: "0.1.0-{{ .Commit }}", Source: ProjectSource{Type: ProjectSourceLocal, Path: "/src", Context: "."}},
			}},
			wantErr: "declared more than once",
		},
		{
			name: "git source with a branch ref",
			images: ProjectImages{Images: []ProjectImage{{
				Image:  "ghcr.io/example/app",
				Tag:    "0.1.0-{{ .Commit }}",
				Source: ProjectSource{Type: ProjectSourceGit, URL: "https://example.com/repo.git", Ref: "main", Context: "."},
			}}},
			wantErr: "full 40-character commit SHA",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.images.Validate()
			require.ErrorContains(t, err, test.wantErr)
		})
	}
}

func TestExpandProjectTag(t *testing.T) {
	tag, err := ExpandProjectTag("0.1.0-{{ .Commit }}", "0123456789ab")
	require.NoError(t, err)
	require.Equal(t, "0.1.0-0123456789ab", tag)

	tag, err = ExpandProjectTag("9999-{{.Commit}}", "0123456789ab-dirty")
	require.NoError(t, err)
	require.Equal(t, "9999-0123456789ab-dirty", tag)

	_, err = ExpandProjectTag("0.1.0-{{ .Commit }}", "")
	require.ErrorContains(t, err, "commit is required")

	_, err = ExpandProjectTag("", "0123456789ab")
	require.ErrorContains(t, err, "tag is required")
}

func TestProjectImagesValidateStaticTagOnGitBranch(t *testing.T) {
	images := ProjectImages{Images: []ProjectImage{{
		Image:  "ghcr.io/example/app",
		Tag:    "v1",
		Source: ProjectSource{Type: ProjectSourceGit, URL: "https://example.com/repo.git", Ref: "main", Context: "."},
	}}}
	require.NoError(t, images.Validate())
}

func TestProjectImageRepository(t *testing.T) {
	repo, err := ProjectImageRepository("ghcr.io/sealos-apps/rearguard")
	require.NoError(t, err)
	require.Equal(t, "ghcr.io/sealos-apps/rearguard", repo)

	repo, err = ProjectImageRepository("ghcr.io/sealos-apps/rearguard:0.1.0")
	require.NoError(t, err)
	require.Equal(t, "ghcr.io/sealos-apps/rearguard", repo)
}
