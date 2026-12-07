# herdr-super

基于 [`herdr`](https://github.com/herdrdev/herdr) 的单仓一体化多 Agent 编排系统：唯一总控 `Super` + 隔离执行 `Thread` + 看板/终端合一单二进制 Web 服务 + 可选跨机解耦 `Lark Gateway`。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/architecture-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/architecture-light.svg">
  <img alt="herdr-super architecture" src="docs/architecture-light.svg" width="100%">
</picture>

## 为什么选它

### 极致性能与低开销

- **纯标准库零外部依赖**：编排 CLI、轨迹同步与可选 `Lark Gateway` 全部纯 Python 3 stdlib；统一 Web 服务 `herdr-super-web` 为纯 Go 1.23 stdlib 单二进制（支持 `linux/amd64` 与 `darwin/arm64` 交叉编译）。
- **Hint-only SSE 亚秒推送，零空闲轮询**：`GET /api/events` 基于纯 Go stdlib 事件推送实现亚秒级送达，断流或切后台自动无缝回退自适应轮询；列表/详情支持 `?after=` 增量拉取、40 条分页保护、预序列化快速 `304`、池化 `gzip` 与独立 `/api/quota` 配额通道。
- **无头零常驻内存执行**：`AGY` Worker 以无头 `stream-json -p` 运行，完结自动退出释放内存并支持 `--resume` 续聊；`Claude` Worker 通过轻量热窗 PTY + 异步 `Stop`/`StopFailure` Hook 过滤子代理，并结合防抖与实时活跃态抑制误报、自动恢复后续汇报。
- **Clean v2 拆分存储与大媒体治理**：`state/threads.json` 仅存轻量索引，消息按事项独立分片至 `threads/tNNN.d/messages.json`（独立 `.lock` + 原子替换）；纯 stdlib 服务端 `?w=` 缩略图与懒加载、流式上传防 OOM、大文件（>1,500 行）自动降级 `<pre>` 渲染、静态资源内容哈希 `immutable` 缓存。

### 开箱即用与顺手体验

- **看板 + 终端单二进制合一**：`/` 为 Super 看板、`/terminal` 原生内置 `ttyd` + `herdr` 持久网页终端，统一表单登录 Cookie 与 TLS 证书热重载，彻底消除双服务反代套娃。
- **全端顺手交互**：桌面端卡片右键菜单（置顶 / Done），触屏端 Lark 风格左滑快捷操作，iPadOS / iOS 保持原版清爽 UI 并自动切换 `Return` 换行 + 按钮 / `Cmd/Ctrl+Enter` 发送；内置安全沙盒 **File Browser**、PhotoSwipe 灯箱与四角色全量 Markdown / JSON 导出。
- **双仓隐私分离 + 可选飞书通道**：公开 Engine 仓（MIT）与私有 Workspace 仓（`$SUPER_HOME`，含 `super.json`、`context/`、`AGENTS.local.md` 与运行态）完全隔离；内置 `Lark Gateway` 默认关闭零开销，按需开启即可经内置断线重连 SSH 隧道跨机对接零 LLM 的 [`LarkAgentX`](https://github.com/xhzq233/LarkAgentX) Bridge。

## 3 步上手

> 前置依赖：`herdr`、`python3`（3.9+）、`agy`（`claude` / `go 1.23+` / `ttyd` 按需可选）。

```bash
# 1. 构建单二进制 Web 服务并跑完离线自检（Python / Go -race / JS / 脱敏门禁）
git clone https://github.com/xhzq233/herdr-super.git && cd herdr-super
make build && make check

# 2. 初始化私有工作区 ~/super、链接 CLI 并渲染 systemd/launchd 服务模板（不自动启动）
./scripts/install.sh

# 3. 启动 Super 总控、轨迹同步守护与统一 Web 服务（/ 看板 + /terminal 终端）
export SUPER_HOME="$HOME/super" PATH="$HOME/super/bin:$PATH"
team up
python3 ./scripts/super-trajectory-sync.py &
./bin/herdr-super-web --listen 127.0.0.1:7682 --auth local --terminal
```

常驻运行可直接启用 `install.sh` 渲染好的 `systemd --user`（Linux）或 `launchd`（macOS）服务模板。

## 延伸参考

- 配置范例与服务模板：[`super.example.json`](super.example.json) · [`templates/`](templates/)
- 双主题架构图：[`docs/architecture-light.svg`](docs/architecture-light.svg) · [`docs/architecture-dark.svg`](docs/architecture-dark.svg)
- Lark Gateway 解耦协议与跨机拓扑：[`docs/lark-gateway.md`](docs/lark-gateway.md)
- 外部渠道接入规范：[`docs/channels.md`](docs/channels.md)
- 旧工作区与 v2 存储无损迁移：[`docs/migration.md`](docs/migration.md)
- 开源许可：[MIT License](LICENSE) · 第三方组件清单：[`THIRD_PARTY.md`](THIRD_PARTY.md)
