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
- **Worker 执行方式**包括 AGY 无头后台进程和 Herdr 原生的 Claude、Codex 热窗。每轮回复自动写回看板并通知 Super。
- **上下文与会话全落本地私有目录**：`~/super` 独立存放 Super 上下文（`AGENTS.local.md` / `context/`）与全部会话记录（`state/threads.json` + `threads/tNNN.d/messages.json` + `session_id` 断线续聊），与 MIT 开源引擎仓彻底解耦。
- **看板 + 终端合一**：单二进制同时提供 `/` 看板与 `/terminal`（内置 `ttyd`），统一鉴权与 TLS 热载，零反代套娃。
- **全端顺手交互**：桌面右键、触屏左滑、iPadOS/iOS 换行发送、安全沙盒 File Browser、服务端 `?w=` 缩略图与流式上传、MD/JSON 全量导出。
- **文件附件**：在回复或新建卡片时点回形针、拖放或粘贴文件。每条最多 9 个文件，每个不超过 20 MB。PNG、JPEG、WebP、GIF 保留图片预览，其他文件以文件名链接发送。Super 收到本机绝对路径，可转交本机 Worker 读取。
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

> 运行需要 `herdr`、`python3`（3.9+）和选用的 CLI（`agy`、`claude` 或 `codex`）。按需安装 Go 1.23+ 和 `ttyd`。常驻运行直接启用 `install.sh` 渲染的 `systemd --user` 或 `launchd` 模板。

每次启动 Super 时，引擎依次合并 `templates/super/AGENTS.md`、`$SUPER_HOME/AGENTS.local.md` 和已配置的上下文入口，写入 `$SUPER_HOME/jobs/rendered/AGENTS.md`。各 CLI 从工作区根目录的 `AGENTS.md` 软链接加载。已有同名普通文件或自定义软链接会保留并优先使用。私有规则只写在工作区的 `AGENTS.local.md`，旧工作区请参考[迁移指南](docs/migration.md)。

## Super 回复归属

看板回复和 Worker 汇报会自动把 Super 的最终答复写回来源卡片。同步按完成事件对应的轮次读取输入和回复，即使下一轮已开始也按各自记录回流。终端直聊默认留在终端。本轮确需改投时可用 `panel use <Thread ID>`，用 `panel use --none` 可取消上板，`panel new --ingest` 会选中新建卡片。

## 追问与纠偏

用 `team say t001 "先停下改动，只汇报排查结果"` 向同一个 Worker 发送补充指令。空闲时续聊，执行中的行为取决于 CLI。

- AGY 1.5.28 及以上优先用 ACP。在同一进程、同一会话内追加提示，正在执行的工具可能继续完成。旧版本或 ACP 初始化不兼容时使用 print 模式，忙时拒收。已发出任务后不会换通道重发。
- AGY ACP 必须配置 Stop Hook。运行 `python3 scripts/agy-stop.py --config`，把输出的顶层组并入 `~/.gemini/config/hooks.json`，保留已有组。仅 Super 启动的 ACP 进程设置 `HERDR_AGY_STOP`。后台等待时仅更新该路最新进度，点击卡片详情右上角的 Worker 菜单查看每路摘要和更新时间，也可用 `team ls tNNN` 或 `team peek tNNN` 查看。需要立即拍板时，Worker 以 `【需要决策】` 开头明确提问，Super 才会收到中途通知。`team watch --notify` 的静默告警保持独立。仅完全空闲的 Stop 可确认完成，正文取自本轮会话记录。Stop 按进程专属通道和会话 ID 归属，不比较输入正文。派单和每次纠偏前记录会话文件位置，仅取此后新输入对应的完整答复。仅收到 end_turn 时报告缺失 Stop，不以静默时长判断成功。
- Claude 热窗先正常入队。普通文本投递前输入框为空、投递后能确认同一工作窗口出现新队列时，发送默认的 Send Now 快捷键 `Ctrl+X Ctrl+S`。可后台运行的工具能继续工作，生成中的回复或只能在前台执行的工具可能被中断。自定义快捷键、界面差异或窗口状态变化时可能仍需等待队列。
- Codex 使用 Herdr 原生 TUI。忙时 `team say` 通过 `herdr agent prompt` 提交 Steer，模型在可接收新输入时处理，已经启动的工具可能继续运行。空闲时直接复用窗口。发给 Super 的消息仍等空闲。

Codex 每轮结束调用启动参数指定的 `notify`，由 `lib/codex_worker.py` 核对线程、窗口、启动标识、会话和输入，过滤标题生成通知，按原生 turn ID 去重。结果写入原卡片的内部消息后，由现有同步服务排队通知 Super。无需给每个窗口加监听进程，也不用改全局 Hook。

- 关闭热窗用 `team close t001`。再次 `team say` 或 `team run` 会尝试按保存的会话 ID 恢复。需从头开始时用 `team run t001 --fresh`。旧版 `codex exec` 任务继续运行和回流，完工后再续聊即可迁到 TUI。
- `team run` 首次派单和续接都投递 `tNNN: 原文`，远端任务在正文后附 SSH 提示。`team say` 直投原文。
- 直接中断、异常退出或通知启动失败可能没有完工事件。`team watch` 会提示缺失的汇报并清理已消失的窗口状态，用 `team peek t001` 核实后再决定是否续聊。首次完工前关窗时，仅在本地索引能唯一匹配首条输入时恢复会话。
- 更新旧部署时需让 `herdr-super-sync` 加载新版脚本以接收 `codex-pty` 事件，无需切换 Super。

投递成功只说明已向 CLI 发送指令。用 `team peek t001` 核对执行情况。`team close` 取消任务，`team run --replace` 替换执行进程，纠偏不会自动执行这两项操作。

### 同卡并行

默认 Worker 沿用历史命令和会话。需要多人分工时，Super 给同一 Thread 的每路取一个唯一名称，同名再次 run 会尝试续接。名称以小写字母开头，可含小写字母、数字、下划线和连字符，最多 24 位。default 代表默认路。

~~~sh
team run t001 --name audio --kind claude --level fast --cwd ./audio --prompt "检查音频资源"
team run t001 --name movement --kind codex --level deep --cwd ./game --prompt "检查移动逻辑"
team ls t001
team peek t001
team peek t001 --name movement
team say t001 --name audio "还有哪些资源缺失？"
team close t001 --name audio
team close t001 --all
~~~

省略名称的 run、say、close 仅操作默认路。多路时 peek 展示整卡进度。关闭保留会话记录，Done 回收各路空闲热窗，忙路完成后再回收。各路独立应用上面的续接、纠偏和异常处理规则。派单前缀统一为 tNNN:，通知带来源，例如【t001·audio·汇报】。单默认路保留旧格式。用 panel show t001 --all 查编排记录。

Super 直接调度和汇总。各路不共享模型上下文，工作目录相同时仍能改到同一批文件，请划分写入范围或使用独立 worktree。默认路保留原 meta 字段，命名路写入 meta.workers，消息仍按卡统一编号。

## 配置 Super 和 Worker

新工作区的 Super 和新 Worker 都默认使用 `agy`。修改 `$SUPER_HOME/super.json` 中对应字段即可调整，保留文件里的其他设置。下例以 Codex 为默认值，只禁用 Claude。

```json
{
  "super": {"kind": "codex", "model": "gpt-6.3-astra", "effort": ""},
  "default_worker_kind": "codex",
  "disabled_kinds": ["claude"]
}
```

- `disabled_kinds` 同时作用于 Super 和 Worker，可填 `agy`、`claude`、`codex`。省略或设为 `[]` 启用全部。别名、未知值、非数组或全部禁用都会阻止新启动和 Worker 续聊，直接修正文件即可恢复。`team job` 只使用 AGY，禁用后隐藏。
- 保存后下次 `team` 调用即生效。`team run --help`、`team up --help` 和 `team switch --help` 列出可用项。已运行的进程继续工作并正常回报，Super 下次启动时重新渲染指令。
- `levels` 必须是 JSON 对象，可参考 `super.example.json` 的 `deep` 和 `fast`。格式不正确时，帮助和 `team ls` 仍可用，依赖该配置的启动会停止。修正字段或删除它即可恢复默认档位。
- 复用热窗前会核对实际 CLI。类型不符或无法确认时，正文不会投递。用 `team ls` 核对旧窗，确认可以关闭后再用 `team run t001 --kind claude --replace --prompt "本轮目标"`。
- 需要用户决定的看板任务在原卡片提问，等待同卡片的文字回复。Codex Super 通过通用指令约束提问方式。不要依赖 `default_mode_request_user_input = false` 屏蔽异步提问工具。
- 新 Worker 用 `default_worker_kind`，旧 Thread 优先沿用原 CLI。默认值或历史类型不可用时，命令会停止并提示修改配置或明确指定 `--kind`，不会自动改派。`team run t001 --kind codex --prompt "继续排查，背景如下……"` 可沿用卡片并开启独立会话。跨 CLI 不能恢复原 CLI 上下文。此前被禁用的 CLI 重新启用后，若原会话绑定和文件仍在，同 CLI 可继续续聊。
- 可直接修正 `super.kind` 和模型。若确实要替换当前 Super，`team switch --kind codex` 会在成功启动后保存新选择。跨 CLI 必定新开会话。`team up` 在已有 Super 时不会自动替换。
- 看板 `GET /api/config` 返回 `enabled_kinds`。顶栏显示 Super 会话信息，已禁用的现存会话会标注限制。额度和账号管理独立于派单开关，切换 AGY 账号不会切换 Super 的 CLI。

## Super 状态栏

折叠栏和展开面板的上下文显示登记的 Super 会话，展开面板还提供各 CLI 的账号额度。`team up` 启动 AGY 或 Claude 时会配置会话专用的采集器，保留已有的终端状态栏命令。Codex 的上下文、窗口大小和额度都来自当前 Super 在 Herdr 中可见的终端状态栏。缺少的项目显示 `--`。AGY 和 Claude 的较久读数保留时间标记并停用告警颜色。

### 主屏幕 PWA 顶栏诊断

出现模糊时先截图，保持当前页面，长按左上角 S 图标约 1.2 秒。成功后记下 8 位编号，失败时可再次长按。仅主屏幕独立模式启用，普通点击不提交。当前页面在内存中保留最近 120 秒、最多 640 个采样点，页面重载会清空。页面可见时每 10 秒留一个基线，滚动和尺寸变化合并采样。只有长按才通过看板 API 的 `POST /diagnostics/top-edge` 提交。诊断不含聊天、输入、按键、链接、截图和设备标识。

报告在 `$SUPER_HOME/jobs/top-edge/`，按服务器接收时间（UTC）和编号命名，保留最近 20 份。登录主机后按提示编号查询，例如

```sh
id=0123abcd
cat "${SUPER_HOME:-$HOME/super}"/jobs/top-edge/*-"$id".json
```

`build` 依次为页面引用的 JS 和 CSS 内容哈希。样本时间 `at` 是设备 Unix 毫秒。坐标单位为 CSS 像素，`viewport` 为窗口宽高，`visual` 为可视区宽、高、左偏移、上偏移和缩放比例，`scroll` 为页面横纵、列表纵向、详情纵向滚动量。`shell`、`header`、`edge` 依次记录各元素的左、上、宽、高。另有色带背景色、透明度、裁剪方式、方向、前后台、编辑焦点与键盘布局推断。网页无法读出系统合成的模糊效果，需结合现场截图判断。

## AGY 账号槽位与 Usage

顶栏展开面板的 AGY Switch 提供账号槽位管理和实时额度采集，独立于 `disabled_kinds`。

- **槽位模型**：`<AGY_CLI_DIR>/accounts/<name>.token` 保存各槽位令牌，`<AGY_CLI_DIR>/antigravity-oauth-token` 是活动令牌，`accounts/.current` 标记当前槽位；切换时先把活动令牌回写当前槽位，再原子安装目标令牌（0600），并对 `accounts/.lock` 加锁。
- **实时 Usage**：每个槽位用独立临时 `HOME` 复制令牌后执行 `agy -p /usage --output-format json`（不触碰活动令牌/会话），并发采集、失败自动重试一次，结果按既有 `state/quota-cache.json` 白名单格式落盘，看板 `/api/quota` 与弹出层即时展示；刷新失败的槽位保留上次指标。
- **CLI**（`make build` 同时生成 `bin/agy-switch` 别名）：

```bash
herdr-super-web agy list                      # 列出槽位与当前标记
herdr-super-web agy usage [name] [--json] [--write-cache]
herdr-super-web agy switch <name> [--force]    # agy 运行中默认拦截，--force 可强切
herdr-super-web agy toggle [--force]          # 两个槽位间切换
herdr-super-web agy save <name>               # 保存当前登录为槽位
herdr-super-web agy new <name> [--force]      # 回写当前槽位并清空活动令牌，供重新登录
herdr-super-web agy rm <name>                 # 删除非活动槽位
```

- **Web API**（登录鉴权 + 同源校验）：`GET /api/agy/accounts`、`POST /api/agy/usage/refresh`（体 `{"slot":"..."}` 可选）、`POST /api/agy/switch`、`POST /api/agy/save`、`POST /api/agy/remove`；旧兼容前缀 `/_herdr/super/agy/*` 同样可用。
- **通用配置**（不内置任何个人路径/槽位名）：`SUPER_AGY_CLI_DIR` / `--agy-cli-dir`（默认 `$HOME/.gemini/antigravity-cli`，也可在 `super.json` 的 `agy.cli_dir` 配置）、`SUPER_AGY_BIN` / `--agy-bin`（默认 `agy`）；实时额度刷新仅通过 Web 按钮 / API / CLI 手动触发，不启用后台定时轮询。

## 参考

[`super.example.json`](super.example.json) · [`templates/`](templates/) · [飞书通道文档](docs/lark-gateway.md) · [`docs/channels.md`](docs/channels.md) · [`docs/migration.md`](docs/migration.md) · [`THIRD_PARTY.md`](THIRD_PARTY.md) · [MIT License](LICENSE)
