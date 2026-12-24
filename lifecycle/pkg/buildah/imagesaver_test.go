// Copyright © 2022 sealos.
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

package buildah

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/spf13/pflag"
)

func TestFilterIgnoredImages(t *testing.T) {
	t.Run("filters images listed in sealignore", func(t *testing.T) {
		contextDir := t.TempDir()
		ignoreFile := filepath.Join(contextDir, ".sealignore")
		if err := os.WriteFile(ignoreFile, []byte("docker.io/library/nginx:latest\n"), 0o600); err != nil {
			t.Fatalf("write ignore file: %v", err)
		}

		got, err := filterIgnoredImages(contextDir, []string{
			"docker.io/library/nginx:latest",
			"docker.io/library/busybox:latest",
		})
		if err != nil {
			t.Fatalf("filter ignored images: %v", err)
		}

		want := []string{"docker.io/library/busybox:latest"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("filtered images = %v, want %v", got, want)
		}
	})

	t.Run("returns images unchanged when sealignore is absent", func(t *testing.T) {
		contextDir := t.TempDir()
		want := []string{"docker.io/library/busybox:latest"}

		got, err := filterIgnoredImages(contextDir, want)
		if err != nil {
			t.Fatalf("filter ignored images without file: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("filtered images = %v, want %v", got, want)
		}
	})
}

func TestSaverOptionsRegisterFlags(t *testing.T) {
	var opts saverOptions
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)

	opts.RegisterFlags(fs)

	flag := fs.Lookup("all")
	if flag == nil {
		t.Fatal("expected all flag to be registered")
	}
	if flag.DefValue != "false" {
		t.Fatalf("all flag default = %s, want false", flag.DefValue)
	}
}

func TestSaverOptionsPreferLocalImages(t *testing.T) {
	var opts saverOptions
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)

	opts.RegisterFlags(fs)

	flag := fs.Lookup("prefer-local-images")
	if flag == nil {
		t.Fatal("expected prefer-local-images flag to be registered")
	}
	if flag.DefValue != "false" {
		t.Fatalf("prefer-local-images default = %s, want false", flag.DefValue)
	}
	if err := fs.Parse([]string{"--prefer-local-images"}); err != nil {
		t.Fatalf("parse prefer-local-images: %v", err)
	}
	if !opts.preferLocalImages {
		t.Fatal("prefer-local-images did not set the option")
	}
}

func TestSplitLocalImagesKeepsEverythingRemoteWithoutStore(t *testing.T) {
	images := []string{
		"docker.io/library/nginx:latest",
		"ghcr.io/labring/sealos-user-controller:v5.1.2-rc6",
	}

	// No containers store is open in a unit test, so no image can be local.
	local, remote := splitLocalImages(context.Background(), nil, images)
	if len(local) != 0 {
		t.Fatalf("local images = %v, want none", local)
	}
	if !reflect.DeepEqual(remote, images) {
		t.Fatalf("remote images = %v, want %v", remote, images)
	}
}

func TestLocalImageNames(t *testing.T) {
	got := localImageNames([]string{"ghcr.io/labring/sealos-user-controller:v5.1.2-rc6"})
	want := []string{"containers-storage:ghcr.io/labring/sealos-user-controller:v5.1.2-rc6"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("local image names = %v, want %v", got, want)
	}
}

// recordingSaver records the image names each transport was asked to save.
type recordingSaver struct {
	calls [][]string
	err   error
}

func (r *recordingSaver) SaveImages(images []string, _ string, _ v1.Platform) ([]string, error) {
	r.calls = append(r.calls, images)
	return images, r.err
}

func TestSaveImagesRoutesLocalImagesThroughContainersStorage(t *testing.T) {
	images := &recordingSaver{}
	tars := &recordingSaver{}
	platform := v1.Platform{OS: "linux", Architecture: "amd64"}

	err := saveImages(saveRequest{
		local:     []string{"ghcr.io/labring/sealos-user-controller:v5.1.2-rc6"},
		remote:    []string{"docker.io/library/nginx:1.25"},
		tars:      []string{"docker.io/library/busybox:1.36@oci-archive:images/skopeo/busybox.tar"},
		dir:       "/ctx/registry",
		platforms: []v1.Platform{platform},
	}, images, tars)
	if err != nil {
		t.Fatalf("save images: %v", err)
	}
	want := [][]string{
		{"containers-storage:ghcr.io/labring/sealos-user-controller:v5.1.2-rc6"},
		{"docker.io/library/nginx:1.25"},
	}
	if !reflect.DeepEqual(images.calls, want) {
		t.Fatalf("image saver calls = %v, want %v", images.calls, want)
	}
	if len(tars.calls) != 1 {
		t.Fatalf("tar saver calls = %v, want one call", tars.calls)
	}
}

func TestSaveRequestWithOnlyLocalImagesIsNotEmpty(t *testing.T) {
	// A package whose only referenced image was built locally must not be
	// skipped by the "nothing to save" shortcut.
	if (saveRequest{local: []string{"ghcr.io/example/app:v1"}}).empty() {
		t.Fatal("a request with a local image must not be empty")
	}
	if !(saveRequest{}).empty() || !(saveRequest{platforms: []v1.Platform{{OS: "linux"}}}).empty() {
		t.Fatal("a request without images must be empty")
	}
}

func TestSaveImagesHandlesOnlyLocalImages(t *testing.T) {
	images := &recordingSaver{}
	err := saveImages(saveRequest{
		local:     []string{"ghcr.io/labring/sealos-user-controller:v5.1.2-rc6"},
		platforms: []v1.Platform{{OS: "linux", Architecture: "amd64"}},
	}, images, &recordingSaver{})
	if err != nil {
		t.Fatalf("save images: %v", err)
	}
	if len(images.calls) != 1 || images.calls[0][0] != "containers-storage:ghcr.io/labring/sealos-user-controller:v5.1.2-rc6" {
		t.Fatalf("image saver calls = %v, want the local image once", images.calls)
	}
}

func TestSaveImagesSkipsEmptyRequestsAndReportsErrors(t *testing.T) {
	images := &recordingSaver{}
	if err := saveImages(saveRequest{platforms: []v1.Platform{{OS: "linux"}}}, images, images); err != nil {
		t.Fatalf("save empty request: %v", err)
	}
	if len(images.calls) != 0 {
		t.Fatalf("image saver calls = %v, want none", images.calls)
	}

	images.err = errors.New("no such image")
	err := saveImages(saveRequest{local: []string{"ghcr.io/example/app:v1"}, platforms: []v1.Platform{{OS: "linux"}}}, images, images)
	if err == nil || !errors.Is(err, images.err) || !strings.Contains(err.Error(), "failed to save local images") {
		t.Fatalf("save error = %v, want the saver error wrapped", err)
	}
}
