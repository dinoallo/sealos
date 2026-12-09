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

5. 检查 SSH 连通性：

   ```bash
   ssh -o BatchMode=yes -i <key> -p <port> <user>@<master> true
   ```

## 常见错误

| 错误 | 原因 | 处理 |
| --- | --- | --- |
| `distribution is required` | 没有提供 distribution 或配置文件 | 传 `--distribution <ref>` 或在配置里写 `distribution` |
| `distribution manifest could not be resolved; define packages inline in the config file` | inline CLI 没有 `--config`，或配置缺少 `distributionManifest` | 添加内联 manifest，或改用 repo-based CLI |
| `masters are required` | 非交互模式缺少 master | 传 `--masters` 或配置 `masters` |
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
| `package state not found` | 状态目录或 cluster 名不匹配 | 检查 `--cluster`、`--state-dir`、`--target-id` |
| `remote Kubernetes state ... is incomplete; clean the target before retrying` | 目标机残留不完整的 Kubernetes 状态 | 停止并报告；不要自动清理或 reset，除非用户明确要求 |
| `wait ... timeout` / `context deadline exceeded` | 集群资源未在 `waitTimeout` 内就绪 | 检查节点、Pod、网络和日志；必要时增大 `--wait-timeout` 后重试 |
| SSH 连接失败 | 用户、私钥、端口或目标地址不对 | 用 `ssh -o BatchMode=yes ... true` 验证；不要在报告里打印私钥内容 |

## 安全注意事项

- 不要用 `sealos distribution reset` 或 `sealos reset` 来“修复”安装失败；先收集日志并报告。
- 不要使用 `--force` 跳过 reset 确认。
- 不要自动删除 Pod、Node、Clusterfile 或 package state。
- 不要输出 SSH 密码、私钥口令、registry 密码、JWT、token 或完整 kubeconfig。
- 安装失败后如果需要重试，先确认目标机状态；`prepareClusterBootstrap` 会在检测到不完整状态时拒绝继续。
