# herdr-super

基于 [`herdr`](https://github.com/herdrdev/herdr) 的轻量多 Agent 编排系统：唯一大脑 `Super` + 隔离 `Thread` + 看板终端合一单二进制 + 可选接收飞书消息自动分派任务。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/architecture-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/architecture-light.png">
  <img alt="herdr-super architecture" src="docs/architecture-light.png" width="100%">
</picture>

## Web 看板

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/board-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/board-light.png">
  <img alt="herdr-super web board preview" src="docs/board-light.png" width="100%">
</picture>

## 特性

- **零外部依赖**：纯 Go 1.23 stdlib 单二进制 Web + 纯 Python 3 stdlib 编排守护，支持 Linux / macOS 交叉编译。
- **亚秒级同步，零空闲轮询**：Hint-only SSE（`/api/events`）实时推送 + 断流自适应回退 + `?after=` 增量 + 快速 `304` / 池化 `gzip`。
- **低内存双引擎 Worker**：`AGY` 无头 `stream-json` 完结自退（0 常驻内存、支持 `--resume`）；`Claude` 热窗 PTY + 异步 `Stop`/`StopFailure` 防抖 Hook。
- **上下文与会话全落本地私有目录**：`~/super` 独立存放 Super 上下文（`AGENTS.md` / `context/`）与全部会话记录（`state/threads.json` + `threads/tNNN.d/messages.json` + `session_id` 断线续聊），与 MIT 开源引擎仓彻底解耦。
- **看板 + 终端合一**：单二进制同时提供 `/` 看板与 `/terminal`（内置 `ttyd`），统一鉴权与 TLS 热载，零反代套娃。
- **全端顺手交互**：桌面右键、触屏左滑、iPadOS/iOS 换行发送、安全沙盒 File Browser、服务端 `?w=` 缩略图与流式上传、MD/JSON 全量导出。
- **可选飞书接单**：开启后接收他人私聊 / 群 `@` 消息直入 Super 大脑自动分派任务，回复草稿经你拍板再发（跨机对接 [`LarkAgentX`](https://github.com/xhzq233/LarkAgentX)）。

## 快速上手

```bash
git clone https://github.com/xhzq233/herdr-super.git && cd herdr-super
make build && make check            # 构建单二进制 & 全量离线自检
./scripts/install.sh                # 初始化 ~/super、链接 CLI、渲染服务模板

export SUPER_HOME="$HOME/super" PATH="$HOME/super/bin:$PATH"
team up                             # 启动 Super 总控
python3 ./scripts/super-trajectory-sync.py &
./bin/herdr-super-web --listen 127.0.0.1:7682 --auth local --terminal
```

> 依赖：`herdr`、`python3`（3.9+）、`agy`（`claude` / `go 1.23+` / `ttyd` 按需）。常驻运行直接启用 `install.sh` 渲染的 `systemd --user` 或 `launchd` 模板。

## 参考

[`super.example.json`](super.example.json) · [`templates/`](templates/) · [飞书通道文档](docs/lark-gateway.md) · [`docs/channels.md`](docs/channels.md) · [`docs/migration.md`](docs/migration.md) · [`THIRD_PARTY.md`](THIRD_PARTY.md) · [MIT License](LICENSE)
