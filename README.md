# herdr-super

基于 [`herdr`](https://github.com/herdrdev/herdr) 的 **单仓一体化多 Agent 编排系统**：唯一总控 `Super` + 独立执行窗 `Thread` + 自动轨迹同步守护 `herdr-super-sync` + **看板/终端合一** 单二进制服务 `herdr-super-web`（`/` 看板 + `/terminal` 网页终端）+ **内置可开关且跨机解耦** 的 `Lark Gateway`。

架构总览图：浏览器直接打开 [`docs/architecture.html`](docs/architecture.html)（自包含 SVG，支持系统深浅双主题）。

---

## 核心特性

- **双层清晰职责（Router–Worker）**
  - **Super（唯一总控）**：常驻 `$SUPER_HOME` 的单个 `herdr` pane（支持 `agy` 与 `claude` 双引擎及主页切换、动态发现可用模型与思考档位），默认 `--resume` 续回上次会话；统一承接终端对话、Web 看板回复与可选外部渠道事件，负责建立 Thread、派单、验收与收尾，是看板的唯一写入方。
  - **Thread（独立执行单元 `tNNN`）**：看板上的每条事项对应同名执行单元，直接运行在目标项目目录 `cwd` 下；支持 `agy` 与 `claude` 双引擎及 `deep` / `fast` 两档配置。**AGY Worker** 通过 `lib/agy_worker.py` 无头调用 `agy --output-format stream-json -p` 执行（零 PTY 抓屏、首条 `init` 即持久化 `conversation_id` 支持 `--resume` 续聊、流式进度写入 `agy-progress.log` 供 `team peek`/`team watch` 查看、完结自动退出释放内存）；**Claude Worker** 保留轻量热窗 pane 与进程级异步 Hook——Hook 过滤子代理 `agent_id`，轨迹守护结合防抖与实时活跃状态忽略非终止的 `StopFailure` 误报，并支持后续真实 `Stop` 恢复汇报。
- **v2 拆分存储 + 四角色消息模型 + 全量导出**
  - **Clean v2 拆分存储**：`$SUPER_HOME/state/threads.json`（`version: 2`）仅保存轻量索引与缓存统计，零内嵌 `messages`；全量消息按 Thread 独立存放在 `$SUPER_HOME/threads/<tid>.d/messages.json`（独立 `.lock` 锁 + 原子替换写入）。
  - **四角色消息流与导出**：统一记录对话可见角色（`user` / `incoming`、`super`）与内部编排角色（`super_to_thread`、`thread_to_super`）；通过 `panel export` CLI 与后端 `GET /api/threads/{id}/export` 保留完整 Markdown / JSON 导出能力（可选仅可见对话或含内部编排的全部记录），看板顶栏保持精简。
- **看板 + 网页终端单二进制合一（`herdr-super-web`）**
  - **根路径 `/`（Super 看板）**：深浅双主题、内嵌 `JetBrains Mono` 等宽字体、默认首 Tab「活跃」（聚焦未 Done 事项，搜索时自动覆盖 Done）、空态直发新建 Thread、右侧可折叠 **File Browser**（顶部 `..` 逐级向上浏览至 `$HOME` 安全边界，严格拦截 `.ssh`/凭据目录与 symlink 逃逸，支持代码/Markdown/图片预览与工作目录/产出目录切换）、四角色时间线切换、贴图/拖图上传与 PhotoSwipe 灯箱。
  - **实时同步与性能优化**：纯 Go 标准库实现轻量 hint-only **SSE 实时推送（`GET /api/events`）**，亚秒级送达，断流或切后台自动无缝回退自适应退避轮询；详情流支持 `?after=` 正向增量拉取；独立 `GET /api/quota` 配额通道 + 预序列化快速 `304` + 池化 `gzip` + 40 条分页保护。
  - **媒体、大文件与静态资源**：纯 stdlib 服务端图片缩略图缩放（`?w=`）+ 懒加载 + 流式上传防 OOM；大文件（>1,500 行）自动降级轻量 `<pre>` 渲染、宽屏弹窗免双倍渲染并保持滚动位稳定；静态 CSS/JS 自动挂内容哈希 `immutable` 长期缓存。
  - **交互与移动端 / iPad 体验**：详情顶栏精简无遮挡，桌面端卡片提供右键菜单（置顶 / Done），触屏端支持 Lark 风格左滑快捷操作（展开置顶 / Done、左滑到底直接 Done）；iPadOS 桌面模式与 iOS 原生 UI 下自动切换 `Return` 换行、发送按钮 / `Cmd/Ctrl+Enter` 发送。
  - **路径 `/terminal`（内置网页终端）**：原生集成 `ttyd` 代理、`herdr` 会话持久附着、移动端快捷键与悬浮输入栏、PWA 适配、统一表单登录 Cookie 与 TLS 证书热重载，彻底消除双服务套娃反代。
- **内置可开关 + 跨机解耦的 `Lark Gateway`（默认关闭）**
  - 纯 Python 3 标准库实现，零第三方依赖；默认 `lark_gateway.enabled = false` 零开销退出。
  - 完整支持静默合并（debounce）、主人已读/已回复/已表态自动跳过（`/check-handled`）、`reply_to` 上下文、群聊 `@` 过滤、媒体只读落盘、`/react` 表态归档、内置断线重连 SSH 隧道与统一 `bin/lark-ctl`。
  - 传输层 Bridge 保持解耦，对接独立维护的 zero-LLM gateway-mode Fork（[`https://github.com/xhzq233/LarkAgentX`](https://github.com/xhzq233/LarkAgentX)），主仓库保持 100% MIT 合规；详见 [`docs/lark-gateway.md`](docs/lark-gateway.md)。
- **Engine / 个人 Workspace 双仓彻底分离**
  - **Engine 仓（本仓库）**：通用 CLI、守护脚本、`herdr-super-web`（看板 + 终端）、`lark_gateway`、默认角色基线、空壳工作区模板（`templates/workspace/`）与离线测试，零个人/私有信息。
  - **个人 Workspace 仓（`$SUPER_HOME`，默认 `~/super`）**：存放 `super.json`、个人上下文 `context/`、私有提示词叠加层 `roles/*/AGENTS.local.md` 以及运行态（`state/`、`threads/`、`jobs/`、`team.jsonl`）。
- **Linux + macOS 双平台 & 零第三方依赖**
  - 核心编排、轨迹同步与 `Lark Gateway`：纯 Python 3 标准库。
  - `herdr-super-web`：纯 Go 1.23 标准库（支持 `linux/amd64` 与 `darwin/arm64` 交叉编译）+ 原生 JS + 内嵌 PhotoSwipe（MIT）与 JetBrains Mono（OFL 1.1），许可清单见 [`THIRD_PARTY.md`](THIRD_PARTY.md)。

---

## 快速开始

### 1. 准备依赖

| 依赖 | 用途 | 必需 |
| --- | --- | --- |
| `herdr` | 底层终端 workspace / pane / agent 状态编排 | 必需 |
| `python3`（3.9+） | 核心编排 CLI、轨迹同步守护与可选 `Lark Gateway` | 必需 |
| `agy` | 运行 Super 总控与 AGY Worker | 必需（Super） |
| `claude` | 运行 Claude Code Worker（`--kind claude`） | 可选 |
| `go`（1.23+） | 编译统一 Web 服务 `bin/herdr-super-web` | 可选（启用 Web 时必需） |
| `ttyd` | 启用内置 `/terminal` 网页终端视图 | 可选（启用 `--terminal` 时必需） |
| `node`（18+） | 运行前端与终端 JS 单测（`make test-js`） | 仅开发测试 |

### 2. 构建与自检

```bash
git clone https://github.com/<your-user>/herdr-super.git
cd herdr-super

# 编译统一 Web 服务 -> bin/herdr-super-web（同步提供 bin/super-web 兼容软链）
make build

# 交叉编译 linux/amd64 + darwin/arm64 -> dist/
make build-all

# 运行全量测试（Python / Go -race / JS）+ 脱敏门禁 + 双平台编译校验
make check
```

### 3. 初始化 Workspace 与后台服务模板

```bash
# 方式 A（推荐）：初始化默认工作区 ~/super、链接全部 CLI 并渲染 systemd/launchd 模板
./scripts/install.sh --dry-run   # 先演练确认计划（不改任何文件）
./scripts/install.sh

# 指定自定义工作区并将命令链接到 ~/.local/bin：
# ./scripts/install.sh --super-home "$HOME/my-super" --link-bin "$HOME/.local/bin"

# 方式 B：轻量初始化工作区骨架（幂等、绝不覆盖已有文件）
./bin/team init
```

### 4. 启动 Super、守护与统一 Web 服务

```bash
# 1) 在 herdr 会话内拉起 Super 总控（默认自动 --resume 上次会话）
export SUPER_HOME="$HOME/super"
export PATH="$SUPER_HOME/bin:$PATH"
team up

# 2) 前台试跑或经 systemd/launchd 启动轨迹同步守护
python3 ./scripts/super-trajectory-sync.py

# 3) 启动统一 Web 服务（/ 为 Super 看板，/terminal 为网页终端）
./bin/herdr-super-web --listen 127.0.0.1:7682 --auth local --terminal
```

---

## 仓库结构与 Workspace 分层

### Engine 仓库（本仓，100% MIT 公开共享）

```text
herdr-super/
├── bin/
│   ├── team                      # Super / Thread / 巡检 / headless job 编排 CLI
│   ├── panel                     # 看板读写与 Channel Inbox 唯一写入 CLI
│   ├── panel-deliver             # 看板回复串行安全投递器
│   ├── herdr-super-lark-gateway  # 内置可开关 Lark Gateway 守护入口
│   ├── herdr-super-lark-bridge   # 可选本地 Bridge 看护 / 纯标准库协议参考服务端
│   └── lark-ctl                  # 飞书通道统一控制 CLI
├── cmd/
│   ├── herdr-super-web/          # 统一 Web 服务入口（/ 看板 + /terminal 终端）
│   └── super-web/                # 兼容别名入口
├── internal/
│   ├── web/                      # Super 看板后端、File Browser API、鉴权/TLS 与内嵌前端
│   └── terminal/                 # 内置 Herdr 网页终端（ttyd 代理、PTY、移动端工具栏）
├── lark_gateway/                 # 纯 Python 标准库 Lark Gateway、SSH 隧道与 CLI
├── lib/
│   ├── super_config.py           # SUPER_HOME / super.json / herdr 环境与角色渲染模块
│   ├── thread_store.py           # v2 拆分 messages.json 存储、索引统计与 Markdown/JSON 导出
│   └── agy_worker.py             # 无头 AGY `-p` stream-json Worker 执行器
├── scripts/
│   ├── super-trajectory-sync.py  # Super 上板 + 双引擎 Thread 自动汇报守护
│   ├── claude-stop-hook.py       # Claude Worker Stop/StopFailure 异步 Hook
│   ├── install.sh                # 新工作区初始化与服务渲染脚本
│   ├── migrate-from-legacy.sh    # 旧单目录零中断迁移脚本（默认 --dry-run）
│   ├── migrate-v2-messages.py    # v1 -> v2 消息拆分迁移与 --verify 校验 CLI
│   ├── cutover-v2.sh             # v2 一键原子切换与回滚脚本（默认 --dry-run）
│   └── sanitize-check.py         # 零 PII 通用安全脱敏门禁（支持本地可选私有规则表）
├── roles/
│   ├── super/AGENTS.md           # 通用 Super 总控系统指令模板
│   └── worker/AGENTS.md          # 通用 Thread 执行者系统指令模板
├── templates/
│   ├── workspace/                # 新工作区空壳模板（.gitignore/super.json/context/AGENTS.local.md）
│   ├── systemd/                  # Linux systemd --user 模板（herdr-super-{web,sync,lark-gateway,lark-bridge}）
│   └── launchd/                  # macOS LaunchAgent 模板（com.herdr-super.{web,sync,lark-gateway,lark-bridge}）
├── docs/                         # 架构图、Lark Gateway 解耦指南、渠道规范、迁移指南
├── tests/                        # Python 离线单元测试
├── super.example.json            # 工作区配置范例
└── Makefile                      # build / build-all / test / sanitize / check
```

### 个人 Workspace 仓（`$SUPER_HOME`，私有目录，永不入 Engine 仓）

建议在 `$SUPER_HOME` 内独立 `git init` 建立私有仓库：纳入 `super.json`、`context/`、`roles/*/AGENTS.local.md` 与 `.gitignore`，自动忽略运行态 `state/`、`threads/`、`jobs/`、`team.jsonl`、`bin/`。

---

## 核心命令速查表

### `team`（编排与生命周期）

| 命令 | 作用 |
| --- | --- |
| `team init [dir]` | 初始化 Workspace 目录、`.gitignore`、`super.json`、`context/` 与 `AGENTS.local.md` 模板（永不覆盖已有文件） |
| `team up [--fresh]` | 启动 Super pane；默认自动 `--resume` 续回 `state/super-session.json`，`--fresh` 新开会话 |
| `team run <tNNN> --cwd <目录> [--level deep\|fast] [--kind agy\|claude] [--stdin]` | 打开或复用同名 Thread 执行 pane，投递任务并标为进行中 |
| `team say <tNNN> <消息> \| --stdin` | 将追问原文投递给指定 Thread pane，刷新 `turn_started` 并置为进行中 |
| `team close <tNNN> ...` | 关闭指定 Thread 的执行 pane（幂等） |
| `team watch [--stale 分钟] [--notify]` | 巡检活跃执行窗与轨迹同步守护存活；二次采样防抖，`--notify` 有新异常才提醒 Super |
| `team job <名字> <消息> [--cwd 目录] [--model 模型]` | 无头（headless）调用轻量模型，同名自动续聊；支持 `@文件` 读取输入 |
| `team ask <名字> <消息\|@文件> [--no-read]` | 向指定 pane 投递消息（发往 `super` 时经 `super-prompt.lock` 串行排队并等空闲） |
| `team peek <名字> [--lines N]` / `team ls` / `team down` | 查看屏幕、列出成员、关闭管理窗 |

### `panel` & `panel-deliver`（看板与收件箱）

| 命令 | 作用 |
| --- | --- |
| `panel new / update / note <id>` | 创建/更新 Thread 或追加消息（仅 Super 调用）；长文本用 `--stdin` / `--json-stdin` / `--draft-file` |
| `panel ls / show <id> [--output [m-id]]` / `panel pin` / `panel working <id> on\|off` | 列表、详情（含查看 Worker 完整输出 `thread_to_super`）、置顶与状态管理 |
| `panel export <id> [--format md\|json] [--scope all\|visible] [--output <path>]` | 导出指定 Thread 完整四角色记录或仅可见对话（Markdown / JSON） |
| `panel use [<id> \| --none]` | 切换当前工作 Thread，决定本轮 Super 回复落入哪条事项 |
| `panel inbox add --stdin [--auto-append]` / `panel inbox ls` | 外部渠道事件唯一写入与查看入口 |
| `panel-deliver <tNNN> <m-id>` | 串行排队将看板用户回复投递给 Super，失败时记录 `delivery_error` 供一键重试 |

### `herdr-super-web`（统一 Web 看板 + `/terminal` 网页终端）

| 参数 / 环境变量 | 作用 |
| --- | --- |
| `--super-home <dir>` / `SUPER_HOME` | 工作区根目录（默认 `~/super`，同时兼容 `SUPER_DIR`） |
| `--listen <addr>` | 监听地址（默认 `127.0.0.1:7682`） |
| `--auth none\|local\|form` | 鉴权模式：`local`（回环放行）、`form`（密码登录会话，配合 `--credential-file` 与 `--session-key-file`，兼容旧 `herdr_tty_session` Cookie 免重登）、`none`（仅受信任反代后） |
| `--terminal` | 启用内置 `/terminal` 网页终端（托管 `ttyd` + `herdr` 持久会话） |
| `--herdr-session <name>` / `--cwd <dir>` | 指定 `/terminal` 附着的 `herdr` 会话名与默认工作目录 |
| `--tls-cert` / `--tls-key` | 可选直出 HTTPS 证书与私钥（支持自动热重载） |
| `--file-browser-root <dir>` / `SUPER_FILE_BROWSER_ROOT` | 覆盖 File Browser `..` 向上导航的安全根目录边界（默认 `$HOME`，严格禁止敏感凭据目录与 symlink 越界） |
| `--no-deliver` / `SUPER_NO_DELIVER=1` | 禁用看板消息向 `Super` 的自动投递，用于测试/演示沙盒；当 `--super-home` 指向临时 `/tmp` 工作区时亦自动隔离防误投递 |
| `HERDR_NO_HOST_DISCOVERY=1` | 禁用宿主机 `herdr` 会话与引擎自动探测，配合 `--no-deliver` 实现临时沙盒与生产环境的完全隔离 |

---

## 三种部署拓扑（含可选 Lark Gateway）

1. **纯 Mac 单机**：在 macOS 上通过 `launchd` 运行 `com.herdr-super.{web,sync}`，按需启用 `com.herdr-super.lark-gateway`（`bridge.transport = "direct"`）连接本机运行在 `127.0.0.1:8766` 的 [`https://github.com/xhzq233/LarkAgentX`](https://github.com/xhzq233/LarkAgentX) Bridge。
2. **纯 Linux 单机**：在 Linux 上通过 `systemd --user` 运行 `herdr-super-{web,sync}`，按需启用 `herdr-super-lark-gateway`（`bridge.transport = "direct"`）连接本机 Bridge。
3. **Linux + Mac 跨机分离**：Linux 运行 `herdr-super-{web,sync,lark-gateway}`（配置 `bridge.transport = "ssh_tunnel"` 与 `ssh.host`），Mac 仅运行轻量 zero-LLM [`https://github.com/xhzq233/LarkAgentX`](https://github.com/xhzq233/LarkAgentX) Bridge（`127.0.0.1:8766`），由 `herdr-super-lark-gateway` 内置自动重连 SSH 隧道完成安全解耦。

完整配置与协议细节见 [`docs/lark-gateway.md`](docs/lark-gateway.md)。

---

## 后台服务部署指南

`./scripts/install.sh` 会自动检测系统并渲染全部模板（**绝不自动启动服务**）：

### Linux（`systemd --user`）

模板位于 `templates/systemd/`，渲染至 `~/.config/systemd/user/`：

```bash
systemctl --user daemon-reload
systemctl --user enable --now herdr-super-web.service
systemctl --user enable --now herdr-super-sync.service

# 可选：在 $SUPER_HOME/super.json 设置 lark_gateway.enabled=true 后启用
systemctl --user enable --now herdr-super-lark-gateway.service

# 查看状态与日志
systemctl --user status herdr-super-web.service herdr-super-sync.service herdr-super-lark-gateway.service
journalctl --user -u herdr-super-web -f
```

> `herdr-super-web.service` 默认配置 `KillMode=process`，确保重启 Web 服务时绝不会误杀常驻 `herdr server` 或活跃执行窗。

### macOS（`launchd`）

模板位于 `templates/launchd/`，渲染至 `~/Library/LaunchAgents/`：

```bash
launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/com.herdr-super.web.plist
launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/com.herdr-super.sync.plist
# 可选：
launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/com.herdr-super.lark-gateway.plist
```

---

## 进阶文档

- **Lark Gateway 与 Bridge 协议/三种部署拓扑**：[`docs/lark-gateway.md`](docs/lark-gateway.md)
- **通用外部渠道扩展规范**：[`docs/channels.md`](docs/channels.md)
- **迁移与 v2 一键切换/回滚指南（`scripts/cutover-v2.sh`）**：[`docs/migration.md`](docs/migration.md)
- **系统架构图**：[`docs/architecture.html`](docs/architecture.html)

---

## 开源许可

本项目采用 [MIT License](LICENSE)。所有第三方组件与许可清单见 [THIRD_PARTY.md](THIRD_PARTY.md)。
