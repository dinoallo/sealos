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
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/labring/sealos/pkg/distribution"
	"sigs.k8s.io/yaml"
)

// BundleOptions configures distribution bundle export.
type BundleOptions struct {
	// Output is the tar archive path.
	Output string
	// Prefetch pulls and saves every package image into the bundle.
	Prefetch bool
	// Runner executes sealos pull/save commands when Prefetch is set.
	Runner Runner
	// Stdout receives progress messages.
	Stdout io.Writer
}

const bundleReadme = `# Sealos distribution bundle

This bundle contains distribution.yaml, package metadata, and images.txt.
Install it with:

    sealos distribution install <distribution@version> --bundle <bundle.tar> \
      --masters <ip[:port]> --user <ssh-user>

Add --nodes <ip[:port],...> to install worker nodes, and --package-mode remote
when the bundle only contains image references.
With --prefetch, images/ contains saved image tarballs that can be loaded
with:

    for image in images/*.tar; do sealos load -i "$image"; done
`

// ExportBundle writes a self-contained distribution bundle. The bundle
// contains the distribution manifest, package metadata, and the image list.
// With Prefetch set, images are pulled and saved into the bundle.
func ExportBundle(ctx context.Context, manifest *distribution.Manifest, resolved []distribution.ResolvedPackage, repoRoot string, options BundleOptions) error {
	if manifest == nil {
		return errors.New("distribution manifest is nil")
	}
	if strings.TrimSpace(options.Output) == "" {
		return errors.New("bundle output path is required")
	}
	if options.Prefetch && options.Runner == nil {
		return errors.New("bundle runner is required when prefetch is enabled")
	}
	if options.Stdout == nil {
		options.Stdout = io.Discard
	}
	dir, err := os.MkdirTemp("", "sealos-distribution-bundle-*")
	if err != nil {
		return fmt.Errorf("create bundle directory: %w", err)
	}
	defer os.RemoveAll(dir)

	bundleManifest := *manifest
	bundleManifest.PackageRepo = "packages"
	data, err := yaml.Marshal(bundleManifest)
	if err != nil {
		return fmt.Errorf("encode bundle manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "distribution.yaml"), data, 0o644); err != nil {
		return fmt.Errorf("write bundle manifest: %w", err)
	}

	for _, item := range resolved {
		source := filepath.Join(repoRoot, "packages", item.Package.Name, item.Package.Version+".yaml")
		if _, err := os.Stat(source); err != nil {
			continue
		}
		target := filepath.Join(dir, "packages", item.Package.Name, item.Package.Version+".yaml")
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("create bundle package directory: %w", err)
		}
		data, err := os.ReadFile(source)
		if err != nil {
			return fmt.Errorf("read package metadata %s: %w", item.Package.Ref(), err)
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return fmt.Errorf("write package metadata %s: %w", item.Package.Ref(), err)
		}
	}

	images := make([]string, 0, len(resolved))
	for _, item := range resolved {
		if strings.TrimSpace(item.Image) != "" {
			images = append(images, item.Image)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "images.txt"), []byte(strings.Join(images, "\n")+"\n"), 0o644); err != nil {
		return fmt.Errorf("write bundle image list: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(bundleReadme), 0o644); err != nil {
		return fmt.Errorf("write bundle readme: %w", err)
	}

	if options.Prefetch {
		imagesDir := filepath.Join(dir, "images")
		if err := os.MkdirAll(imagesDir, 0o755); err != nil {
			return fmt.Errorf("create bundle image directory: %w", err)
		}
		for _, image := range images {
			if err := options.Runner.Run(ctx, Command{Name: "sealos", Args: []string{"pull", "-q", image}}); err != nil {
				return fmt.Errorf("pull image %s: %w", image, err)
			}
			target := filepath.Join(imagesDir, bundleImageFileName(image)+".tar")
			if err := options.Runner.Run(ctx, Command{Name: "sealos", Args: []string{"save", "-o", target, image}}); err != nil {
				return fmt.Errorf("save image %s: %w", image, err)
			}
		}
	}

	if err := writeTarArchive(dir, options.Output); err != nil {
		return fmt.Errorf("write bundle archive: %w", err)
	}
	fmt.Fprintf(options.Stdout, "exported %s to %s (%d packages, %d images)\n", manifest.Ref(), options.Output, len(resolved), len(images))
	return nil
}

func bundleImageFileName(image string) string {
	replacer := strings.NewReplacer("/", "_", ":", "_", "@", "_")
	return replacer.Replace(image)
}

func writeTarArchive(root, output string) error {
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(output, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := tar.NewWriter(file)
	defer writer.Close()
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(rel)
		if err := writer.WriteHeader(header); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		source, err := os.Open(path)
		if err != nil {
			return err
		}
		defer source.Close()
		_, err = io.Copy(writer, source)
		return err
	})
}
