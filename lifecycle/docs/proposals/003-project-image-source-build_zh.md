# 项目镜像源码构建

## 概述

新增 `full-source` package 模式：在构建 package（集群）镜像之外，还从源码构建 package 的
chart/manifest 所引用的应用镜像。现有的 `remote`、`source`、`hybrid` 行为保持不变。

## 背景

`sealos distribution install --package-mode source` 会从
`packages/<name>/<version>/Kubefile` 构建集群镜像，但不会构建 package 的 Helm chart 所引用的
应用镜像。`sealos build` 会扫描构建上下文（`charts/`、`manifests/`、`images/shim/`），在 OCI
构建开始前把这些镜像从远端 registry 拉进 `registry/`。例如 `user-controller` package 的
chart `values.yaml` 引用了 `ghcr.io/labring/sealos-user-controller:v5.1.2-rc6`，source 模式下
这个镜像仍然是从 GHCR 拉取的。

上游发布流水线是分两个阶段构建的：

1. `image-build` 编译组件，并用 `controllers/<module>/Dockerfile` 构建应用镜像。
2. `cluster-image-build` 把 chart/manifest 里的镜像引用改写成刚构建的应用镜像，再用
   `controllers/<module>/deploy/Kubefile` 构建集群镜像。

当前 source 模式只对应第二阶段。应用镜像已发布时这足够了，但离线安装、本地开发、从源码
重建 release 时不够。

`sagax` package 通过在 Kubefile 构建里编译二进制、并把镜像直接写进集群镜像的 registry 布局
来绕开这个问题。这对单个自包含的 package 可行，但无法泛化到“应用镜像由独立 Dockerfile
构建、再被 vendored chart 引用”的组件。

## 目标

- 在 distribution install 过程中从源码构建应用（项目）镜像。
- 把本地构建出的项目镜像嵌入 package 镜像，不需要推送到 registry。
- 保持 `remote`、`source`、`hybrid` 行为不变。
- 保持 package 元数据（`packages/<name>/<version>.yaml`）只包含 name、version、dependsOn。
- 构建计划按 artifact 显式表达、可缓存。
- 无法从源码构建时给出可操作的错误。

## 非目标

- 向 registry 推送镜像。
- 从源码构建 `sealos` CLI 二进制。
- 第一版不支持多架构项目镜像（先只构建宿主机平台，见“多架构”）。
- 改变 package 镜像的构建语义或 Kubefile 格式。

## 设计

### 1. 模式语义

给 `distribution.ResolveMode` 增加一个值：

| 模式 | Package 镜像 | 项目镜像 |
| --- | --- | --- |
| `remote`（默认） | distribution manifest 里的 `remote.image` | 从各自 registry 拉取 |
| `source` | 从 `packages/<name>/<version>/Kubefile` 构建 | 从各自 registry 拉取 |
| `full-source`（新增） | 从 `packages/<name>/<version>/Kubefile` 构建 | 从 `packages/<name>/<version>/project.yaml` 构建 |
| `hybrid` | 有 `remote.image` 则用远端，否则源码构建 | 从各自 registry 拉取 |

这些模式是一个阶梯，而不是两个独立的开关。“项目镜像从源码构建”蕴含“package 镜像从源码
构建”，因为本地构建出的项目镜像只能被本地构建出的 package 镜像消费。因此
`project=source + package=remote` 这个组合不可表达，从源头避免了非法状态。

`hybrid` 保持现有含义：优先使用远端 package 镜像，当 distribution 条目没有 `remote.image`
时回退到源码构建。`hybrid` 下项目镜像仍然从各自 registry 拉取，和 `source` 一样。只有
`full-source` 会从源码构建项目镜像。

### 2. 项目镜像声明

在 package 构建上下文里新增可选的 `project.yaml`：

```text
packages/<name>/<version>/
  Kubefile          # package 镜像构建（不变）
  project.yaml      # 项目镜像构建（新增，可选）
```

`user-controller` 的示例：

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

Schema：

- `images`（必填，非空）：要构建的项目镜像。常见情况是一个条目；用列表允许一个 package
  产出多个镜像。
  - `image`（必填）：package 的 chart/manifest 期望的精确引用。除非设置了 `tag`，否则必须
    带 tag 或 digest。`sealos build` 会把本地构建出的镜像按这个引用嵌入；引用不匹配会导致
    package 镜像仍然去拉远端镜像。
  - `tag`（可选）：从源码状态解析出的 tag 模板，唯一支持的占位符是 `{{ .Commit }}`。
    `local` 源使用 checkout 的短 git commit，构建上下文有未提交或未跟踪的改动时追加
    `-dirty`；`git` 源的 `ref` 必须是完整的 40 位 commit SHA，因为在构建计划阶段解析分支
    需要网络调用。设置 `tag` 时，`image` 必须是不带 tag 或 digest 的仓库名。
  - `source`（必填）：
    - `type`：`git` 或 `local`。
    - `url`、`ref`：`git` 必填。`ref` 可以是分支、tag 或 commit。
    - `path`：`local` 必填。绝对路径按原样使用；相对路径在设置了 `--source-root` 时相对
      它解析，否则相对 package 仓库根目录解析。
    - `context`（必填）：相对源码根目录的构建上下文，不能逃出源码根目录。
    - `file`（可选，默认 `Dockerfile`）：相对 context 的 Dockerfile 或 Containerfile。
    - `build`（可选）：在 `sealos build` 之前、在 context 内执行的 shell 脚本。用 `sh -c`
      执行，所以 `export`、`cd`、函数和 `set -e` 都按正常脚本语义工作。会导出 `GOOS`、
      `GOARCH`、`TARGETARCH`、`SEALOS_PROJECT_CONTEXT`、`SEALOS_PACKAGE_CONTEXT`，可以直接用
      `$TARGETARCH`。这是宿主机脚本，不是 Dockerfile 的 `RUN`；当 Dockerfile 需要预先构建的
      产物时才需要它（例如 `controllers/user/Dockerfile` 复制
      `bin/controller-user-$TARGETARCH`，但仓库不提交这个二进制）。短构建用内联多行字符串，
      长构建指向 package 构建上下文里的脚本：`build: $SEALOS_PACKAGE_CONTEXT/build.sh`。
      自包含的多阶段 Dockerfile 可以省略 `build`。项目构建脚本在控制机上运行，需要自行具备
      工具链（Go、make 等）；installer 不提供。
  - `platforms`（可选，后续）：目标平台。第一版按宿主机平台构建。

校验规则：

- `image` 必须能解析为规范化的镜像引用，并带 tag 或 digest；设置 `tag` 时则必须是不带
  tag 或 digest 的仓库名。
- `tag` 只能使用 `{{ .Commit }}` 占位符，且解析结果必须是合法的镜像 tag。
- `git` 源使用 `tag` 时，`ref` 必须是完整的 40 位 commit SHA。
- `source.type` 必须是 `git` 或 `local`；`git` 要求 `url` 和 `ref`；`local` 要求 `path`。
- `context` 必须是相对路径，且不含 `..` 组件。
- 源码物化后，`file` 必须存在于 context 中。
- `build` 存在时必须是非空字符串。
- 每个 `image` 都应该被 package 构建上下文（`charts/`、`manifests/`、`images/shim/`）引用。
    未被引用的声明会给出警告，因为这通常意味着拼写错误或 chart 里的 tag 过期；严格模式可以
    把它升级为错误。

### 3. 构建计划与执行

`distribution.BuildPlan` 增加显式的项目镜像阶段：

```go
type BuildCommand struct {
    Name           string
    Args           []string
    Dir            string
    CacheKey       string        // 构建缓存键的稳定部分（见"缓存"）
    CacheKeyInputs CacheKeyInputs // 构建执行时再做 hash 的目录和文件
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

`Commands` 仍然是现有执行路径消费的、按顺序展开的命令列表；`ProjectImages` 承载每个镜像的
元数据，用于缓存和报告。`CleanupDir` 改成 `CleanupDirs`，因为一个计划可能拥有多个源码
checkout；`runBuildPlan` 会删除每一个条目，并被 `installBootstrap`、
`resolveImagesWithPackages` 和 `InstallIncrementalPackage` 共用。

`ResolvePackages` 按依赖顺序为每个 package 生成：

1. 物化项目源码（`git` 做 clone/checkout，`local` 解析路径）。
2. 对每个声明的项目镜像，先执行 `build` 脚本，然后执行：

   ```text
   sealos build -t <project-image> -f <context>/<file> <context>
   ```

3. 构建 package 镜像：

   ```text
   sealos build -t sealos-pkg/<name>:<version> --prefer-local-images -f <ctx>/Kubefile <ctx>
   ```

package 构建命令只在 `full-source` 模式下传 `--prefer-local-images`。在 `remote`、`source`、
`hybrid` 下命令保持不变。

第一版按 package 各自物化源码；跨 package 共享同一 URL+ref 的 checkout 作为后续工作
（见第二阶段）。`git` 源码先用 `--depth 1 --no-checkout` clone 默认分支，再执行
`git fetch --depth 1 origin <ref>`，最后 checkout `FETCH_HEAD`。显式 fetch 对分支、tag 和
commit SHA 一视同仁，因此计划不需要知道 ref 的类型。

项目镜像声明在构建计划时就已读取，所以 `full-source` 要求本地 package 仓库 checkout；如果
是 git URL，会在任何命令执行前报错并给出这个提示。

`installBootstrap` 和 `resolveImagesWithPackages` 通过 `runBuildPlan` 执行
`plan.Commands`：先打印计划包含的项目镜像，非构建命令直接执行，每个 `sealos build` 都走
构建缓存。`InstallIncrementalPackage` 使用同一条路径，因此也能受益于缓存。

### 4. 本地镜像注入

`sealos build` 会在 OCI 构建前拉取构建上下文引用的镜像。第 2 步构建出的项目镜像只存在于
本地 containers store，因此第 3 步的 package 构建仍会尝试拉取远端镜像并失败（或者悄悄用
了过期的远端镜像）。

给 `sealos build` 增加一个 flag：

```text
--prefer-local-images   镜像在本地 containers store 存在时从本地保存；其余照常拉取
```

设置后，`runSaveImages` 会拆分镜像列表：

- 本地 containers store 中存在的镜像，从 `containers-storage:<image>` 保存。
- 其余镜像照常从各自 registry 拉取。

现有的 `sync.ImageNameToReference` 已经支持 `containers-storage` transport，而
`RegistryToImage` 在计算目标仓库时会去掉 registry 域名，所以保存后的布局仍然是
`registry/docker/<去掉域名的 repo>/...`。这正是 `package-init.sh` seed 到 `sealos.hub` 的
布局，也是 image-cri-shim 期望的布局，因此安装时不需要改动。

实现说明：

- `runSaveImages` 目前在 `buildCmd` 里先于 `getStore(c)` 执行。必须先打开 store，
  `containers-storage` transport 才能解析引用。把 `getStore(c)` 移到 `runSaveImages` 之前，
  或在 saver 里初始化 store。
- 本地查找使用 `containers-storage:<image>` 和 `NewImageSource`；出错表示本地不存在该镜像，
  走正常的远端拉取。
- flag 默认 false，因此现有调用方的 `sealos build` 行为不变。

考虑过的替代方案：把项目镜像保存为 `images/skopeo/<name>.tar`，在
`images/skopeo/tar.txt` 里加 `oci-archive:<tar>@<去掉域名的 repo>`，并把镜像加到
`.sealignore`。这复用了现有机制，但需要先 staging 一份 package 构建上下文，避免修改
package 仓库的 checkout。`--prefer-local-images` 更简单，且保持构建上下文只读。

### 4b. 动态 tag 注入 chart

动态 tag 只有在部署的 chart 也引用它时才有意义。package 构建会扫描 `charts/` 收集镜像，
并把相同的 chart 目录复制进 package 镜像，因此在 `sealos build` 运行前，chart values 里
必须已经有解析后的 tag。在 package 构建命令执行前，installer 会修改 `charts/` 下所有引用
项目镜像仓库的 chart values 文件：

- `image.repository` + `image.tag`：把 `image.tag` 设为解析后的 tag。
- 完整的 `image` 字符串：把引用替换为 `<仓库>:<tag>`。

构建期覆盖文件（`charts/<chart>.values.yaml`）也会被修改。package 构建期间构建上下文必须
可写，构建结束后恢复原始文件；package 构建缓存键在修改前计算，而项目镜像的 key 已经包含
解析后的 tag。这样镜像扫描和安装时的 Helm release 都能看到动态 tag，源码变化后
`imagePullPolicy: IfNotPresent` 不会复用旧镜像。

### 5. 缓存

当前构建缓存对构建上下文目录做 hash。这对本地 package checkout 可行，但对临时 Git clone
不行，也没有考虑 package 构建所嵌入的项目镜像。

给每个构建命令增加显式的缓存键：

```go
type CacheKeyDir struct {
    Path    string
    Exclude []string // 不参与 hash 的顶层条目
}

type CacheKeyInputs struct {
    Dirs  []CacheKeyDir
    Files []string
}

type BuildCommand struct {
    Name           string
    Args           []string
    Dir            string
    CacheKey       string        // 缓存键的稳定部分；结构体见"构建计划与执行"
    CacheKeyInputs CacheKeyInputs // 构建执行时再做 hash
}
```

`cachedBuildCommand` 在 `CacheKey` 非空时用它加上 `CacheKeyInputs` 的 hash 派生缓存键，否则
回退到 `hashDirectory(Dir)`。

键的派生：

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

- `git` 的 `sourceContentHash` 是 checkout 后 `.git/HEAD` 的 hash，也就是解析出的 commit。它
  与 clone 路径和构建产物无关，因此同一个 commit 在任何机器上得到同一个键。`local` 的
  `sourceContentHash` 是 `build` 脚本执行之后 context 目录的内容 hash（排除 `.git`）：镜像嵌
  入的就是脚本的产物，所以工具链变化导致产物变化时必须让缓存失效。
- `packageContextHash` 是 package 构建上下文的内容 hash（排除构建生成的 `registry/` 和
  `.git`）。
- 输入的 hash 在每个计划内做 memo，package 构建直接复用项目构建已经算过的目录和文件 hash。
- package 键包含每个 project 键，因此项目镜像变化会使 package 镜像缓存失效。
- 缓存文件仍然是 `<build-cache>/<key>.tar`；命中时执行 `sealos load -i <tar>`，未命中时
  执行构建，然后 `sealos save -o <tar> <image>`。`--dry-run` 只打印构建命令，不写任何文件。
- `source` 模式的 package 构建也使用同一套方案，只是项目列表为空。

### 6. 校验与错误处理

| 条件 | 行为 |
| --- | --- |
| `full-source` 下 package 有 `project.yaml` 但必填字段非法 | 构建前失败，给出文件路径和字段名 |
| `full-source` 下 package 没有 `project.yaml` | 只构建 package 镜像（不传 `--prefer-local-images`）。对 package 上下文引用了但无人提供的镜像给出警告：第二阶段 |
| `project.yaml` 声明了 package 上下文未引用的镜像 | 第一版不检测；package 构建只是不会嵌入它。警告：第二阶段 |
| `full-source` 下 `packageRepo` 是 git URL | 在任何命令执行前失败；提示使用本地 package 仓库 checkout |
| 项目构建脚本失败 | 失败，错误里带上失败的命令（包含脚本）；计划在执行命令前会先打印 package ref 和项目镜像，脚本输出里能看到失败的行 |
| `full-source` 下 package 构建失败 | 失败，给出构建错误，并提示只有 `project.yaml` 声明的镜像会从本地嵌入，其余镜像仍然会去拉取 |
| `--prefer-local-images` 使用的 store 无法打开 | 失败，给出 store 错误；建议用构建项目镜像的同一用户运行 |
| `full-source` 配合 `--offline`，且 `git` 项目源码未缓存 | 暂不适用：安装器没有 `--offline` 标志。由源码缓存提案覆盖（第二阶段） |

### 7. 多架构

第一版按宿主机平台构建项目镜像和 package 镜像，和当前 source 模式的 package 构建一致。
多架构作为后续：

- 在 `project.yaml` 中增加 `platforms: [linux/amd64, linux/arm64]`。
- 每个平台执行 `build` 脚本和 `sealos build --platform <platform>`。
- 用 `sealos manifest create` / `sealos manifest add` 创建 manifest list。
- 按平台构建 package 镜像（和上游 CI 一样），并创建 package manifest list。

### 8. CLI 与配置

- `--package-mode` 接受 `remote`、`source`、`full-source`、`hybrid`。
- `Config.validate` 接受 `full-source`。
- 配置文件键仍然是 `packageMode`。
- 帮助文本："resolve packages from remote images, source builds, full source builds (project
  and package images), or hybrid mode"。
- `--dry-run` 在 package 构建命令之前打印项目构建命令。

### 9. 实施计划

#### 第一阶段：最小可用的 full-source（已实现）

1. 给 `ResolveMode` 和配置校验增加 `full-source`。
2. 增加 `project.yaml` 的 schema、loader 和校验。
3. 扩展 `BuildPlan`，加入项目镜像阶段和稳定缓存键。
4. 给 `sealos build` 增加 `--prefer-local-images`。
5. 在 `full-source` 的 package 构建中传 `--prefer-local-images`。
6. 增加单元测试，并用 `--dry-run` 验证。

#### 第二阶段：健壮性

1. 跨 package 共享源码 checkout（与 source cache 提案整合）。
2. 对 `full-source` 仍会拉取的远端镜像增加严格校验。
3. 让 `InstallIncrementalPackage` 对齐缓存构建路径。
4. 更新 package 仓库 skill 和 distribution install skill。

#### 第三阶段：多架构与覆盖

1. `project.yaml` 的 `platforms`、按平台构建、manifest list。
2. `--project-image <ref>` 覆盖，用于本地已构建好的项目镜像。
3. 可选的发布步骤。

## 向后兼容

- `remote`、`source`、`hybrid` 不变。
- `full-source` 是新增的。
- `project.yaml` 可选；现有 package 行为不变。
- `--prefer-local-images` 默认 false；除非传该 flag，`sealos build` 行为不变。
- source 构建的缓存键改为稳定方案；旧缓存条目会被忽略，不会被删除。
- distribution installer 和 `sealos build` 是同一个二进制，因此 `full-source` 和
  `--prefer-local-images` 之间不存在版本偏差。

## 测试

单元测试：

- `project.yaml` 解析与校验（合法、缺字段、非法引用、路径逃逸）。
- `ResolvePackages` 模式矩阵（`remote`、`source`、`full-source`、`hybrid`）。
- `full-source` 计划顺序：项目命令在 package 命令之前；package 命令带
  `--prefer-local-images`。
- 缓存键稳定性：相同源码在不同临时目录下产生相同键；源码变化产生不同键。
- `runSaveImages` 在 `--prefer-local-images` 下：本地镜像从 `containers-storage` 保存，远端
  镜像照常拉取，混合场景正确。

集成测试：

- 从本地源码构建一个小项目镜像，构建一个引用它的 package 镜像，检查 package 镜像里的
  `registry/`，确认项目镜像已嵌入。
- `sealos distribution install --package-mode full-source --dry-run` 按顺序打印项目和
  package 构建命令。
- 在无法访问 GHCR 的情况下从源码构建 `user-controller`，并安装到测试集群。

## 开放问题

1. 命名：`full-source` vs `source-all` vs `project-source`。
2. `project.yaml` 是否从第一天就支持一个 package 多个镜像，还是第一版一个镜像即可？
3. `--prefer-local-images` 是否应该在本地存在镜像时自动启用，还是保持显式？
4. 当 package 上下文引用了未在 `project.yaml` 中声明的镜像时，`full-source` 应该失败还是
   警告？
5. 项目源码如何与 source cache 提案交互（共享 checkout、worktree、完整性检查）？
6. 第一版是否应该支持 `platforms`，还是只构建宿主机平台即可？

## 延后工作

- **`hybrid` 的项目镜像可用性兜底**：项目镜像优先使用已发布镜像，registry 不可用时回退到
  源码构建。这需要在解析时做 manifest 探测（依赖网络，需要和 `sealos build` 相同的凭据），
  或者在拉取失败后重试 package 构建。第一版不做；`hybrid` 保持现有项目镜像行为（始终从
  registry 拉取）。

## 参考

- `.github/workflows/controller-build.yml` — 上游两阶段构建（应用镜像，然后集群镜像）
- `lifecycle/pkg/distribution/package.go` — `ResolveMode`、`ResolvePackages`、
  `buildPlanFromRepo`
- `lifecycle/pkg/buildah/imagesaver.go` — `runSaveImages`
- `lifecycle/pkg/buildah/build.go` — `buildCmd`、`saverOptions`
- `lifecycle/pkg/cloud/install/install.go` — `Config.PackageMode`、`cachedBuildCommand`、
  `hashDirectory`、`installBootstrap`
- `lifecycle/pkg/cloud/install/update.go` — `InstallIncrementalPackage`
- `lifecycle/cmd/sealos/cmd/distribution.go` — CLI flag 与校验
- `packages/user-controller/v5.1.2-rc6/` — chart 引用项目镜像的示例 package
