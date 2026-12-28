# AGENTS.md

本文件面向参与 `moo-mc` 的所有协作者与 AI 编程助手（`CLAUDE.md` 软链接指向本文件）。动手修改代码前，请先遵守以下工程铁律与仓库约定。

## 1. 核心工程铁律

1. **第一性原理根治**
   - 排查线上或行为异常时，先查实日志、源码、协议包或运行期数据定位根因，再从根因处一次性修复。
   - 禁止凭猜测打表层补丁，禁止“现象看着好了但根因未明”。
2. **严禁过拟合**
   - 禁止针对单个生物、单个坐标、单个报错文案或某次特定对话写特判逻辑（例如“遇到某怪就特判怎么做”或“给某场景硬塞提示词”）。
   - 用通用物理模型、协议真值、状态机或能量/DPS 等统一指标解决一整类问题。
3. **Codegen 优先于手工白名单**
   - 方块属性、碰撞箱、透光、光照、物品耐久/食物/燃料/武器攻速、实体尺寸/阵营、协议包与 Tag 均由 MC 运行期与资源包自动生成（`agent/cmd/codegen`、`agent/cmd/bakeassets`）。
   - 遇到缺失或不一致时，优先修补生成器并重新生成，不要在业务代码里手写零散白名单。
4. **并发与循环安全**
   - 严禁在持有 `sync.RWMutex`（`w.Mu`）的临界区内调用其他会再次加锁的 `World` 方法（Go `RWMutex` 遇并发写锁会立即重入死锁）。
   - 严禁持锁执行网络发包（`WritePacket`）或 RCON 等阻塞 I/O。
   - 所有动作循环（战斗、追击、挖掘、等待）必须具备明确的死亡/重生退出检查与总时长上界，防止任何工具无限挂起。

## 2. 仓库结构与边界

```text
moo-mc/
├── agent/                  # 原生 Go 自主智能体（直连 MC 26.4.1 / Protocol 779）
│   ├── cmd/
│   │   ├── moo-agent/      # 主入口
│   │   ├── codegen/        # MC 运行期真值导出（DumpProps.java）与 Go 代码生成
│   │   └── bakeassets/     # 3D 观测面板方块模型、光照与纹理图集烘焙
│   ├── internal/
│   │   ├── proto/          # 协议编解码与 *_gen.go 生成文件
│   │   ├── world/          # 世界状态、区块、背包、实体与伤害采样
│   │   ├── motion/         # 物理引擎与 Baritone 级 A* 寻路
│   │   ├── spatial/        # 3D 空间拓扑感知、射线与可见性过滤
│   │   ├── tools/          # 提供给 LLM 的正交工具集（observe/go/dig/place/use/cmd/todo/...）
│   │   ├── brain/          # LLM 对话循环、上下文压缩与无状态 <system-reminder>
│   │   ├── alert/          # SMTP 邮件告警与冷却/恢复通知
│   │   ├── discord/        # Discord 双向通信
│   │   ├── rcon/           # RCON 管理与遥测
│   │   └── agent/          # 主编排、20Hz/4Hz 反射层、自适应节流与看门狗
│   ├── Dockerfile          # 本地开发多阶段构建
│   └── Dockerfile.release  # CI 发布的极简镜像（直接封装预编译二进制）
├── dashboard/              # 零构建 Three.js WebGL 实时 3D 观测站（Nginx 托管）
│   ├── nginx.conf
│   ├── Dockerfile
│   └── static/             # index.html、viewer.js、mesher.worker.js、entities.js、mc/
├── docker-compose.yml      # mc / agent / dashboard 编排（仅容器与资源约束）
└── .github/workflows/      # ci.yml / release.yml / deploy.yml
```

**配置分离原则**：
- **密钥与环境**放 `.env`（绝不入库）：`OPENAI_API_KEY`、`AGENT_AUTH_PASS`、`DISCORD_BOT_TOKEN`、`SMTP_*`、`ALERT_EMAIL_TO`。
- **运行期调参**放 `/agent-data/config.json`（自动热加载，无需重启容器）：`model`、`reasoning_effort`、`max_context_tokens`、`idle_throttle`、`idle_min_sec`、`idle_max_sec`、`goal`。
- **MC 服务端业务配置**统一维护在宿主机 `server.properties`（`OVERRIDE_SERVER_PROPERTIES=FALSE`）。

## 3. 本地开发与验证

```bash
# 运行全部 Go 单元测试与静态检查
cd agent && go vet ./... && go test ./...

# 校验前端观测站 JS 语法
node --check dashboard/static/viewer.js
node --check dashboard/static/mesher.worker.js
node --check dashboard/static/entities.js

# 本地全栈构建启动
docker compose up -d --build
```

## 4. 发布与部署红线

1. **标准发布走 Tag 自动 CI/CD**：
   - 日常开发提 PR 合入 `main`，必须通过 `.github/workflows/ci.yml`。
   - 发布版本直接打语义化 Tag（例如 `git tag v0.2.0 && git push origin v0.2.0`）：
     1. `release.yml` 自动跑测试 → 编译 `moo-agent` 静态二进制 → 推送 `ghcr.io/minorcell/moo-mc-{agent,dashboard}` 双镜像 → 创建 GitHub Release（附二进制与校验和）。
     2. `deploy.yml` 在 Release 发布后自动拉取对应 Tag 镜像并滚动更新线上 `agent` 与 `dashboard`，也支持在 GitHub Actions 页面手动指定任意历史 Tag 执行部署或回滚。
2. **禁止无故重启 `moo-mc` 游戏主服**：
   - 更新 `agent` 或 `dashboard` 时，必须使用 `docker compose up -d --no-deps agent dashboard`。
3. **禁止提交敏感与临时文件**：
   - 绝不提交 `.env`、RCON 密码、API Key、SMTP 授权码、`agent/logs/` 与 `agent/data/`。
