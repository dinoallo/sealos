# Inline distributionManifest workflow

当 `sealos distribution --help` 只有 `install` / `status` / `reset`，且 install 支持 `--config` 但没有 `--repo` / `--offline` 时，使用本工作流。当前仓库的 `distribution install` 同时支持 repo-based 和内联 manifest；需要固定 manifest、或使用旧版 CLI 时，使用本工作流。

## 关键规则

`--distribution` 本身不能解析 manifest。必须通过 `--config` 提供包含 `distributionManifest` 的严格 YAML；否则会报：

```text
distribution manifest could not be resolved; define packages inline in the config file
```

## 最小配置示例

```yaml
distribution: platform@latest
cluster: default
masters: 192.0.2.10:22
nodes: ""
cloudDomain: 192.0.2.10.nip.io
cloudPort: 443
user: root
sshKey: /root/.ssh/id_rsa
sshPort: 22
registryPassword: passw0rd
packageMode: remote
distributionManifest:
  name: platform
  version: latest
  packages:
    - ref: kubernetes@v1.28.15
      remote:
        image: ghcr.io/labring/sealos/kubernetes:v1.28.15
    - ref: helm@v3.16.2
      remote:
        image: ghcr.io/labring/sealos/helm:v3.16.2
      dependsOn: []
    - ref: cilium@v1.17.1
      remote:
        image: ghcr.io/labring/sealos/cilium:v1.17.1
      dependsOn:
        - slot: kubernetes
          version: ">=v1.28 <v2"
        - slot: helm
          version: ">=v3.16 <v4"
```

如果 package repository 提供 `distributions/<name>/<version>.yaml`，可以把它作为 `distributionManifest` 的内容来源；不要凭记忆拼凑 `cloud` 的 31 个 package。

执行：

```bash
sealos distribution install --config install.yaml --interactive=false --dry-run
sealos distribution install --config install.yaml --interactive=false
```

## Package mode

- `remote`：manifest 中的每个 package 都必须有 `remote.image`；可选 `remote.digest` 固定摘要。
- `source`：每个 package 都从 `packageRepo` 构建。`packageRepo` 可以是 Git URL 或本地路径，布局必须是 `packages/<name>/<version>/Kubefile`。
- `hybrid`：优先使用 `remote.image`，没有远程镜像时回退到 `packageRepo` 源码构建。核心镜像即使没有公开源码也可以保持 remote-only。
- `packageRepo` 在 remote 模式下可选；提供时会读取 `dependsOn` 元数据，读取失败不会阻断 remote 安装。
- `--build-cache` 缓存源码构建产物，默认 `~/.cache/sealos/build`。
- `--source-root` 只用于兼容旧 manifest 的相对本地路径。

## `name: cloud` 的特殊行为

`distributionManifest.name` 等于 `cloud` 时，安装器走完整的 Sealos Cloud 安装流程，要求 manifest 包含以下 31 个 package：

```text
kubernetes
cilium
cert-manager
helm
openebs
higress
kubeblocks
cockroach
metrics-server
victoria-metrics-k8s-stack
sealos-cloud
sealos-finish
sealos-certs
sealos-cloud-desktop-frontend
sealos-cloud-user-controller
sealos-cloud-terminal-controller
sealos-cloud-app-controller
sealos-cloud-resources-controller
sealos-cloud-account-controller
sealos-cloud-account-service
sealos-cloud-license-controller
sealos-cloud-job-init-controller
sealos-cloud-job-heartbeat-controller
sealos-cloud-applaunchpad-frontend
sealos-cloud-terminal-frontend
sealos-cloud-dbprovider-frontend
sealos-cloud-costcenter-frontend
sealos-cloud-template-frontend
sealos-cloud-license-frontend
sealos-cloud-database-service
sealos-cloud-launchpad-service
```

如果 `name` 不是 `cloud`，安装器走通用 distribution bootstrap：至少需要 `kubernetes` 和 `cilium`。顺序是先在所有节点安装 `kubernetes` 及其依赖（containerd、registry 等），再在 master 上安装 `cilium` 的前置 package，然后运行 `cilium`；其余 package 按解析顺序执行 `sealos run`。提供 Helm CLI 的 `helm` package 会始终先于 `cilium` 安装（`cilium` 的 init hook 依赖它）；`cilium` 依赖的其它 package 必须写进 `dependsOn`，否则 `cilium` 会先于它运行。如果非 `cloud` distribution 包含 `sealos-cloud-desktop-frontend`，还会额外要求 `sealos-cloud-admission-webhook`、`sealos-cloud-node-controller` 和 `sealos-cloud-vlogs-service`。

## 状态与验证

```bash
sealos distribution status --cluster default
kubectl get nodes -o wide
kubectl get pods -A
curl -k -I --connect-timeout 10 --max-time 20 https://<cloudDomain>:<cloudPort>
```

- `--dry-run` 仍会解析和校验 manifest，但不会写 package state。
- 安装日志默认在 `~/.sealos/cloud/install.log`。
- `sealos distribution reset --cluster <cluster>` 是破坏性操作；除非用户明确要求，否则不要执行。
- 内联 manifest 形态没有 `list` / `show` / `update` / `adopt` 子命令；不要调用它们。
