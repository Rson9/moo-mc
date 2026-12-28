# moo-mc

[![CI](https://github.com/minorcell/moo-mc/actions/workflows/ci.yml/badge.svg)](https://github.com/minorcell/moo-mc/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/minorcell/moo-mc)](https://github.com/minorcell/moo-mc/releases)
[![codecov](https://codecov.io/gh/minorcell/moo-mc/graph/badge.svg?token=2G2LUub8EK)](https://codecov.io/gh/minorcell/moo-mc)

Minecraft `26.4.1`（Protocol `779`）服务端、原生 Go 自主智能体（`moo`）与 Three.js 实时 3D 观测站的一体化仓库。

## 服务架构

| 服务 | 容器名 | 说明 |
| --- | --- | --- |
| `mc` | `moo-mc` | Fabric `26.4.1` 服务端（Carpet + Fabric API + EasyAuth） |
| `agent` | `moo-agent` | 原生 Go 自主智能体（直连协议、物理与 A* 寻路、20Hz 反射生存层、3D 空间感知、正交工具集、SMTP 异常告警） |
| `dashboard` | `moo-dashboard` | 零构建 Three.js WebGL 3D 观测站（第一/第三人称视角、Web Worker 网格化、原版方块与实体渲染、实时日志流） |

> 协作者与 AI 编程助手的工程规范、模块边界与排障铁律见 [AGENTS.md](./AGENTS.md)（`CLAUDE.md` 软链接指向同一文件）。

## 快速启动

### 本地开发（源码构建）

```bash
cp .env.example .env
# 编辑 .env 填入 OPENAI_API_KEY、AGENT_AUTH_PASS、MC_DATA_DIR 等配置
docker compose up -d --build
```

### 生产部署（拉取预构建镜像）

```bash
IMAGE_TAG=latest docker compose pull agent dashboard
IMAGE_TAG=latest docker compose up -d --no-deps agent dashboard
```

运行期调参（模型、思考强度、上下文上限、无人节流开关等）保存在 `./agent-data/config.json`，修改后自动热加载，无需重启容器。

## CI/CD 与版本发布

仓库通过 GitHub Actions 完成测试、构建、镜像推送与线上部署：

- **PR / `main` Push**（`.github/workflows/ci.yml`）：自动执行 `go vet`、`go test ./...` 与前端 JS 语法检查。
- **打 Tag 发布**（`.github/workflows/release.yml`）：
  ```bash
  git tag v0.1.0 && git push origin v0.1.0
  ```
  自动运行测试、编译静态二进制 `moo-agent`、构建并推送 `ghcr.io/minorcell/moo-mc-agent` 与 `ghcr.io/minorcell/moo-mc-dashboard` 镜像，同时发布 GitHub Release。
- **自动部署 / 一键回滚**（`.github/workflows/deploy.yml`）：
  - Release 发布后自动 SSH 到生产机拉取对应 Tag 镜像，并以 `--no-deps` 仅更新 `agent` 与 `dashboard`（不中断 `moo-mc` 游戏服）。
  - 也可在 GitHub Actions 中手动触发 `Deploy`，填入任意历史 Tag（如 `v0.1.0`）实现秒级回滚。

**部署所需 GitHub Actions Secrets**：`VM_HOST`、`VM_USER`、`VM_SSH_KEY`（可选 `VM_DEPLOY_DIR`，默认 `/opt/moo-mc`）。

## 升级 MC 版本（Codegen 与资源烘焙）

所有方块、物品、实体属性与 3D 观测站模型均由原版运行期与资源包自动生成，升级 MC 版本时执行：

```bash
cd agent
# 1. 重新生成协议、注册表、Tag 位掩码与运行期属性表
#    （未传 -jar 时自动从 Mojang 官方 piston-meta 下载对应版本客户端 JAR 到 data/cache/ 并校验 SHA1）
go run ./cmd/codegen -mc-version 26.4.1

# 2. 从自动缓存的官方 JAR 解压贴图/模型资源并烘焙 3D 观测面板图集
unzip -oq data/cache/26.4.1.jar "assets/*" -d data/cache/mc_assets
go run ./cmd/bakeassets \
  -blocks data/reports/blocks.json \
  -blocks-props data/reports/blocks_props.json \
  -state-light data/reports/state_light.json \
  -assets data/cache/mc_assets/assets \
  -out-atlas ../dashboard/static/mc/vanilla_atlas.png \
  -out-models ../dashboard/static/mc/vanilla_models.json
```
