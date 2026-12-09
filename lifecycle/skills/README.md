# Sealos Agent Skills

Agent skills distributed with the Sealos lifecycle CLI. Each directory contains a `SKILL.md` and optional supporting files.

## Available skills

| Skill | Description |
| --- | --- |
| [`sealos-distribution-install`](sealos-distribution-install/) | Install, rerun, verify, or troubleshoot Sealos Cloud distributions with `sealos distribution install`. |

## Install

### Codex / Claude Code

Using the open agent skills CLI:

```bash
npx skills add https://github.com/labring/sealos/tree/main/lifecycle/skills/sealos-distribution-install
```

Install for Codex only, without the interactive agent prompt:

```bash
npx skills add https://github.com/labring/sealos/tree/main/lifecycle/skills/sealos-distribution-install -a codex
```

Or install manually:

```bash
git clone --depth 1 https://github.com/labring/sealos.git
cp -r sealos/lifecycle/skills/sealos-distribution-install ~/.codex/skills/
```

### Download

The skill directory is browsable on GitHub:

```text
https://github.com/labring/sealos/tree/main/lifecycle/skills/sealos-distribution-install
```

The skill is also included in the `sealos` release archives under `skills/`.

## 中文说明

`lifecycle/skills/` 是 Sealos 生命周期 CLI 附带的 Agent skills 目录。使用者可以通过
`npx skills add https://github.com/labring/sealos/tree/main/lifecycle/skills/sealos-distribution-install`
安装，也可以直接复制 `lifecycle/skills/sealos-distribution-install/` 到本地 Agent 的 skills 目录。
发布 `sealos` 时，该 skill 会随 release 压缩包一起提供。
