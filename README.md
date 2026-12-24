# moo-mc

Moo Town 全栈 Minecraft `26.4.1` 服务端、原生 Go 自主镇长 Agent（`moo`）与极简零构建日志观测站的一体化 Docker Compose 仓库。

## 服务架构

| 服务 | 容器名 | 职责 |
| --- | --- | --- |
| `mc` | `moo-mc` | Fabric `26.4.1` 主服（Carpet + Fabric API + EasyAuth） |
| `agent` | `moo-agent` | 原生 Go 自主智能体（直连 MC 26.4.1 / Protocol 779、物理引擎、A* 寻路、9 个正交工具、持久化记忆、实时俯视小地图渲染、Discord 双向通信） |
| `dashboard` | `moo-dashboard` | 零依赖纯 HTML/CSS/JS 实时日志与状态观测页（Nginx 静态托管） |

## 目录结构

- `agent/`：原生 Go Agent 核心代码（`proto`、`world`、`motion`、`rcon`、`tools`、`brain`、`maprender`、`discord`、`agent`）
- `dashboard/`：纯 HTML/CSS/JS 观测页 + Nginx 反向代理配置
- `docker-compose.yml`：完整服务编排

## 快速部署

```bash
cp .env.example .env
# 编辑 .env 填入 OPENAI_API_KEY、AGENT_AUTH_PASS、DISCORD_BOT_TOKEN 及 MC_DATA_DIR
docker compose up -d --build
```
