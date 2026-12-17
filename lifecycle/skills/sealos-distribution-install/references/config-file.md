# Installation config file

两种 CLI 都通过 `--config <file>` 读取严格 YAML。未知字段会被拒绝；先确认字段名，不要凭记忆添加。

## 优先级

命令行参数 > 配置文件 > 环境变量 > 内置默认值。

配置文件中已提供的值，在交互模式下不会再次提示。非交互模式（`--interactive=false`）会校验所有必填值，缺失时直接失败。

## 通用字段

| 字段 | 类型 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `distribution` | string | `cloud-pro@v5.1.2-rc6` | distribution 引用，格式 `name@version` |
| `packageMode` | string | `remote` | `remote` / `source` / `hybrid` |
| `cluster` | string | `default` | 稳定集群名或 ID，作为 package state 的目录名 |
| `targetID` | string | 空 | 旧版本兼容的目标 ID；通常不用设置 |
| `masters` | string | 空 | master 节点，逗号分隔，可带 `:端口` |
| `nodes` | string | 空 | worker 节点，逗号分隔、CIDR 或 IP 区间，可带 `:端口`；只在首次安装时生效，集群已存在时不会再 join 新节点 |
| `user` | string | `root` | SSH 用户 |
| `sshPassword` | string | 空 | SSH 密码，敏感 |
| `sshKey` | string | `~/.ssh/id_rsa` | SSH 私钥路径 |
| `sshKeyPassphrase` | string | 空 | SSH 私钥口令，敏感 |
| `sshPort` | number | `22` | SSH 端口 |
| `registryPassword` | string | `passw0rd` | 本地 registry 密码，敏感 |
| `cloudDomain` | string | 空 | Sealos Cloud 访问域名 |
| `cloudPort` | number | `443` | Sealos Cloud HTTPS 端口 |
| `maxPods` | number | `120` | 每节点最大 Pod 数 |
| `openebsStorage` | string | 空 | OpenEBS hostpath 存储根目录（provisioner 用 `<prefix>/local`，`openebs-backup` 用 `<prefix>/backup`），必须是绝对路径；留空时 `openebs` package 使用自己的默认值 `/data/openebs`（cloud-pro 安装器留空时回退到 `/var/openebs`） |
| `openebsLvmVolumeGroup` | string | 空 | OpenEBS LVM 卷组名；设置后启用 LVM localpv 驱动（`openebs-vg-lvm` 为默认 StorageClass），留空则安装 hostpath localpv |
| `openebsLvmVolumeGroups` | string | 空 | 额外的 LVM StorageClass，格式 `class:vg,class:vg`；要求同时设置 `openebsLvmVolumeGroup`，且不能使用 `openebs-backup` / `openebs-vg-lvm` 这两个固定名称 |
| `enableOpenebsNFSCSI` | bool | `false` | 安装 OpenEBS 自带的 csi-driver-nfs（只提供驱动，不创建 StorageClass，供外部 NFS 服务器使用）；默认不安装，之前装过的 `nfs-csi` release 会被卸载 |
| `containerdStorage` | string | `/var/lib/containerd` | containerd 存储路径 |
| `podCIDR` | string | `100.64.0.0/10` | Kubernetes Pod CIDR |
| `serviceCIDR` | string | `10.96.0.0/22` | Kubernetes Service CIDR |
| `serviceNodePortRange` | string | `30000-50000` | NodePort 范围 |
| `ciliumVersion` | string | 空 | 多 Cilium package 时的版本选择 |
| `ciliumMaskSize` | string | `24` | Cilium 节点掩码长度 |
| `certPath` | string | 空 | TLS 证书 PEM 路径，必须是绝对路径 |
| `keyPath` | string | 空 | TLS 私钥 PEM 路径，必须是绝对路径 |
| `enableACME` | bool | `false` | 使用 ACME DNS 证书；不能与自定义证书同时启用 |
| `proxy` | bool | `false` | 把 `ghcr.io` 镜像改写为代理地址 |
| `dryRun` | bool | `false` | 只打印命令，不执行安装 |
| `retryFailed` | bool | `false` | 重试上一次没有跑完的 package init（`--retry-failed`）。这类 init 会在半初始化的目标上重写 systemd unit，Ubuntu 24.04 上观察到过 PID 1 crash；默认拒绝，推荐先 `sealos distribution reset` |
| `configDir` | string | `~/.sealos/cloud` | 安装日志目录 |
| `stateDir` | string | `/var/lib/sealos/package-state` | package state 根目录 |
| `waitTimeout` | duration string | `30m` | 等待集群资源的最大时间 |

inline CLI 还必须显式提供 `distribution`（或 `--distribution`）；仅提供 `distributionManifest` 时 `cfg.Distribution` 仍为空，会报 `distribution is required`。建议 `distribution` 与 manifest 的 `name@version` 保持一致。

## 仅 repo-based CLI

| 字段或参数 | 说明 |
| --- | --- |
| `sourceCache` | Git package 源码缓存目录，默认 `~/.cache/sealos/sources` |
| `--repo` | Git package 仓库地址 |
| `--repo-ref` | Git 分支或 ref |
| `--repo-cache` | 仓库缓存目录 |
| `--refresh` | 强制刷新仓库 |
| `--offline` | 只使用本地缓存 |

## 仅 inline CLI

| 字段或参数 | 说明 |
| --- | --- |
| `distributionManifest` | 内联 distribution manifest，必需 |
| `buildCache` | 源码构建缓存目录，默认 `~/.cache/sealos/build` |
| `--build-cache` | 同上，命令行形式 |
| `--source-root` | 旧 manifest 相对本地路径的兼容基目录 |

## `distributionManifest` 结构

```yaml
distributionManifest:
  name: cloud
  version: v5.1.0
  description: optional description
  packageRepo: https://github.com/example/sealos-packages.git
  packages:
    - ref: kubernetes@v1.28.15
      remote:
        image: ghcr.io/labring/sealos/kubernetes:v1.28.15
        digest: sha256:...
    - ref: cilium@v1.17.1
```

- `name`、`version` 和至少一个 `packages` 必填。distribution 的 `version` 可以是滚动标签（例如 `latest`）。
- `ref` 必须是 `name@version`，package 版本需要是合法 SemVer。
- `remote.image` 可选；remote 模式下每个 package 都必须提供。
- `remote.digest` 可选，用于固定镜像摘要。
- `packageRepo` 可选；source 或 hybrid 模式必须提供，布局为 `packages/<name>/<version>/Kubefile`。
- `name: cloud` 走完整 Sealos Cloud 安装器，要求完整的 cloud package 集合；详见 [inline-workflow.md](inline-workflow.md)。

## 完整 inline 示例

```yaml
distribution: platform@latest
cluster: platform-test
masters: 192.0.2.10:22
nodes: 192.0.2.11,192.0.2.12
cloudDomain: cloud.example.com
cloudPort: 443
user: root
sshKey: /root/.ssh/id_rsa
sshPort: 22
registryPassword: change-me
packageMode: hybrid
podCIDR: 100.64.0.0/10
serviceCIDR: 10.96.0.0/22
serviceNodePortRange: 30000-50000
waitTimeout: 45m
distributionManifest:
  name: platform
  version: latest
  packageRepo: /path/to/sealos-packages
  packages:
    - ref: kubernetes@v1.28.15
      remote:
        image: ghcr.io/labring/sealos/kubernetes:v1.28.15
    - ref: cilium@v1.17.1
    - ref: helm@v3.16.2
```

## 注意

- 配置文件可能包含 `sshPassword`、`sshKeyPassphrase`、`registryPassword` 等敏感值；不要把完整文件内容输出到报告。
- `certPath` 和 `keyPath` 必须同时提供，且必须是绝对路径。
- `enableACME` 与自定义证书互斥。
- `cluster` 只能是单段目录名，不能包含 `/`、`.` 或 `..`。
- OpenEBS LVM：VG 名可用字母、数字、`.`、`_`、`-`、`+`，必须以字母或数字开头；`openebsLvmVolumeGroups` 里的 StorageClass 名必须是合法的小写 DNS 标签，且不能重复。对应的 CLI 参数是 `--openebs-lvm-vg` 和 `--openebs-lvm-volume-groups`，环境变量是 `SEALOS_V2_OPENEBS_LVM_VG` / `SEALOS_V2_OPENEBS_LVM_VGS`。该入口只把参数传给 `openebs` package，卷组需要事先在节点上创建好。
- OpenEBS hostpath 存储目录：`openebsStorage`（`--openebs-storage` / `SEALOS_V2_OPENEBS_STORAGE`）设置后会传给 package；路径只能是绝对路径，由字母、数字、`.`、`_`、`-`、`/` 组成。NFS CSI 驱动默认不安装，需要时设置 `enableOpenebsNFSCSI: true`（`--openebs-nfs-csi` / `SEALOS_V2_OPENEBS_NFS_CSI`）。
- 修改配置后先 `--dry-run`，确认解析结果再执行。
