# Repo-based distribution workflow

当 `sealos distribution --help` 包含 `list`、`show`、`validate`，或 install 支持 `--repo`、`--repo-ref`、`--repo-cache`、`--refresh`、`--offline` 时，使用本工作流。这也是 `lifecycle/README.md` 当前描述的稳定 CLI 形态。

## 命令

```bash
sealos repo status
sealos repo sync
sealos distribution list
sealos distribution show cloud-pro@v5.1.2-rc6
sealos distribution validate cloud-pro@v5.1.2-rc6
sealos distribution install cloud-pro@v5.1.2-rc6 \
  --masters 192.0.2.10:22 \
  --cloud-domain 192.0.2.10.nip.io \
  --interactive=false
```

- `repo status` 查看缓存状态；缓存不可用或过期时执行 `repo sync`。如果 `repo sync` 失败，停止并报告网络或仓库错误；不要自动切换到未知仓库。
- `--refresh` 强制刷新仓库；`--offline` 只使用本地缓存，不访问网络。
- `--repo`、`--repo-ref`、`--repo-cache` 覆盖仓库地址、分支和缓存目录。
- `distribution show` 和 `distribution validate` 用于安装前确认 manifest 可解析。
- `distribution install` 的位置参数或 `--distribution` 指定 `name@version`；`--validate` 只校验配置和 manifest，`--dry-run` 打印解析顺序和命令。
- `cloudDomain` 只对 `cloud` distribution 必填；platform distribution 可以省略。
- `distribution export <ref> --output bundle.tar` 导出离线包，`distribution install --bundle bundle.tar` 从包安装；`--prefetch` 会把镜像一并保存。
- `distribution preflight <ref>` 检查配置、manifest 解析、SSH、磁盘、端口、containerd 和 registry。

## 配置文件

参数较多时，把安装参数写入严格 YAML，通过 `--config` 传入。该 CLI 的配置文件不包含 `distributionManifest`，manifest 来自仓库：

```yaml
distribution: cloud-pro@v5.1.2-rc6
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
serviceNodePortRange: 30000-50000
ciliumVersion: v1.16.9
```

命令行参数优先于配置文件；配置文件优先于 `SEALOS_V2_*` 环境变量；环境变量优先于内置默认值。未知字段会被拒绝。

## Package mode

- `remote`（默认）：每个 package 使用 manifest 中的远程镜像。需要仓库提供可用的远程镜像。
- `source`：从 package 仓库的源码构建。需要 `--source-root` 或仓库中的 source 元数据，以及 `--build-cache`。
- `hybrid`：优先使用远程镜像，缺少远程镜像时回退到源码构建。
- `--proxy` 会把 `ghcr.io` 镜像改写为代理地址。
- 当 distribution 中有多个 Cilium 版本时，默认选择 manifest 中的第一个 Cilium package；用 `--cilium-version` 覆盖。

## 状态与后续操作

- `sealos distribution status --cluster <cluster>` 查看已记录的 package 状态。
- `sealos distribution diff <ref> --cluster <cluster>` 比较目标版本与当前状态。
- `sealos distribution update <ref> --cluster <cluster>` 应用更新；只在用户明确要求时执行。
- `sealos distribution adopt <ref> --cluster <cluster> --masters ...` 把已有集群纳入 package state 管理。
- `sealos distribution reset --cluster <cluster>` 是破坏性操作，会删除 distribution 运行时和状态；除非用户明确要求，否则不要执行。

## 验证

```bash
sealos distribution status --cluster default
kubectl get nodes -o wide
kubectl get pods -A
curl -k -I --connect-timeout 10 --max-time 20 https://<cloudDomain>:<cloudPort>
```

安装日志默认在 `~/.sealos/cloud/install.log`。报告中不要输出 SSH 密码、registry 密码或 token。
