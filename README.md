<p align="center">
  <img src="./dashboard/static/mc/block/grass_block_side.png" alt="moo-mc" width="64" style="image-rendering: pixelated;" />
</p>

<h1 align="center">moo-mc</h1>

<p align="center">
  <strong>Full-stack autonomous Minecraft player & live 3D WebGL observatory.</strong><br />
  原生 Go 直连 MC <code>26.4.1</code>（Protocol <code>779</code>）自主生存智能体、Fabric 服务端与零构建 Three.js 实时观测站。
</p>

<p align="center">
  <a href="https://github.com/minorcell/moo-mc/actions/workflows/ci.yml"><img src="https://github.com/minorcell/moo-mc/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://codecov.io/gh/minorcell/moo-mc"><img src="https://codecov.io/gh/minorcell/moo-mc/graph/badge.svg?token=2G2LUub8EK" alt="Codecov" /></a>
  <a href="https://github.com/minorcell/moo-mc/releases"><img src="https://img.shields.io/github/v/release/minorcell/moo-mc?color=18181B" alt="Release" /></a>
  <img src="https://img.shields.io/badge/Go-1.25-00ADD8?logo=go&logoColor=white" alt="Go 1.25" />
  <img src="https://img.shields.io/badge/Minecraft-26.4.1%20(Proto%20779)-52A535?logo=minecraft&logoColor=white" alt="Minecraft 26.4.1" />
  <img src="https://img.shields.io/badge/Three.js-WebGL%203D-000000?logo=threedotjs&logoColor=white" alt="Three.js" />
  <img src="https://img.shields.io/badge/Docker-Compose-2496ED?logo=docker&logoColor=white" alt="Docker Compose" />
</p>

<p align="center">
  <a href="https://agent.minorcell.dev">实时观测站</a> &nbsp;·&nbsp;
  <a href="#系统架构">系统架构</a> &nbsp;·&nbsp;
  <a href="#核心能力">核心能力</a> &nbsp;·&nbsp;
  <a href="#快速启动">快速启动</a> &nbsp;·&nbsp;
  <a href="#cicd-与发版流程">CI/CD 发版</a> &nbsp;·&nbsp;
  <a href="#升级-mc-版本">MC 版本升级</a> &nbsp;·&nbsp;
  <a href="./AGENTS.md">AGENTS.md</a>
</p>

---

## 为什么做 `moo-mc`

把大语言模型直接放进原版 Minecraft 生存世界，常见瓶颈集中在三处：**高延迟脚本桥接**、**脆弱的手写方块/物品白名单**，以及**缺乏实时可见的运维观测手段**。

`moo-mc` 用一套轻量 Docker Compose 仓库把三件事合在一起：

- **原生 Go 协议直连（< 192 MB 内存）**：不依赖 Node/Mineflayer 或游戏客户端，直接对接 Minecraft `26.4.1` 线缆协议，服务端权威物理、A\* 寻路与 20Hz 反射生存层全部在单进程内完成。
- **运行期全量 Codegen 替代手工白名单**：从官方 MC 运行期 `Bootstrap` 与资源包直接生成方块碰撞/光照、物品耐久/攻速/食物、实体尺寸与 3D 模型图集，版本升级有确定路径。
- **浏览器零构建 3D 实时观测 + 在线热配**：打开网页即可第一/第三人称观看智能体实时行动与日志流，内置密码保护的 `⚙ Admin` 面板支持在线热切换模型、思考强度与节流策略。

---

## 系统架构

```text
                        ┌───────────────────────────────┐
                        │  OpenAI-Compatible LLM API    │
                        │  (OpenCode Go / DeepSeek ...) │
                        └───────────────▲───────────────┘
                                        │
┌───────────────────┐   MC Proto 779    │   RCON / Telemetry    ┌──────────────────────┐
│   moo-mc (Fabric) │◄─────────────────►│◄─────────────────────►│  moo-agent (Go 1.25) │
│   MC 26.4.1       │                   │                       │  Physics · A* · LLM  │
└───────────────────┘                   │                       │  20Hz Reflex · Alert │
                                        │                       └──────────▲───────────┘
                                        │                                  │ HTTP / SSE (18081)
                      Discord Bot ◄─────┴─────► SMTP Email Alerts          │
                                                                ┌──────────▼───────────┐
                                                                │ moo-dashboard (Nginx)│
                                                                │ Three.js WebGL 3D    │
                                                                │ Live Logs · Admin UI │
                                                                └──────────────────────┘
```

| 服务 | 容器名 | 内存上限 | 职责 |
| :--- | :--- | :---: | :--- |
| **`mc`** | `moo-mc` | 5120 MB | Fabric `26.4.1` 原版生存主服（Carpet + Fabric API + EasyAuth） |
| **`agent`** | `moo-agent` | 192 MB | 原生 Go 自主智能体（协议、物理、A\* 寻路、反射层、正交工具集、记忆与告警） |
| **`dashboard`** | `moo-dashboard` | 64 MB | 零构建 Three.js 3D 观测站、实时日志流与密码保护的 Admin 热配置面板 |

---

## 核心能力

| 模块 | 实现要点 |
| :--- | :--- |
| **协议与全量 Codegen** | `cmd/codegen` 自动拉取官方 Mojang 客户端 JAR 并导出 1,311 种方块、1,686 种物品、163 种实体与全量 Tag 位掩码，生成零 IO `O(1)` 查表代码。 |
| **物理与 A\* 寻路** | 同步 `UpdateAttributes`（疾跑/潜行/水中/药水速度）、楼梯与门精确碰撞、敌对势场排斥、自动搭桥/垫高与 50ms 区块失效重算。 |
| **20Hz 反射生存层** | 独立于 LLM 的毫秒级保命闭环：来袭抛射物自动转身举盾/反弹火球、真实 DPS/TTL 动态撤退、危急切图腾与自动进食，所有反射动作回灌大脑。 |
| **正交工具与空间感知** | `observe`（3D 拓扑 + 100 格远距水晶/Boss 优先感知）、`go`、`dig`、`place`、`use`（精确阻力抛物线弓箭）、`cmd`（防窒息/防悬空落点保护）、`todo`、`timer`、`im`。 |
| **自适应节流与告警** | 有人看观测页/有玩家/交战时 0 延迟全速，无人时按 Burst-then-Rest 休眠保活 5 分钟 Prompt Cache；内置 SMTP 看门狗自动告警额度耗尽、思考停滞与断连。 |
| **3D 观测站与 Admin** | Web Worker Greedy Meshing + 逐状态 `0..15` 光照 + 163 种生物与护甲/手持物品渲染；顶栏 `⚙ Admin` 面板支持密码解锁在线热改配置。 |

---

## 快速启动

### 1. 本地开发（源码构建）

```bash
git clone https://github.com/minorcell/moo-mc.git && cd moo-mc
cp .env.example .env
# 编辑 .env，至少填入 OPENAI_API_KEY、AGENT_AUTH_PASS 与 ADMIN_PASSWORD

docker compose up -d --build
```

打开 `http://127.0.0.1:18080` 即可进入 3D 观测站。

### 2. 生产更新（拉取 GHCR 预构建镜像）

```bash
IMAGE_TAG=latest docker compose pull agent dashboard
# 始终使用 --no-deps，避免无故重启 moo-mc 游戏主服
IMAGE_TAG=latest docker compose up -d --no-deps agent dashboard
```

### 3. 配置分层

| 位置 | 生效方式 | 存放内容 |
| :--- | :--- | :--- |
| `.env` | 重建容器生效（**绝不入库**） | `OPENAI_API_KEY`、`AGENT_AUTH_PASS`、`ADMIN_PASSWORD`、`DISCORD_BOT_TOKEN`、`SMTP_*`、`ALERT_EMAIL_TO` |
| `agent-data/config.json` | **自动热加载**（也可在网页 `⚙ Admin` 修改） | `model`、`reasoning_effort`、`max_context_tokens`、`idle_throttle`、`idle_min_sec`、`idle_max_sec`、`goal` |
| `data/server.properties` | MC 服务端原生配置 | 游戏难度、视距、RCON 密码等（Compose 已设 `OVERRIDE_SERVER_PROPERTIES=FALSE`） |

---

## CI/CD 与发版流程

仓库通过 GitHub Actions 完成全自动测试、镜像构建、发版与部署（生产机零编译缓存）：

| 触发方式 | Workflow | 执行内容 |
| :--- | :--- | :--- |
| PR / Push `main` | [`.github/workflows/ci.yml`](./.github/workflows/ci.yml) | `go vet`、`go test -race -cover`、上传覆盖率到 Codecov（目标 `90%`）、前端 JS 语法校验 |
| 推送 `v*` Tag | [`.github/workflows/release.yml`](./.github/workflows/release.yml) | 全量测试 → 编译静态二进制 → 推送 `ghcr.io/minorcell/moo-mc-{agent,dashboard}` 双镜像 → 发布 GitHub Release → 自动触发生产部署 |
| 手动触发 / 回滚 | [`.github/workflows/deploy.yml`](./.github/workflows/deploy.yml) | 在 GitHub Actions 页面指定任意历史 Tag，30 秒内完成 `--no-deps` 滚动部署或回滚 |

**发版命令**：

```bash
git tag -a v0.2.1 -m "v0.2.1: ..."
git push origin v0.2.1
```

**仓库 Actions Secrets**：`VM_HOST`、`VM_USER`、`VM_SSH_KEY`、`CODECOV_TOKEN`（可选 `VM_DEPLOY_DIR`，默认 `/opt/moo-mc`）。

---

## 升级 MC 版本

所有协议、属性与 3D 观测站贴图/模型均由官方资源自动生成，不依赖任何本机硬编码路径：

```bash
cd agent

# 1. 生成协议、注册表、Tag 位掩码与运行期属性表
#    未传 -jar 时自动从 Mojang 官方 piston-meta 下载客户端 JAR 到 data/cache/ 并校验 SHA1
go run ./cmd/codegen -mc-version 26.4.1

# 2. 解压官方 JAR 资源并重新烘焙 3D 观测站图集与方块模型
unzip -oq data/cache/26.4.1.jar "assets/*" -d data/cache/mc_assets
go run ./cmd/bakeassets \
  -blocks data/reports/blocks.json \
  -blocks-props data/reports/blocks_props.json \
  -state-light data/reports/state_light.json \
  -assets data/cache/mc_assets/assets \
  -out-atlas ../dashboard/static/mc/vanilla_atlas.png \
  -out-models ../dashboard/static/mc/vanilla_models.json
```

---

## 本地测试与协作规范

```bash
# Go 静态检查、竞态检测与覆盖率
cd agent && go vet ./... && go test -race -cover ./...

# 前端观测站 JS 语法检查
for f in dashboard/static/*.js; do node --check "$f"; done
```

参与开发或使用 AI 编程助手（Claude Code / Cursor / Codex / Antigravity）前，请先阅读 **[AGENTS.md](./AGENTS.md)**（`CLAUDE.md` 软链接指向同一文件），其中明确了第一性原理排障、禁止过拟合、Codegen 优先、并发安全及生产部署红线。
