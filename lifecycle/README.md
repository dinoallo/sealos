# Kubernetes Lifecycle Management

Sealos provides a powerful set of tools that allow users to easily manage the entire lifecycle of a cluster.

## Features

With Sealos, you can install a bare Kubernetes cluster without any components. Additionally, Sealos can assemble various
upper-layer distributed applications on top of Kubernetes using cluster image capabilities, such as databases, message
queues, and more.

Sealos not only allows you to install a single-node Kubernetes development environment but also enables you to build
production-grade highly available clusters with thousands of nodes.

Sealos offers features like cluster scaling, backup and recovery, and cluster release. It provides an excellent
Kubernetes runtime experience even in offline environments.

## Key Features

- ARM support. Offline packages v1.20 and above support integration with both containerd and Docker.
- Provides 99-year certificates and supports cluster backup and upgrade.
- Does not rely on Ansible, HAProxy, or Keepalived. It is a standalone binary tool with zero dependencies.
- Provides offline installation. Different versions of Kubernetes only require different cluster images.
- High availability is achieved through localLB based on IPVS, which consumes fewer resources and provides stability and
  reliability, similar to kube-proxy implementation.
- Automatically recognizes image names using image-cri-shim, making offline delivery more convenient.
- Almost compatible with all x86_64 architectures that support systemd.
- Easy addition/deletion of cluster nodes.
- Trusted by tens of thousands of users in production environments, stable and reliable.
- Supports cluster images, allowing you to customize and combine the cluster components you need, such as OpenEBS
  storage + database + MinIO object storage.
- Uses the SDK of Buildah to standardize the image format, fully compatible with OCI standards.

## Running a Kubernetes Cluster with Sealos

Running a Kubernetes cluster with Sealos is straightforward. Just follow these steps:

```bash
$ curl -sfL  https://raw.githubusercontent.com/labring/sealos/v4.3.0/scripts/install.sh \
    | sh -s v4.3.0 labring/sealos
# Create a cluster
$ sealos run labring/kubernetes:v1.25.0-4.2.0 labring/helm:v3.8.2 labring/calico:v3.24.1 \
     --masters 192.168.64.2,192.168.64.22,192.168.64.20 \
     --nodes 192.168.64.21,192.168.64.19 -p [your-ssh-passwd]
```

[![asciicast](https://asciinema.org/a/519263.svg)](https://asciinema.org/a/519263?speed=3)

## Running Distributed Applications on the Cluster

With the `sealos run` command, you can run various distributed applications on the cluster, such as databases, message
queues, AI capabilities, and even enterprise-level SaaS software. For example:

```shell
# MySQL cluster
$ sealos run labring/mysql-operator:8.0.23-14.1

# Clickhouse cluster
$ sealos run labring/clickhouse:0.18.4

# Redis cluster
$ sealos run labring/redis-operator:3.1.4
```

## Installing Sealos Cloud from a Distribution

Sealos Cloud installations are tracked by distribution manifests in the external Sealos package repository.
The `platform` distribution is rolling: `platform@latest` always resolves the current package set. The CLI caches
that Git repository locally and updates it at most once per day:

```shell
sealos repo sync
sealos repo status
sealos distribution list
sealos distribution show platform@latest
sealos distribution validate platform@latest
sealos distribution install platform@latest --masters 192.0.2.10:22 --interactive=false
```

`distribution install` resolves the manifest from the repository cache. It still accepts an inline
`distributionManifest` through `--config`; inline metadata takes precedence over the repository. Add
`--validate` to validate the configuration and manifest without installing, and `--dry-run` to print the resolved
package order and the commands without executing them.

`cloudDomain` is only required for the `cloud` distribution. Platform distributions do not install a Cloud ingress,
so it may be omitted for them.

After installing a distribution, the CLI records its package state on the control machine under
`/var/lib/sealos/package-state/`. Repository synchronization only updates the local catalog; it does not change a
cluster. To inspect and apply a newer SOTW manifest, use the commands below. Diff and update compare package
fingerprints, so a changed `latest` manifest is detected even though its version label does not change:

```shell
sealos distribution diff platform@latest --cluster default
sealos distribution update platform@latest --cluster default
sealos distribution status --cluster default
```

To remove a distribution-installed cluster, use the distribution-specific reset command. It validates the recorded
target, removes the distribution runtime, reuses the existing cluster reset engine, and deletes the local package
state only after the remote reset succeeds:

```shell
sealos distribution reset --cluster default
```

`--cluster` is the stable cluster name or ID used by distribution state. Master and worker addresses are connection
metadata, not cluster identity, so changing a master address does not create a new distribution target. Use
`--masters`, `--nodes`, `--user`, `--ssh-key`, or `--ssh-port` only for the initial install/adopt or to override
recorded connection metadata. `--target-id` remains a compatibility alias for older state directories. Add `--force`
only when the destructive confirmation should be skipped. This command is separate from `sealos reset`, which
continues to operate on a named legacy Clusterfile.

New packages are installed in SOTW order. Changed standalone packages are applied after confirmation. Kubernetes,
Cilium, and Cloud aggregate package changes are reported as blocked, while packages removed from a newer SOTW are
reported as orphaned and are not automatically uninstalled. Use `--yes` for non-interactive updates. An existing
cluster created before package-state tracking must be adopted explicitly:

```shell
sealos distribution adopt cloud-pro@v5.1.2-rc6 --cluster default --masters 192.0.2.10
```

Use a different `--cluster` value when the same control machine manages multiple clusters, and `--state-dir` to
select a different state root for an isolated environment or test.

To install without network access to the package repository, export a bundle and install from it:

```shell
sealos distribution export platform@latest --output platform.tar
sealos distribution install platform@latest --bundle platform.tar \
  --masters 192.0.2.10:22 --interactive=false
```

The bundle contains the distribution manifest, package metadata, and the image list. Add `--prefetch` to pull and
save every package image into the bundle for a fully offline control machine. `--offline` uses the existing
repository cache without network access.

Before installing, `sealos distribution preflight <distribution@version>` checks the configuration, manifest
resolution, SSH reachability, disk space, listening ports, containerd, and registry access. Checks that require a
remote node are skipped when no master or SSH key is configured.

Use `--refresh` to force a repository update or `--offline` to use the existing cache. The repository can be
overridden with `--repo`, `--repo-ref`, and `--repo-cache`, or with `SEALOS_PACKAGE_REPO`,
`SEALOS_PACKAGE_REPO_REF`, and `SEALOS_PACKAGE_REPO_CACHE`. The default repository is
`https://github.com/dinoallo/sealos-package-repository.git`.

The persistent configuration file is `$XDG_CONFIG_HOME/sealos/config.yaml` or
`~/.config/sealos/config.yaml`:

```yaml
repository:
  url: https://github.com/dinoallo/sealos-package-repository.git
  ref: master
```

Configuration precedence is CLI flags, environment variables, this file, then built-in defaults. The cache path is
derived from the repository URL and ref when `cacheDir` is omitted.

A minimal repository layout is available at
`https://github.com/dinoallo/sealos-package-repository.git`.

Use `--interactive=false` with `--masters` for automation; add `--cloud-domain` for the `cloud`
distribution. The legacy `scripts/cloud/install-v2.sh` entrypoint remains as a compatibility wrapper and
forwards to this command.

Installation parameters can also be kept in a YAML file and passed to both `install` and `update`.
`cloudDomain` is only required for the `cloud` distribution; omit it for platform distributions.

```yaml
cluster: prod
masters: 192.0.2.10
nodes: ""
cloudDomain: cloud.example.com
cloudPort: 443
user: root
sshKey: /root/.ssh/id_rsa
sshPort: 22
registryPassword: change-me
serviceNodePortRange: 30000-50000
packageMode: remote
ciliumVersion: v1.16.9
```

Use it with `sealos distribution install cloud-pro@v5.1.2-rc6 --config install.yaml` or
`sealos distribution update cloud-pro@v5.1.2-rc7 --config install.yaml`. Command-line flags override the file;
the file overrides environment variables and built-in defaults. In interactive mode, values supplied by the file are
not prompted again. Unknown YAML fields and malformed values are rejected.

Each distribution selects exact package references from the repository catalog. The package manifest records its remote
OCI image, optional digest, dependencies, and ordered local/Git build sources. Package versions should be immutable;
publish a new package version when any of these fields change:

```yaml
name: cloud
version: v5.1.0
packages:
  - sealos-cloud-user-controller@v5.1.0
```

Remote images are the default resolution mode; source builds are explicit:

```shell
sealos distribution install cloud-pro@v5.1.2-rc6 --package-mode remote
sealos distribution install <distribution@version> --package-mode source
sealos distribution install <distribution@version> --package-mode full-source
sealos distribution install <distribution@version> --package-mode hybrid
```

When a distribution contains multiple versions of the same bootstrap package, the first Cilium package selected by
the distribution manifest is used by default. Override it explicitly with `--cilium-version` or
`SEALOS_V2_CILIUM_VERSION`; for example, Cloud-Pro rc6 lists `v1.16.9` first, while the platform example selects
its only Cilium package, `v1.17.1`.

`source` mode builds each package from the package repository's
`packages/<name>/<version>/Kubefile` build context. It requires a readable local checkout, for example
`--repo-cache /path/to/sealos-package-repository --offline`, or an inline `distributionManifest.packageRepo` that
points at the checkout. Build artifacts are cached under `--build-cache`. `hybrid` mode prefers the remote image and
falls back to the source build when a package has no remote image. Core images whose build sources are not published
remain remote-only. `--source-root` is a compatibility base for legacy manifests with relative local paths.

`full-source` mode also builds the application ("project") images that a package's charts and manifests reference, so the
package image embeds locally built images instead of pulling them. Declare them in an optional
`packages/<name>/<version>/project.yaml` next to the `Kubefile`; the mode requires a local package repository checkout:

```yaml
images:
  - image: ghcr.io/labring/sealos-user-controller:v5.1.2-rc6
    source:
      type: git # or local, with path: instead of url/ref
      url: https://github.com/labring/sealos.git
      ref: v5.1.2-rc6 # branch, tag, or commit
      context: controllers/user
      file: Dockerfile # default Dockerfile
      build: |
        make build
        mv bin/manager bin/controller-user-$TARGETARCH
```

`image` must carry a tag or digest and match the reference the package's chart uses, unless a dynamic `tag` is declared
(see below). Each image is built for the host platform with
`sealos build -t <image> -f <context>/<file> <context>` after the optional `build` script runs in the context (`sh -c`,
with `GOOS`, `GOARCH`, `TARGETARCH`, `SEALOS_PROJECT_CONTEXT`, and `SEALOS_PACKAGE_CONTEXT` exported).
The package image is then built with `sealos build --prefer-local-images`, which saves images present in the local
containers store and pulls the rest. Build scripts run on the control machine and must find their own toolchain. See
[`docs/proposals/003-project-image-source-build.md`](docs/proposals/003-project-image-source-build.md) for details.

A project image can carry a tag derived from the source state instead of a static tag. Set `image` to the repository
without a tag or digest and `tag` to a template whose only placeholder is `{{ .Commit }}`:

```yaml
images:
  - image: ghcr.io/sealos-apps/rearguard
    tag: 0.1.0-{{ .Commit }} # or 9999-{{ .Commit }} for a live package
    source:
      type: local
      path: /root/rearguard
      context: .
```

`{{ .Commit }}` resolves to the short commit of the local git checkout, and `-dirty` is appended when the build context
has uncommitted or untracked changes; a local source that is not a git checkout cannot resolve the placeholder. For
`git` sources `ref` must be a full 40-character commit SHA, because resolving a branch would require a network call while
the build plan is constructed. The resolved tag is part of the project image reference and of the build cache key, so a
source change produces a new tag even when the image content would otherwise be reused. Before the package image is
built, the tag is injected into every chart values file under `charts/` that references the image repository
(`image.repository` + `image.tag`, or a full `image` string). This makes `sealos build` embed the dynamic tag and the
chart copied into the package image render the same tag, so `imagePullPolicy: IfNotPresent` cannot reuse a stale image.
The original values files are restored after the build. The chart must render the value, for example
`{{ .Values.image.tag | default .Chart.AppVersion }}`; a chart that ignores `image.tag` cannot use a dynamic tag.

### Agent Skill

The [`sealos-distribution-install`](skills/sealos-distribution-install/) skill teaches coding agents to run, rerun,
verify, and troubleshoot this command. It is included in the `sealos` release archives under `skills/`, or install it
directly:

```shell
npx skills add https://github.com/labring/sealos/tree/main/lifecycle/skills/sealos-distribution-install
```

## Customizing the Cluster

For cluster images not available in the Sealos ecosystem, users can easily build and customize their own cluster images.
For example:

Sealfile:

```shell
FROM kubernetes:v1.25.0
COPY flannel-chart .
COPY mysql-chart .
CMD ["helm install flannel flannel-chart", "helm install mysql mysql-chart"]
```
Build and run the Cluster Image
```shell
sealos build -t my-kubernetes:v1.25.0 .
sealos run my-kubernetes:v1.25.0 ...
```

## Frequently Asked Questions

**Is Sealos a Kubernetes installation tool?**

Installation and deployment are basic functions of Sealos, similar to the boot module in a single-node operating system.
Sealos' boot module effectively manages the lifecycle of Kubernetes in any scenario.

**What are the differences between Sealos, Rancher, and KubeSphere?**

Sealos is designed with the philosophy of "simplifying complexity, freely assembling, and simplicity as the ultimate
goal." Sealos leverages the capabilities of Kubernetes to provide users with exactly what they need in a simple way.
Users may not necessarily need Kubernetes; what they need is specific functionality.

Sealos is highly flexible and does not impose additional burdens on users. Its form depends on user requirements and the
applications being installed. The core of Sealos is distributed applications, and all applications are treated equally.
