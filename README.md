# moo-mc

Moo Town 全栈 Minecraft `26.4.1`（Protocol `779`）服务端、原生 Go 自主镇长 Agent（`moo`）与原版级 Three.js 实时 3D 观测站的一体化 Docker Compose 仓库。

## 服务架构

| 服务 | 容器名 | 职责 |
| --- | --- | --- |
| `mc` | `moo-mc` | Fabric `26.4.1` 主服（Carpet + Fabric API + EasyAuth） |
| `agent` | `moo-agent` | 原生 Go 自主智能体（直连 MC 26.4.1 / Protocol 779、服务端权威物理引擎、Baritone 级 A* 寻路、20Hz 反射生存层、3D 空间拓扑感知、正交工具集、持久化记忆/Todo/地标、Discord 双向通信） |
| `dashboard` | `moo-dashboard` | 零构建 Three.js WebGL 实时 3D 观测站（第一/第三人称视角、Web Worker Greedy Meshing、原版方块/动态贴图/光照、全 163 种生物与护甲/手持物品渲染、实时聊天与日志流，Nginx 静态托管） |

## 核心特性

- **98%+ MC 26.4.1 运行期全量 Codegen**：
  - `agent/cmd/codegen/DumpProps.java` 启动原版 `Bootstrap.bootStrap()` + `DATA_COMPONENT_INITIALIZERS`，无损导出全部 **1,311 种方块**（碰撞箱/透光/摩擦/速度/逐状态光照）、**1,686 种物品**（堆叠/耐久/食物/燃料/护甲/武器攻速/槽位）、**163 种实体**（阵营/碰撞尺寸/免疫火焰）。
  - `agent/cmd/codegen` 生成零 IO O(1) 查表文件：`packets_gen.go`、`registries_gen.go`、`state_props_gen.go`、`tags_gen.go`、`runtime_props_gen.go`。
- **原版对齐物理与寻路 (`internal/motion`)**：
  - 实时同步 `S2CPlayUpdateAttributes`（支持深海探索者、灵魂疾行、迅捷潜行、疾跑与药水速度）、气泡柱、载具划船、双盒楼梯与门/活板门精确碰撞。
  - A* 寻路支持敌对生物排斥势场（`AvoidanceZone`）、多目标/逃逸目标（`GoalInvert`/`GoalXZ`/`GoalCompositeAny`）、异步前瞻拼接路径与 50ms 区块状态失效重算。
- **20Hz 反射生存与战斗闭环 (`internal/agent/reflex.go`)**：
  - 实时识别来袭/蓄力抛射物并自动举盾格挡或反弹（火球/风弹），多敌包围 + 持续伤害（着火/凋灵/中毒）动态提高撤退阈值，按全体敌怪加权质心全速脱离（撤退时不举盾减速），危急自动切换副手不死图腾与食用金苹果，所有反射动作均回灌给大脑形成闭环。
- **全量同步 3D 观测面板 (`agent/cmd/bakeassets` + `dashboard/static`)**：
  - 基于 MC 26.4.1 资源与运行期真值烘焙 37,840 个方块状态模型、逐状态 `0..15` 真实光照、PNG 像素级 Alpha 通道（不透明/镂空/半透明）、显式流体标记、动态贴图及全量 163 种实体与手持工具。

## 目录结构

- `agent/`：原生 Go Agent 核心代码（`cmd/moo-agent`、`cmd/codegen`、`cmd/bakeassets` 与 `internal/{proto,world,motion,spatial,tools,brain,rcon,maprender,discord,agent}`）
- `dashboard/`：Three.js 3D 观测站（`static/{index.html,viewer.js,mesher.worker.js,entities.js,mc/}`）+ `nginx.conf`
- `docker-compose.yml`：完整服务编排

## 代码生成与资源烘焙（升级 MC 版本时）

```bash
cd agent
# 1. 从本机 MC 26.4.1 运行期导出全量方块/物品/实体真值 JSON
#    (使用 Minecraft 自带 JDK 25 运行 cmd/codegen/DumpProps.java)
# 2. 重新生成 proto 协议、注册表、Tag 位掩码与运行期属性表
go run ./cmd/codegen
# 3. 重新烘焙 3D 观测面板方块模型与图集
go run ./cmd/bakeassets \
  -blocks data/reports/blocks.json \
  -blocks-props data/reports/blocks_props.json \
  -state-light data/reports/state_light.json \
  -assets /tmp/mc2641_assets \
  -out-atlas ../dashboard/static/mc/vanilla_atlas.png \
  -out-models ../dashboard/static/mc/vanilla_models.json
```

## 快速部署

```bash
cp .env.example .env
# 编辑 .env 填入 OPENAI_API_KEY、AGENT_AUTH_PASS、DISCORD_BOT_TOKEN 及 MC_DATA_DIR
docker compose up -d --build
```
