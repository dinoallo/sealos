# Project Image Source Builds

## Summary

Add a `full-source` package mode that builds the application images referenced by a package's
charts and manifests from source, in addition to the package (cluster) image. The existing
`remote`, `source`, and `hybrid` modes keep their current behavior.

## Motivation

`sealos distribution install --package-mode source` builds the package image from
`packages/<name>/<version>/Kubefile`, but it does not build the application image that the
package's Helm chart references. `sealos build` scans the build context (`charts/`,
`manifests/`, `images/shim/`) and pulls those images from their registries into `registry/`
before the OCI build starts. For example, the `user-controller` package vendors a chart whose
`values.yaml` references `ghcr.io/labring/sealos-user-controller:v5.1.2-rc6`; in source mode
that image is still pulled from GHCR.

The upstream release pipeline builds the two artifacts in separate stages:

1. `image-build` compiles the component and builds the application image from
   `controllers/<module>/Dockerfile`.
2. `cluster-image-build` rewrites the chart/manifest image references to the new application
   image and builds the cluster image from `controllers/<module>/deploy/Kubefile`.

Source mode currently mirrors only the second stage. That is sufficient when the application
image is already published, but not for air-gapped installs, local development, or rebuilding a
release from source.

The `sagax` package avoids the problem by compiling its binaries and writing the images into the
cluster image's registry layout inside its Kubefile build. That works for a single self-contained
package but does not generalize to components whose application images are built from a separate
Dockerfile and referenced by vendored charts.

## Goals

- Build application ("project") images from source as part of a distribution install.
- Embed the locally built project images into the package image without pushing them to a
  registry.
- Keep `remote`, `source`, and `hybrid` behavior unchanged.
- Keep package metadata (`packages/<name>/<version>.yaml`) limited to name, version, and
  dependencies.
- Make the build plan explicit and cacheable per artifact.
- Fail with actionable errors when a source build is impossible.

## Non-Goals

- Publishing images to a registry.
- Building the `sealos` CLI binary from source.
- Multi-architecture project image builds in the first iteration (host platform only; see
  "Multi-arch").
- Changing the package image build semantics or the Kubefile format.

## Design

### 1. Mode Semantics

Extend `distribution.ResolveMode` with one value:

| Mode | Package image | Project images |
| --- | --- | --- |
| `remote` (default) | `remote.image` from the distribution manifest | Pulled from their registries |
| `source` | Built from `packages/<name>/<version>/Kubefile` | Pulled from their registries |
| `full-source` (new) | Built from `packages/<name>/<version>/Kubefile` | Built from `packages/<name>/<version>/project.yaml` |
| `hybrid` | `remote.image` if present, else source build | Pulled from their registries |

The modes form a ladder rather than two independent switches. "Project image from source"
implies "package image from source", because a locally built project image can only be consumed
by a locally built package image. The combination `project=source + package=remote` is therefore
not representable, which avoids an invalid state.

`hybrid` keeps its current meaning: prefer the remote package image and fall back to a source
build when the distribution entry has no `remote.image`. Project images are pulled from their
registries in `hybrid`, same as in `source`. `full-source` is the only mode that builds project
images from source.

### 2. Project Image Declaration

Add an optional `project.yaml` to the package build context:

```text
packages/<name>/<version>/
  Kubefile          # package image build (unchanged)
  project.yaml      # project image builds (new, optional)
```

Example for `user-controller`:

```yaml
images:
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
```

Schema:

- `images` (required, non-empty): project images to build. The common case is one entry; the
  list allows a package to produce several images.
  - `image` (required): the exact reference the package's charts/manifests expect. It must
    include a tag or digest unless `tag` is set. `sealos build` embeds the locally built image
    under this reference, so a mismatch produces a package image that still pulls the remote
    image.
  - `tag` (optional): a tag template resolved from the source state. The only placeholder is
    `{{ .Commit }}`. For `local` sources the commit is the short git commit of the checkout and
    `-dirty` is appended when the build context has uncommitted or untracked changes. For `git`
    sources `ref` must be a full 40-character commit SHA, because resolving a branch would
    require a network call while the plan is built. When `tag` is set, `image` must be a
    repository without a tag or digest.
  - `source` (required):
    - `type`: `git` or `local`.
    - `url`, `ref`: required for `git`. `ref` may be a branch, tag, or commit.
    - `path`: required for `local`. Absolute paths are used as-is; relative paths are resolved
      against `--source-root` when set, otherwise against the package repository root.
    - `context` (required): build context relative to the source root. Must not escape the
      source root.
    - `file` (optional, default `Dockerfile`): Dockerfile or Containerfile relative to the
      context.
    - `build` (optional): a shell script run inside the context before `sealos build`. It is
      executed with `sh -c`, so `export`, `cd`, functions, and `set -e` behave as in a normal
      script. `GOOS`, `GOARCH`, `TARGETARCH`, `SEALOS_PROJECT_CONTEXT`, and
      `SEALOS_PACKAGE_CONTEXT` are exported; use `$TARGETARCH` directly. The script is host-side,
      not a Dockerfile `RUN`; it is needed when the Dockerfile expects prebuilt artifacts (for
      example, `controllers/user/Dockerfile` copies `bin/controller-user-$TARGETARCH`, but the
      repository does not commit the binary). Use an inline multi-line string for short builds,
      or point at a script in the package build context for longer ones:
      `build: $SEALOS_PACKAGE_CONTEXT/build.sh`. Self-contained multi-stage Dockerfiles can omit
      `build`. Project build scripts run on the control machine and must find their own toolchain
      (Go, make, etc.); the installer does not provide one.
  - `platforms` (optional, follow-up): target platforms. The first iteration builds for the
    host platform.

Validation rules:

- `image` must parse as a normalized image reference and include a tag or digest, unless `tag`
  is set, in which case it must be a repository without a tag or digest.
- `tag` may only use the `{{ .Commit }}` placeholder and must resolve to a valid image tag.
- `tag` with a `git` source requires `ref` to be a full 40-character commit SHA.
- `source.type` must be `git` or `local`; `git` requires `url` and `ref`; `local` requires
  `path`.
- `context` must be a relative path without `..` components.
- `file` must exist in the context after the source is materialized.
- `build` must be a non-empty string when present.
- Every `image` should be referenced by the package build context (`charts/`, `manifests/`,
  `images/shim/`). An unreferenced declaration is reported as a warning because it usually means
  a typo or a stale chart pin; a strict mode may turn it into an error.

### 3. Build Plan and Execution

`distribution.BuildPlan` gains explicit project image stages:

```go
type BuildCommand struct {
    Name           string
    Args           []string
    Dir            string
    CacheKey       string        // stable part of the build cache key (see "Caching")
    CacheKeyInputs CacheKeyInputs // directories and files hashed when the build runs
}

type ProjectImagePlan struct {
    Image          string
    Source         ProjectSource
    Context        string
    CacheKey       string
    CacheKeyInputs CacheKeyInputs
}

type BuildPlan struct {
    PackageRef    string
    Image         string
    ProjectImages []ProjectImagePlan
    Commands      []BuildCommand
    CleanupDirs   []string
}
```

`Commands` remains the flattened, ordered command list consumed by the existing execution path;
`ProjectImages` carries per-image metadata for caching and reporting. `CleanupDir` becomes
`CleanupDirs` because a plan may own several source checkouts; `runBuildPlan` removes every entry
and is shared by `installBootstrap`, `resolveImagesWithPackages`, and `InstallIncrementalPackage`.

`ResolvePackages` produces, for each package in dependency order:

1. Materialize the project sources (clone/checkout for `git`, resolve the path for `local`).
2. For each declared project image, run its `build` script and then:

   ```text
   sealos build -t <project-image> -f <context>/<file> <context>
   ```

3. Build the package image:

   ```text
   sealos build -t sealos-pkg/<name>:<version> --prefer-local-images -f <ctx>/Kubefile <ctx>
   ```

The package build command passes `--prefer-local-images` only in `full-source` mode. In
`remote`, `source`, and `hybrid`, the command is unchanged.

The first iteration materializes a source once per package; sharing a checkout across packages
that use the same URL and ref is a follow-up (see Phase 2). For `git`, the plan clones the default
branch with `--depth 1 --no-checkout`, runs `git fetch --depth 1 origin <ref>`, and checks out
`FETCH_HEAD`. The explicit fetch accepts a branch, a tag, or a commit SHA alike, so the plan does
not need to know the ref type.

Project declarations are read while the plan is built, so `full-source` requires a local package
repository checkout; a git URL fails with that instruction before anything runs.

`installBootstrap` and `resolveImagesWithPackages` execute `plan.Commands` through
`runBuildPlan`, which logs the project images of a plan, runs non-build commands directly, and
wraps every `sealos build` in the build cache. `InstallIncrementalPackage` uses the same path, so
it also benefits from the cache.

### 4. Local Image Injection

`sealos build` pulls the images referenced by the build context before the OCI build. A project
image built in step 2 exists only in the local containers store, so the package build in step 3
would still try to pull the remote image and fail (or silently use a stale remote image).

Add a `sealos build` flag:

```text
--prefer-local-images   save images from the local containers store when present; pull the rest
```

When set, `runSaveImages` splits the image list:

- Images that exist in the local containers store are saved from `containers-storage:<image>`.
- The remaining images are pulled from their registries as before.

The existing `sync.ImageNameToReference` already supports the `containers-storage` transport, and
`RegistryToImage` strips the registry domain when computing the destination repository, so the
saved layout stays `registry/docker/<repo-without-domain>/...`. That is the layout
`package-init.sh` seeds into `sealos.hub` and the layout image-cri-shim expects, so no
install-time changes are needed.

Implementation notes:

- `runSaveImages` currently runs before `getStore(c)` in `buildCmd`. The store must be opened
  first so the `containers-storage` transport can resolve references. Move `getStore(c)` before
  `runSaveImages`, or initialize the store in the saver.
- Local lookup uses `containers-storage:<image>` and `NewImageSource`; an error means the image
  is not present locally and the normal remote pull is used.
- The flag defaults to false, so `sealos build` behavior is unchanged for existing callers.

Alternative considered: save the project image to `images/skopeo/<name>.tar`, add
`oci-archive:<tar>@<repo-without-domain>` to `images/skopeo/tar.txt`, and add the image to
`.sealignore`. This uses existing machinery but requires staging a copy of the package build
context to avoid mutating the package repository checkout. The `--prefer-local-images` approach
is simpler and keeps the build context read-only.

### 4b. Dynamic Tag Chart Injection

A dynamic tag is only useful when the deployed chart references it. The package build scans
`charts/` to collect images and copies the same chart directories into the package image, so the
resolved tag must be present in the chart values before `sealos build` runs. Before the package
build command, the installer patches every chart values file under `charts/` that references the
project image repository:

- `image.repository` + `image.tag`: set `image.tag` to the resolved tag.
- a full `image` string: replace the reference with `<repository>:<tag>`.

Build-time override files (`charts/<chart>.values.yaml`) are patched as well. The build context
must be writable for the duration of the package build; the original files are restored after it.
The package build cache key is computed before the patch, and it already contains the resolved tag
through the project image key. This makes the tag visible to both the image scan and the installed
Helm release, so `imagePullPolicy: IfNotPresent` cannot reuse a stale image after the source
changes.

### 5. Caching

The current build cache hashes the build context directory. That works for a local package
checkout but not for a temporary Git clone, and it does not account for the project image that
the package build embeds.

Add an explicit cache key to each build command:

```go
type CacheKeyDir struct {
    Path    string
    Exclude []string // top-level entries left out of the hash
}

type CacheKeyInputs struct {
    Dirs  []CacheKeyDir
    Files []string
}

type BuildCommand struct {
    Name           string
    Args           []string
    Dir            string
    CacheKey       string        // stable part of the key; see the struct in "Build Plan"
    CacheKeyInputs CacheKeyInputs // hashed when the build runs
}
```

`cachedBuildCommand` derives the key from `CacheKey` and the hashes of `CacheKeyInputs` when
`CacheKey` is present, and falls back to `hashDirectory(Dir)` otherwise.

Key derivation:

```text
projectStaticKey = SHA256(
    "project-image-v1", image,
    source.type, source.url, source.ref, source.path,
    context, file, buildScript
)

projectKey = SHA256(projectStaticKey, sourceContentHash)

packageKey = SHA256(
    "package-image-v1", packageRef,
    projectStaticKey[...],
    packageContextHash,
    sourceContentHash[...]
)
```

- `sourceContentHash` for `git` is the hash of `.git/HEAD` after the checkout, i.e. the resolved
  commit. It is independent of the clone path and of build outputs, so the same commit yields the
  same key on every machine. For `local` it is the content hash of the context directory,
  excluding `.git`, taken after the `build` script ran: the image embeds what the script produced,
  so a toolchain change that alters the output must invalidate the cache.
- `packageContextHash` is the content hash of the package build context, excluding `registry/`
  (generated by the build) and `.git`.
- Input hashes are memoized per plan, so the package build reuses the hashes the project builds
  already computed for the same directories and files.
- The package key includes every project key, so a changed project image invalidates the package
  image cache.
- The cache file remains `<build-cache>/<key>.tar`; a hit runs `sealos load -i <tar>`, a miss
  runs the build and then `sealos save -o <tar> <image>`. `--dry-run` prints the build command
  and writes nothing.
- Source-mode package builds use the same scheme with an empty project list.

### 6. Validation and Error Handling

| Condition | Behavior |
| --- | --- |
| `full-source` and a package has `project.yaml` but a required field is invalid | Fail before any build with the file path and field name |
| `full-source` and a package has no `project.yaml` | Build the package image only (without `--prefer-local-images`). Warning about images the package context references but nothing provides: Phase 2 |
| `project.yaml` declares an image not referenced by the package context | Not detected in Phase 1; the package build simply does not embed it. Warning: Phase 2 |
| `full-source` with a git URL as `packageRepo` | Fail before anything runs; use a local package repository checkout |
| Project build script fails | Fail with the failing command, which includes the script; the plan logs the package ref and project images right before its commands run, and the script output names the failing line |
| Package build fails in `full-source` | Fail with the build error plus a hint that only images declared in `project.yaml` are embedded locally and every other image is still pulled |
| `--prefer-local-images` is used with a store that cannot be opened | Fail with the store error; suggest running as the same user that built the project image |
| `full-source` with `--offline` and a `git` project source that is not cached | Not applicable yet: the installer has no `--offline` flag. Covered by the source cache proposal (Phase 2) |

### 7. Multi-arch

The first iteration builds project and package images for the host platform, matching the
current source-mode package build. Multi-arch is a follow-up:

- Add `platforms: [linux/amd64, linux/arm64]` to `project.yaml`.
- Run the `build` script and `sealos build --platform <platform>` per platform.
- Create a manifest list with `sealos manifest create` / `sealos manifest add`.
- Build the package image per platform, as the upstream CI does, and create a package manifest
  list.

### 8. CLI and Configuration

- `--package-mode` accepts `remote`, `source`, `full-source`, and `hybrid`.
- `Config.validate` accepts `full-source`.
- The config file key remains `packageMode`.
- Help text: "resolve packages from remote images, source builds, full source builds (project
  and package images), or hybrid mode".
- `--dry-run` prints the project build commands before the package build command.

### 9. Implementation Plan

#### Phase 1: Minimum viable full-source (implemented)

1. Add `full-source` to `ResolveMode` and config validation.
2. Add the `project.yaml` schema, loader, and validation.
3. Extend `BuildPlan` with project image stages and stable cache keys.
4. Add `--prefer-local-images` to `sealos build`.
5. Pass `--prefer-local-images` for package builds in `full-source`.
6. Add unit tests and verify with `--dry-run`.

#### Phase 2: Robustness

1. Share source checkouts across packages (integrate with the source cache proposal).
2. Add strict validation for remote images that `full-source` would still pull.
3. Align `InstallIncrementalPackage` with the cached build path.
4. Update the package repository skill and the distribution install skill.

#### Phase 3: Multi-arch and overrides

1. `platforms` in `project.yaml`, per-platform builds, manifest lists.
2. `--project-image <ref>` override for locally prebuilt project images.
3. Optional publish step.

## Backward Compatibility

- `remote`, `source`, and `hybrid` are unchanged.
- `full-source` is additive.
- `project.yaml` is optional; existing packages behave as before.
- `--prefer-local-images` defaults to false; `sealos build` behavior is unchanged unless the
  flag is passed.
- Build cache keys for source builds change to the stable scheme; old cache entries are ignored,
  not deleted.
- The distribution installer and `sealos build` are the same binary, so there is no version skew
  between `full-source` and `--prefer-local-images`.

## Testing

Unit tests:

- `project.yaml` parsing and validation (valid, missing fields, invalid refs, path escapes).
- `ResolvePackages` mode matrix (`remote`, `source`, `full-source`, `hybrid`).
- `full-source` plan ordering: project commands before the package command;
  `--prefer-local-images` on the package command.
- Cache key stability: the same source produces the same key across temp directories; a changed
  source produces a different key.
- `runSaveImages` with `--prefer-local-images`: local images saved from `containers-storage`,
  remote images pulled, mixed case.

Integration tests:

- Build a tiny project image from a local source, build a package image with a chart referencing
  it, inspect `registry/` in the package image, and confirm the project image is embedded.
- `sealos distribution install --package-mode full-source --dry-run` prints the project and
  package build commands in order.
- Build `user-controller` from source without GHCR access and install it on a test cluster.

## Open Questions

1. Naming: `full-source` vs `source-all` vs `project-source`.
2. Should `project.yaml` support multiple images per package from day one, or is one image enough
   for the first iteration?
3. Should `--prefer-local-images` be automatic when the image exists locally, or remain explicit?
4. Should `full-source` fail or warn when the package context references images that are not
   declared in `project.yaml`?
5. How should project sources interact with the source cache proposal (shared checkout,
   worktrees, integrity checks)?
6. Should the first iteration support `platforms`, or is host-platform-only acceptable?

## Deferred Work

- **Project-image availability fallback in `hybrid`**: a mode where project images prefer the
  published image and fall back to a source build when the registry is unavailable. This requires
  either a manifest probe at resolution time (network-dependent, needs the same credentials as
  `sealos build`) or a retry of the package build after a pull failure. It is out of scope for the
  first iteration; `hybrid` keeps its current project-image behavior (always pulled from the
  registry).

## References

- `.github/workflows/controller-build.yml` — upstream two-stage build (application image, then
  cluster image)
- `lifecycle/pkg/distribution/package.go` — `ResolveMode`, `ResolvePackages`, `buildPlanFromRepo`
- `lifecycle/pkg/buildah/imagesaver.go` — `runSaveImages`
- `lifecycle/pkg/buildah/build.go` — `buildCmd`, `saverOptions`
- `lifecycle/pkg/cloud/install/install.go` — `Config.PackageMode`, `cachedBuildCommand`,
  `hashDirectory`, `installBootstrap`
- `lifecycle/pkg/cloud/install/update.go` — `InstallIncrementalPackage`
- `lifecycle/cmd/sealos/cmd/distribution.go` — CLI flags and validation
- `packages/user-controller/v5.1.2-rc6/` — example package with a chart-referenced project image
