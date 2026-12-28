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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), output)
	return strings.TrimSpace(string(output))
}

// writeGitProjectSource creates a local git checkout with one committed file.
func writeGitProjectSource(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-q")
	runTestGit(t, dir, "config", "user.email", "test@example.com")
	runTestGit(t, dir, "config", "user.name", "Test")
	runTestGit(t, dir, "config", "commit.gpgsign", "false")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644))
	runTestGit(t, dir, "add", "Dockerfile")
	runTestGit(t, dir, "commit", "-q", "-m", "initial")
	return dir
}

func TestResolveProjectImageTagLocalGitSource(t *testing.T) {
	dir := writeGitProjectSource(t)
	full := runTestGit(t, dir, "rev-parse", "HEAD")
	want := full[:projectCommitLength]

	project := ProjectImage{
		Image:  "ghcr.io/sealos-apps/rearguard",
		Tag:    "0.1.0-{{ .Commit }}",
		Source: ProjectSource{Type: ProjectSourceLocal, Path: dir, Context: "."},
	}
	tag, err := ResolveProjectImageTag(project, dir)
	require.NoError(t, err)
	require.Equal(t, "0.1.0-"+want, tag)

	// A modified tracked file is part of the source state and must change
	// the tag even though the commit did not move.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM alpine\n"), 0o644))
	tag, err = ResolveProjectImageTag(project, dir)
	require.NoError(t, err)
	require.Equal(t, "0.1.0-"+want+"-dirty", tag)
}

func TestResolveProjectImageTagStaticDeclaration(t *testing.T) {
	project := ProjectImage{
		Image:  "ghcr.io/example/app:v1",
		Source: ProjectSource{Type: ProjectSourceLocal, Path: t.TempDir(), Context: "."},
	}
	tag, err := ResolveProjectImageTag(project, "/does/not/matter")
	require.NoError(t, err)
	require.Empty(t, tag)
}

func TestResolveProjectImageTagStaticTagDoesNotNeedGit(t *testing.T) {
	dir := t.TempDir()
	project := ProjectImage{
		Image:  "ghcr.io/example/app",
		Tag:    "v1",
		Source: ProjectSource{Type: ProjectSourceLocal, Path: dir, Context: "."},
	}
	tag, err := ResolveProjectImageTag(project, dir)
	require.NoError(t, err)
	require.Equal(t, "v1", tag)
}

func TestResolveProjectImageTagRejectsNonGitLocalSource(t *testing.T) {
	dir := t.TempDir()
	project := ProjectImage{
		Image:  "ghcr.io/example/app",
		Tag:    "0.1.0-{{ .Commit }}",
		Source: ProjectSource{Type: ProjectSourceLocal, Path: dir, Context: "."},
	}
	_, err := ResolveProjectImageTag(project, dir)
	require.ErrorContains(t, err, "resolve git commit")
}

func TestResolveProjectImageTagGitCommitRef(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	project := ProjectImage{
		Image:  "ghcr.io/example/app",
		Tag:    "9999-{{ .Commit }}",
		Source: ProjectSource{Type: ProjectSourceGit, URL: "https://example.com/repo.git", Ref: commit, Context: "."},
	}
	tag, err := ResolveProjectImageTag(project, "")
	require.NoError(t, err)
	require.Equal(t, "9999-0123456789ab", tag)
}

func TestResolveProjectImageTagRejectsGitBranchRef(t *testing.T) {
	project := ProjectImage{
		Image:  "ghcr.io/example/app",
		Tag:    "0.1.0-{{ .Commit }}",
		Source: ProjectSource{Type: ProjectSourceGit, URL: "https://example.com/repo.git", Ref: "main", Context: "."},
	}
	_, err := ResolveProjectImageTag(project, "")
	require.ErrorContains(t, err, "full 40-character commit SHA")
}
