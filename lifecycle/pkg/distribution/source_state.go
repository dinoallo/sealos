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
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// projectCommitLength is the number of hexadecimal digits used for a short
// commit in a dynamic image tag. It is long enough to avoid collisions in
// practical repositories and short enough to keep tags readable.
const projectCommitLength = 12

var fullCommitSHA = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// ResolveProjectImageTag resolves the dynamic tag of a project image from the
// state of its source. contextDir is the materialized local source context;
// git sources use their declared ref when it is a full commit SHA. It returns
// an empty tag when the declaration is static.
func ResolveProjectImageTag(project ProjectImage, contextDir string) (string, error) {
	tag := strings.TrimSpace(project.Tag)
	if tag == "" {
		return "", nil
	}
	if !projectTagCommitPlaceholder.MatchString(tag) {
		// A static tag does not depend on the source state.
		if !projectTagRegexp.MatchString(tag) {
			return "", fmt.Errorf("tag %q is not a valid image tag", tag)
		}
		return tag, nil
	}
	commit, err := projectSourceCommit(project.Source, contextDir)
	if err != nil {
		return "", err
	}
	return ExpandProjectTag(tag, commit)
}

// projectSourceCommit identifies the state of a project source. Local sources
// are expected to be git checkouts; git sources are identified by their
// declared commit. Branch and tag refs are rejected because resolving them
// would require a network call while the build plan is constructed.
func projectSourceCommit(source ProjectSource, contextDir string) (string, error) {
	switch source.Type {
	case ProjectSourceLocal:
		commit, err := gitShortCommit(contextDir)
		if err != nil {
			return "", err
		}
		dirty, err := gitDirty(contextDir)
		if err != nil {
			return "", err
		}
		if dirty {
			commit += "-dirty"
		}
		return commit, nil
	case ProjectSourceGit:
		ref := strings.TrimSpace(source.Ref)
		if !fullCommitSHA.MatchString(ref) {
			return "", fmt.Errorf("dynamic tag requires a full 40-character commit SHA as ref for git sources, got %q", source.Ref)
		}
		return strings.ToLower(ref[:projectCommitLength]), nil
	default:
		return "", fmt.Errorf("unsupported source type %q", source.Type)
	}
}

// gitShortCommit returns the abbreviated commit checked out in dir.
func gitShortCommit(dir string) (string, error) {
	out, err := projectGitOutput(dir, "rev-parse", "--short="+strconv.Itoa(projectCommitLength), "HEAD")
	if err != nil {
		return "", fmt.Errorf("resolve git commit: %w", err)
	}
	commit := strings.TrimSpace(out)
	if commit == "" {
		return "", fmt.Errorf("git commit of %s is empty", dir)
	}
	return commit, nil
}

// gitDirty reports whether the working tree under dir, which may be a
// subdirectory of the repository, has uncommitted or untracked changes.
func gitDirty(dir string) (bool, error) {
	out, err := projectGitOutput(dir, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal", "--", ".")
	if err != nil {
		return false, fmt.Errorf("check git status: %w", err)
	}
	return strings.TrimSpace(out) != "", nil
}

// projectGitOutput runs git in dir and returns its combined output.
func projectGitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output)), nil
}
