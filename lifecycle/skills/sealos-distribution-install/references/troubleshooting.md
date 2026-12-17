# Troubleshooting

## 排查顺序

1. 确认 CLI 形态和路径：

   ```bash
   command -v sealos
   sealos distribution --help
   sealos distribution install --help
   ```

2. 查看安装日志：

   ```bash
   tail -n 200 ~/.sealos/cloud/install.log
   ```

   如果指定了 `--config-dir`，日志在 `<config-dir>/install.log`。

3. 查看已记录状态：

   ```bash
   sealos distribution status --cluster <cluster>
   ```

4. 检查集群：

   ```bash
   kubectl get nodes -o wide
   kubectl get pods -A
   ```

5. 检查 SSH 连通性，每一台 master 和 worker 都要执行（`sealos distribution preflight` 也会逐台检查 SSH 和磁盘）：

   ```bash
   ssh -o BatchMode=yes -i <key> -p <port> <user>@<node> true
   ```

## 常见错误

| 错误 | 原因 | 处理 |
| --- | --- | --- |
| `distribution is required` | 没有提供 distribution 或配置文件 | 传 `--distribution <ref>` 或在配置里写 `distribution` |
| `distribution manifest could not be resolved; define packages inline in the config file` | inline CLI 没有 `--config`，或配置缺少 `distributionManifest` | 添加内联 manifest，或改用 repo-based CLI |
| `masters are required` | 非交互模式缺少 master | 传 `--masters` 或配置 `masters` |
| `invalid nodes: ...` / `invalid masters: ...` | 节点列表不是 IP、CIDR 或 IP 区间，或 `:端口` 非法 | 按 `sealos run` 接受的格式修正：逗号列表、CIDR、`a-b` 区间，可带 `:端口` |
| `node <ip> is also listed as a master` | 同一台机器同时出现在 `masters` 和 `nodes` | 从 `nodes` 里删掉这台机器 |
| `cloud domain is required` | 非交互模式缺少域名 | 传 `--cloud-domain` 或配置 `cloudDomain` |
| `ssh port must be greater than zero` | `sshPort` 为 0 | 设置为 `22` 或实际端口 |
| `cloud port must be greater than zero` | `cloudPort` 为 0 | 设置为 `443` 或实际端口 |
| `registry password is required` | registry 密码为空 | 设置 `registryPassword`；默认值是 `passw0rd`，但不要打印 |
| `unsupported package mode` | `packageMode` 不是 `remote` / `source` / `hybrid` | 修正配置 |
| `package <ref>: remote mode requires a remote image in the distribution` | remote 模式下该 package 没有 `remote.image` | 补 `remote.image`，或改用 `source` / `hybrid` |
| `load package <ref> metadata` | source 或 hybrid 无法从 `packageRepo` 读取 package 元数据 | 检查 `packageRepo` 路径/URL 和 `packages/<name>/<version>.yaml` |
| `package <ref> build context not found` / `Kubefile not found` | source 或 hybrid 的构建上下文缺失 | 检查 `packages/<name>/<version>/Kubefile` |
| `distribution <ref> is missing package` | `cloud` distribution 缺少必需 package | 按 inline-workflow 的清单补齐 |
| `distribution is missing Cloud package` | 非 cloud distribution 包含 desktop frontend 但缺少附加 cloud package | 补 `sealos-cloud-admission-webhook`、`sealos-cloud-node-controller`、`sealos-cloud-vlogs-service` |
| `distribution contains duplicate package name` | 同一个 package name 出现多次 | 删除重复项；同名不同版本也不能同时存在 |
| `unknown field` | 配置文件字段拼写错误 | 对照 config-file.md 修正；严格 YAML 不会忽略未知字段 |
| `package state not found` | 状态目录或 cluster 名不匹配；或目标是被旧版本 `sealos` 安装失败的（旧版本只在成功后记录 state） | 检查 `--cluster`、`--state-dir`、`--target-id`；旧版本遗留的半成品只能手工清理 |
| `package <ref> did not complete its previous init` | 上一次安装中该 package 的 init 没有跑完，默认不允许在半初始化的目标上重跑 init | 推荐 `sealos distribution reset` 后重装；用户明确接受风险时才加 `--retry-failed` |
| `Kubernetes control plane files exist ... kubeadm init cannot be resumed` | master 上有控制面文件但 API 不可达，本地 Clusterfile 是 `ClusterFailed` | 不能 resume；`sealos distribution reset` 后重装 |
| `remote Kubernetes state ... is incomplete; run sealos distribution reset before retrying` | 目标机残留不完整的 Kubernetes 状态 | 停止并报告；只有用户明确要求时才执行 reset |
| `manifest unknown` / `not found`（拉取 package 镜像） | distribution 里引用的 tag 没有发布，例如只发布了 `<version>-amd64`，没有多架构的 `<version>` manifest list | 在 package 仓库补发 manifest list，或把 `remote.image` 指向已发布的 tag |
| worker 上 `kube-sealos-lvscare` 一直 `ImagePullBackOff` | kubernetes package 没有随 `/registry` 附带 `sealos/lvscare` 镜像，worker 的 API Server VIP 依赖这个静态 Pod | 在 kubernetes package 的 `registry/docker` 里附带 lvscare 镜像；补齐前节点重启后 worker 会 NotReady |
| `distribution reset` 报 `cleanup package cilium@<version>: ... exit status 1` | cilium agent 在每台节点把 cgroup2 bind mount 到 `/run/cilium/cgroupv2`，cilium package 的 cleanup hook 直接 `rm -rf /var/run/cilium`，遍历进 cgroup2 伪文件系统后 `Operation not permitted` 退出；hook 在这一行中断，后面的 CNI 配置和 helm 清理也不会执行 | hook 自身的输出会随错误一起打印；在每台 master/worker 上执行 `umount /run/cilium/cgroupv2`，再重新执行 `sealos distribution reset`，已完成的 package 会跳过、只续做未完成的。根治需要在 cilium package 的 cleanup hook 里先 umount |
| `wait ... timeout` / `context deadline exceeded` | 集群资源未在 `waitTimeout` 内就绪 | 检查节点、Pod、网络和日志；必要时增大 `--wait-timeout` 后重试 |
| SSH 连接失败 | 用户、私钥、端口或目标地址不对 | 用 `ssh -o BatchMode=yes ... true` 验证；不要在报告里打印私钥内容 |

## 安全注意事项

- 不要擅自用 `sealos distribution reset` 或 `sealos reset` 来“修复”安装失败；先收集日志并报告，reset 需要用户明确要求。
- 不要使用 `--force` 跳过 reset 确认，也不要在没有用户明确同意时使用 `--retry-failed`。
- 不要自动删除 Pod、Node、Clusterfile 或 package state。
- 不要输出 SSH 密码、私钥口令、registry 密码、JWT、token 或完整 kubeconfig。
- 安装失败后重跑 `sealos distribution install` 会按 package state 跳过已完成的 package；先执行 `sealos distribution status --cluster <cluster>` 看哪个 package 是 `failed` / `installing`，再决定重跑还是 reset。`prepareClusterBootstrap` 会在控制面不可 resume 时拒绝继续。
