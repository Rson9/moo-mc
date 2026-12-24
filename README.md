# moo-mc

Moo Town 全栈 Minecraft 服务端、协议桥接、低 Token 自主 Agent 与可视化监控面板的一体化 Docker Compose 仓库。

## 服务架构

| 服务 | 容器名 | 职责 |
| --- | --- | --- |
| `mc` | `minorcell-mc` | Fabric `26.4.1` 主服（Carpet + Fabric API + EasyAuth 混合鉴权） |
| `viaproxy` | `minorcell-viaproxy` | 内网协议桥（`1.20.1 ↔ 26.4.1`，不对外暴露） |
| `moo-agent` | `minorcell-agent` | 慢速自主智能体（Mineflayer + A* 寻路 + Prismarine 3D 第一人称渲染 + OpenCode DeepSeek + RCON 遥测） |
| `moo-dashboard` | `minorcell-agent-ui` | React + Vite + Tailwind 可视化监控面板（3D 第一人称实景、TPS/MSPT、产线库存、Token 统计与控制） |

## 快速部署

```bash
cp .env.example .env
# 编辑 .env 填入 OPENAI_API_KEY、AGENT_AUTH_PASS 及 MC_DATA_DIR
docker compose up -d --build
```
