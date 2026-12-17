---
name: sealos-distribution-install
description: "使用 sealos distribution install 安装、重跑、验收或排障 Sealos Cloud distribution。覆盖 repo-based 与内联 distributionManifest 两种 CLI 形态、严格 YAML 配置、package mode、状态检查和验证；不用于普通 sealos run 集群镜像，也不在未明确要求时执行 reset。"
---

# Sealos Distribution Install

当用户要求通过 `sealos distribution install` 安装、重跑、验收或排查 Sealos Cloud distribution 时，使用本 skill。

## 先判断 CLI 形态

不同版本的 `sealos` 命令行能力不同。开始前先执行：

```bash
sealos distribution --help
sealos distribution install --help
```

- 如果存在 `distribution list` / `distribution show` 子命令、顶层 `sealos repo` 命令，或 install 支持 `--repo` / `--repo-cache` / `--offline` / `--refresh`：使用 repo-based CLI，按 [references/repo-workflow.md](references/repo-workflow.md) 操作。
- 如果没有上述子命令，但 install 支持 `--config`：使用内联 manifest CLI，按 [references/inline-workflow.md](references/inline-workflow.md) 操作。如果 CLI 没有仓库子命令且要求内联 manifest，就属于这一种。
- 两者都不匹配时停止，报告 `sealos` 路径和版本，不要猜测参数。

无论哪种形态，都按需读取 [references/config-file.md](references/config-file.md) 和 [references/troubleshooting.md](references/troubleshooting.md)。

## 必填输入

只询问缺失的值，不要重复询问用户已经给出的值：

| 输入 | 说明 | 默认值 |
| --- | --- | --- |
| masters | master 节点，逗号分隔，可带 `:端口` | 无，必填 |
| cloudDomain | Sealos Cloud 访问域名；platform distribution 可省略 | 无，`cloud` 必填 |
| SSH 用户 | 连接目标主机 | `root` |
| SSH 私钥 | 私钥路径 | `~/.ssh/id_rsa` |
| SSH 端口 | SSH 端口 | `22` |
| cluster | 稳定集群名或 ID，用于 package state | `default` |
| package mode | `remote` / `source` / `hybrid` | `remote` |
| distribution | `name@version`，或配置文件中的 `distributionManifest` | repo-based 默认 `cloud-pro@v5.1.2-rc6`；inline 必须在配置里给出 |

可选：worker 节点、SSH 密码或私钥口令、registry 密码、TLS 证书、Pod/Service CIDR、NodePort 范围、Cilium 版本等。只有用户明确要求覆盖时才改默认值。

## 硬边界

- 在用户明确提供或确认的目标主机上执行安装；不要根据记忆猜测 IP。
- 永远不要执行 `sealos distribution reset` 或 `sealos reset`，除非用户明确要求 reset；reset 会删除集群，属于破坏性操作。
- 不要使用 `--force` 跳过 reset 确认。
- 不要在报告或日志中明文输出 SSH 密码、私钥口令、registry 密码、JWT 或 token；用 `<redacted>` 代替。
- 测试或重复安装时使用独立的 `--cluster` 和 `--state-dir`，不要覆盖已有集群状态。
- 配置文件是严格 YAML：未知字段会被拒绝；先 `--dry-run` 验证，再真正执行。
- 不要修改用户已有的配置文件；需要时创建新的临时配置文件并说明路径。

## 执行流程

1. **检测 CLI**：按上面的规则选择 repo-based 或 inline 工作流。
2. **检查现状**：先执行 `sealos distribution status --cluster <cluster>`；如果已有状态，报告并确认是否继续，不要直接覆盖。repo-based 还可以执行 `sealos repo status` 或 `sealos distribution list`。
3. **准备配置**：
   - repo-based：优先用 `--distribution <ref> --masters ...`；`cloud` distribution 再加 `--cloud-domain ...`；参数多时写严格 YAML 配置文件，通过 `--config` 传入。
   - inline：必须准备包含 `distributionManifest` 的配置文件；仅传 `--distribution` 会报 `distribution manifest could not be resolved; define packages inline in the config file`。
4. **预检**：确认 `sealos` 可执行、每一台 master 和 worker 的 SSH 都可达（例如对每个节点执行 `ssh -o BatchMode=yes -i <key> -p <port> <user>@<node> true`，或运行 `sealos distribution preflight`）、目标端口和域名可达。任何一台 SSH 不通时停止并报告，不要继续安装。
5. **dry-run**：执行 `sealos distribution install ... --interactive=false --dry-run`。检查解析出的镜像、package 顺序和命令；dry-run 不写 package state。
6. **安装**：去掉 `--dry-run` 执行。保持 `--interactive=false` 以避免卡在提示；只有用户明确要求交互式安装时，才使用默认交互模式。
7. **验证**：
   - `sealos distribution status --cluster <cluster>` 应显示 `installed` 的 package 状态。
   - `kubectl get nodes -o wide`，确认节点 `Ready`。
   - `kubectl get pods -A` 检查非 Running、非 Succeeded 的 Pod；只报告，不要擅自删除。
   - 访问 `https://<cloudDomain>:<cloudPort>`，例如 `curl -k -I --connect-timeout 10 --max-time 20 <uri>`；2xx/3xx/401/403 视为可达。
   - 查看安装日志：`~/.sealos/cloud/install.log`，或 `--config-dir` 指定目录下的 `install.log`。
8. **报告**：用简洁表格给出输入、CLI 形态、配置文件、package mode、安装结果、状态检查、节点和 Pod、Cloud URI 以及遗留问题。敏感值必须脱敏。

## 常见错误

- `masters are required` / `cloud domain is required`：非交互模式缺少必填值；补 `--masters`，`cloud` distribution 还要补 `--cloud-domain` 或配置文件字段。
- `distribution manifest could not be resolved; define packages inline in the config file`：inline CLI 没有 `--config`，或配置里没有 `distributionManifest`。
- `package <ref>: remote mode requires a remote image in the distribution`：remote 模式下该 package 缺少 `remote.image`；补上或改用 `source` / `hybrid`。
- `package ... build context not found` / `Kubefile not found`：source 或 hybrid 的 `packageRepo` 路径，或 `packages/<name>/<version>/Kubefile` 布局不对。
- `unknown field`：配置文件字段拼写错误；该 CLI 使用严格 YAML。
- `distribution ... missing package`：`cloud` distribution 需要完整 package 集合；对照 inline 参考中的清单。
- `package state not found`：检查 `--cluster` / `--state-dir` / `--target-id` 是否与安装时一致；旧版本状态目录可能不同。旧版本 `sealos` 安装失败时不会写 package state，这类目标只能手工清理后重装。
- `package <ref> did not complete its previous init`：上一次安装中该 package 的 init 没有跑完（`sealos distribution status` 可看到 `failed` / `installing` 和错误）。默认做法是 `sealos distribution reset`（失败后 state 已记录，reset 可用）再重装；只有用户明确接受重跑 init 的风险时才加 `--retry-failed`。
- `Kubernetes control plane files exist ... kubeadm init cannot be resumed`：master 上有控制面文件但 API 不可达，本地 Clusterfile 停在 `ClusterFailed`。不能 resume，执行 `sealos distribution reset` 后重装。
- 安装失败后直接重跑 `sealos distribution install` 是安全的：已完成的 package 会按 package state 跳过（包括 containerd / registry 等 init），只继续未完成的部分。

更多错误见 [references/troubleshooting.md](references/troubleshooting.md)。

## 参考文件

- [references/repo-workflow.md](references/repo-workflow.md)：repo-based CLI 的完整流程，包括 `repo sync`、`distribution list/show/validate`、`--repo` 和 `--offline`。
- [references/inline-workflow.md](references/inline-workflow.md)：内联 `distributionManifest` 的完整流程和 cloud package 清单。
- [references/config-file.md](references/config-file.md)：严格 YAML 字段、默认值、优先级和示例。
- [references/troubleshooting.md](references/troubleshooting.md)：错误信息、排查顺序和安全注意事项。
