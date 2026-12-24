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
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/labring/sealos/pkg/sreg/registry/crane"
	"github.com/labring/sealos/pkg/sreg/registry/save"

	"github.com/containerd/containerd/platforms"
	"github.com/containers/buildah/pkg/parse"
	"github.com/containers/image/v5/transports/alltransports"
	"github.com/containers/image/v5/types"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/labring/sealos/pkg/sreg/buildimage"

	"github.com/labring/sealos/pkg/constants"
	"github.com/labring/sealos/pkg/utils/logger"
)

type saverOptions struct {
	maxPullProcs int
	enabled      bool
	all          bool
	// preferLocalImages saves images that exist in the local containers store
	// from there instead of pulling them; the rest are pulled as usual.
	preferLocalImages bool
}

func (opts *saverOptions) RegisterFlags(fs *pflag.FlagSet) {
	fs.IntVar(&opts.maxPullProcs, "max-pull-procs", 5, "maximum number of goroutines for pulling")
	fs.BoolVar(&opts.enabled, "save-image", true, "store images that parsed from the specific directories")
	fs.BoolVar(&opts.all, "all", false, "pull all images if source image is a manifest list")
	fs.BoolVar(&opts.preferLocalImages, "prefer-local-images", false, "save images from the local containers store when present; pull the rest")
}

// containersStorageTransport prefixes an image reference so it is read from
// the local containers store.
const containersStorageTransport = "containers-storage:"

// saveRequest lists what runSaveImages has to store in the build context's
// registry directory. Local images are saved from the containers store under
// their plain references; the rest are pulled from their registries.
type saveRequest struct {
	local     []string
	remote    []string
	tars      []string
	dir       string
	platforms []v1.Platform
}

// empty reports whether there is nothing to save. Local images count: a
// package whose only referenced image was built locally still needs them.
func (r saveRequest) empty() bool {
	return len(r.local) == 0 && len(r.remote) == 0 && len(r.tars) == 0
}

func runSaveImages(contextDir string, platforms []v1.Platform, sys *types.SystemContext, opts *saverOptions) error {
	if !opts.enabled {
		logger.Warn("save-image is disabled, skip pulling images")
		return nil
	}
	images, err := buildimage.List(contextDir)
	if err != nil {
		return err
	}
	images, err = filterIgnoredImages(contextDir, images)
	if err != nil {
		return err
	}
	tars, err := buildimage.TarList(contextDir)
	if err != nil {
		return err
	}
	request := saveRequest{
		remote:    images,
		tars:      tars,
		dir:       filepath.Join(contextDir, constants.RegistryDirName),
		platforms: platforms,
	}
	if opts.preferLocalImages {
		request.local, request.remote = splitLocalImages(getContext(), sys, images)
		if len(request.local) != 0 {
			logger.Info("preferring local images %s", strings.Join(request.local, ", "))
		}
	}
	if request.empty() {
		return nil
	}
	auths, err := crane.GetAuthInfo(sys)
	if err != nil {
		return err
	}
	is := save.NewImageSaver(getContext(), opts.maxPullProcs, auths, opts.all)
	isTar := save.NewImageTarSaver(getContext(), opts.maxPullProcs, opts.all)
	return saveImages(request, is, isTar)
}

// saveImages stores the images of a request for every platform. Local images
// are read through the containers-storage transport; remote images and image
// tars keep their names, which the savers resolve.
func saveImages(req saveRequest, images, tars save.Registry) error {
	for _, pf := range req.platforms {
		if len(req.local) != 0 {
			if _, err := images.SaveImages(localImageNames(req.local), req.dir, pf); err != nil {
				return fmt.Errorf("failed to save local images: %w", err)
			}
			logger.Info("saving local images %s", strings.Join(req.local, ", "))
		}
		if len(req.remote) != 0 {
			saved, err := images.SaveImages(req.remote, req.dir, pf)
			if err != nil {
				return fmt.Errorf("failed to save images: %w", err)
			}
			logger.Info("saving images %s", strings.Join(saved, ", "))
		}
		if len(req.tars) != 0 {
			saved, err := tars.SaveImages(req.tars, req.dir, pf)
			if err != nil {
				return fmt.Errorf("failed to save tar images: %w", err)
			}
			logger.Info("saving tar images %s", strings.Join(saved, ", "))
		}
	}
	return nil
}

// splitLocalImages partitions images into those present in the local
// containers store and the rest. Local images keep their plain references.
func splitLocalImages(ctx context.Context, sys *types.SystemContext, images []string) (local, remote []string) {
	for _, image := range images {
		if imageExistsLocally(ctx, sys, image) {
			local = append(local, image)
			continue
		}
		remote = append(remote, image)
	}
	return local, remote
}

// imageExistsLocally reports whether the containers store holds an image that
// the containers-storage transport can read.
func imageExistsLocally(ctx context.Context, sys *types.SystemContext, image string) bool {
	ref, err := alltransports.ParseImageName(containersStorageTransport + image)
	if err != nil {
		return false
	}
	source, err := ref.NewImageSource(ctx, sys)
	if err != nil {
		return false
	}
	defer source.Close()
	return true
}

func localImageNames(images []string) []string {
	names := make([]string, 0, len(images))
	for _, image := range images {
		names = append(names, containersStorageTransport+image)
	}
	return names
}

func filterIgnoredImages(contextDir string, images []string) ([]string, error) {
	if len(images) == 0 {
		return images, nil
	}

	ignoreFile := filepath.Join(contextDir, ".sealignore")
	if _, err := os.Stat(ignoreFile); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return images, nil
		}
		return nil, fmt.Errorf("failed to access ignore file %s: %w", ignoreFile, err)
	}

	filtered, err := buildimage.Filter(images, ignoreFile)
	if err != nil {
		return nil, fmt.Errorf("failed to filter ignored images with %s: %w", ignoreFile, err)
	}

	return filtered, nil
}

func parsePlatforms(c *cobra.Command) ([]v1.Platform, error) {
	parsedPlatforms, err := parse.PlatformsFromOptions(c)
	if err != nil {
		return nil, err
	}
	// flags are not modified, use local platform
	switch len(parsedPlatforms) {
	case 0:
		return []v1.Platform{platforms.DefaultSpec()}, nil
	case 1:
		var platform v1.Platform
		idx0 := parsedPlatforms[0]
		if idx0.OS != "" {
			platform.OS = idx0.OS
		} else {
			platform.OS = runtime.GOOS
		}
		if idx0.Arch != "" {
			platform.Architecture = idx0.Arch
		} else {
			platform.Architecture = runtime.GOARCH
		}
		if idx0.Variant != "" {
			platform.Variant = idx0.Variant
		} else {
			platform.Variant = platforms.DefaultSpec().Variant
		}
		return []v1.Platform{platform}, nil
	}

	var ret []v1.Platform
	for _, pf := range parsedPlatforms {
		ret = append(ret, v1.Platform{Architecture: pf.Arch, OS: pf.OS, Variant: pf.Variant})
	}
	return ret, nil
}
