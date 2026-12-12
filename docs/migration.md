# 迁移与 v2 升级指南

本指南包含两部分：
- **第一部分（第一～四节）**：从旧版单目录 `$HOME/super` 平滑迁移到 **Engine / Workspace 分离架构**（`scripts/migrate-from-legacy.sh`）；
- **第二部分（第五节）**：从 **v1 单文件存储** 一键原子切换到 **v2 拆分 `messages.json` 存储 + 四角色消息模型 + 无头 AGY `-p` Worker**（`scripts/cutover-v2.sh`）。

两部分均遵循**绝不触碰运行中的 `herdr` / `super` pane、默认 `--dry-run`、支持一键回滚**的安全原则。

---

## 升级已有工作区的 CLI 配置

升级前保留 `super.json` 和会话目录，核对 `super.kind`、`super.model`、`default_worker_kind` 与 `levels`。支持的类型为 `agy`、`claude`、`codex`，可按[配置说明](../README.md#配置-super-和-worker)设置 `disabled_kinds`。安装脚本保留已有配置。若默认类型已不受支持，请改为可用类型，并同步修正模型。用 `team run --help` 和 `team up --help` 检查实际可用项。

无需批量改写旧卡片或删除任何 CLI 会话文件。`panel show t001 --all` 可查看历史，`team run t001 --kind codex --prompt "背景和本轮目标"` 在原卡片开新会话。引擎无法再续接已移除类型的原生会话，原 CLI 及数据是否仍可直接使用取决于本机安装和会话文件。只禁用某种 CLI 时，正在执行的任务仍能收尾。

更新代码后重新构建看板并按部署方式重启看板和同步服务，让常驻进程识别 Codex 及其自动汇报。日常只改 `disabled_kinds` 无需重启服务。

## 一、架构对比：迁移前后发生了什么变化

| 维度 | 旧单目录模式（`$HOME/super`） | 新分离模式（`herdr-super` Engine + `$SUPER_HOME` Workspace） |
| --- | --- | --- |
| **代码位置** | `bin/`、`scripts/`、`roles/` 与私有数据混在同一目录 | 通用引擎代码独立在 `$ENGINE_DIR`（如 `~/dev/herdr-super`），可随时升级或分享 |
| **运行态数据** | `$HOME/super/{state,threads,jobs,context}/` | **完全留在原位** `$HOME/super/`（作为私有 `$SUPER_HOME`） |
| **个性化配置** | 硬编码在 `bin/team`、`bin/panel` 与 `service` 文件中 | 集中到 `$HOME/super/super.json` 与 `$HOME/super/AGENTS.local.md` |
| **旧路径兼容** | 外部 cron / statusline / hook 直接调 `$HOME/super/bin/*` | 由薄 exec wrapper 自动注入 `SUPER_HOME` 并委托给 `$ENGINE_DIR` |
| **Web 看板** | 内嵌在旧反代网关 / 上游 Web 终端中 | 独立零依赖 Go 二进制 `herdr-super-web`（兼容别名 `super-web`），支持独立运行、内置 `/terminal` 或挂在反代之后 |

```text
┌──────────────────────────────────────────────────────────┐
│  Engine 仓 ($ENGINE_DIR, e.g. ~/dev/herdr-super)         │
│    bin/{team,panel,panel-deliver,super-web}              │
│    scripts/{super-trajectory-sync.py,claude-stop-hook.py}│
│    templates/super/AGENTS.md        (Super 通用基线)      │
└──────────────────────────▲───────────────────────────────┘
                           │ 薄 exec wrapper (自动注入 SUPER_HOME)
┌──────────────────────────┴───────────────────────────────┐
│  私有 Workspace ($SUPER_HOME, 保留原 $HOME/super 不动)    │
│    super.json                       (本机/模型/会话配置)  │
│    AGENTS.local.md                  (Super 私有规则叠加) │
│    state/threads.json · threads/tNNN.d/ · context/ · jobs/│
└──────────────────────────────────────────────────────────┘
```

---

## 二、为什么可以做到「零中断」

1. **运行态文件原位不动**：`state/threads.json`、`state/super-session.json`、`state/active-thread.json`、`threads/tNNN.d/`、`context/`、`jobs/` 全部保留在 `$HOME/super` 原路径，不做任何搬移或格式破坏。
2. **活跃 `herdr` 会话不碰**：迁移脚本绝不停止、重启或向运行中的 `herdr`、`super` pane 及正在执行的 `tNNN` Worker pane 发送任何信号。
3. **全局外部引用无缝续命**：你的 `crontab`、状态栏 hook、外部插件等仍然可以直接调用 `$HOME/super/bin/{team,panel,panel-deliver}` 或 `python3 $HOME/super/scripts/claude-stop-hook.py`——迁移后的薄 Python wrapper 同时支持直接执行与 `python3 <script>` 调用，并自动注入 `SUPER_HOME`。
4. **守护切换完全由你掌控**：迁移脚本只渲染新的用户服务文件，**不会擅自执行 `systemctl --user restart`**，方便你在核对 `super.json` 与 `AGENTS.local.md` 后选择合适时机手动平滑重启。

---

## 三、分步切换步骤

以下示例假设 Engine 仓库克隆在 `~/dev/herdr-super`，旧工作区位于 `$HOME/super`。

### 步骤 1：校验新 Engine 仓测试与构建

```bash
cd ~/dev/herdr-super

# 跑完 Python / Go / JS 测试与脱敏扫描
make check

# 编译独立 Web 看板二进制 -> bin/super-web
make build
```

### 步骤 2：`--dry-run` 无副作用演练

`scripts/migrate-from-legacy.sh` **默认以 `--dry-run` 运行**，只检查环境并打印完整操作计划，绝不修改任何文件：

```bash
./scripts/migrate-from-legacy.sh \
  --legacy-home "$HOME/super" \
  --engine-dir "$HOME/dev/herdr-super"
```

核对输出中的以下确认项：
- 检测到的运行中 `herdr` 进程将保持 `UNTOUCHED`；
- `state/threads.json`、`threads/`、`context/` 标记为 `[keep]`，并预览 `jobs/rendered/AGENTS.md` 和工作区入口的处理方式。
- 待备份与替换为薄 wrapper 的 5 个核心入口：`bin/team`、`bin/panel`、`bin/panel-deliver`、`scripts/super-trajectory-sync.py`、`scripts/claude-stop-hook.py`；
- 备份目录路径：`$HOME/super/.migration-backup-<YYYYMMDD-HHMMSS>/`。

### 步骤 3：生成与核对个人 `super.json` 与 `AGENTS.local.md`

正式切换前（或切换后重启守护前），准备两项工作区私有配置：

1. **提取私有提示词到 `AGENTS.local.md`**
   - 初始化、迁移和启动 Super 时，根目录已有的 `AGENTS.local.md` 优先。若它不存在，引擎会从旧的 `roles/super/AGENTS.local.md` 迁入私有规则。普通文件在根目录使用独立的 `0600` 副本。只有一个文件名的旧文件会在复制成功后移除，手写入口仍指向旧文件时则保留原路径并通过软链接引用。
   - 如果旧文件还有其他硬链接，预览和执行会显示 `Copy`。旧路径和所有硬链接保持原样，根目录副本与原文件可以分别编辑。后续启动只加载根目录副本。
   - 如果旧文件、`roles/` 或 `roles/super/` 是软链接，根目录只创建指向旧路径的相对软链接。共享源文件留在原处，回滚只移除本次创建的链接。编辑前请核对链接目标，修改共享文件会影响其他工作区。
   - 旧的 `roles/super/AGENTS.md` 不再覆盖引擎基线。请将其中需要保留的私有段落整理到根目录的 `AGENTS.local.md`，避免复制通用规则。
   - 每次启动 Super 都会将引擎基线、私有规则和 `context_files` 入口依次写入 `jobs/rendered/AGENTS.md`，工作区 `AGENTS.md` 通过相对软链接指向它。引擎只会更新直接指向当前或旧版渲染文件的链接。已有普通文件、自定义链接（例如 `AGENTS.md -> private.md`）以及自定义断链都会原样保留，CLI 继续使用该入口。要改用自动合成，请先提取私有规则，再将原入口另行归档并重新启动。

2. **核对 `$HOME/super/super.json`**（`--apply` 会在文件不存在时从 `super.example.json` 自动生成，已有则保留）：
   - `local_machine`：填你原来在 `threads.json` meta 里使用的本机名（保持已有 Thread 的本地/远端判定一致）。
   - `herdr_session`：若多会话共存，填入你现有的 `herdr` 会话名；单会话留空自动发现即可。
   - `super` 与 `levels`：按你的账号可用模型填写 `deep` / `fast` 配置。
   - `board.extra_context_keys` / `board.extra_image_roots` / `inbox.legacy_dirs`：若你启用了外部渠道插件，按 [`docs/channels.md`](channels.md) 补齐对应键与目录。

### 步骤 4：执行 `--apply` 并手动切换守护

确认 `--dry-run` 计划无误后，显式传入 `--apply` 执行切换：

```bash
./scripts/migrate-from-legacy.sh \
  --legacy-home "$HOME/super" \
  --engine-dir "$HOME/dev/herdr-super" \
  --apply
```

执行完成后，先做只读自检，再手动平滑重启轨迹同步守护：

```bash
# 1) 只读验证薄 wrapper 能正确读取原看板与活跃 pane
"$HOME/super/bin/panel" ls
"$HOME/super/bin/team" ls

# 2) Linux systemd --user 重载并重启轨迹同步守护
systemctl --user daemon-reload
systemctl --user restart super-trajectory-sync.service
systemctl --user status super-trajectory-sync.service
journalctl --user -u super-trajectory-sync -n 50 --no-pager

# macOS launchd 重载示例：
# launchctl bootout "gui/$(id -u)" ~/Library/LaunchAgents/com.herdr-super.trajectory-sync.plist 2>/dev/null || true
# launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/com.herdr-super.trajectory-sync.plist
```

### 步骤 5：验收清单与一键回滚方案

#### 验收清单

- [ ] `"$HOME/super/bin/panel" ls` 正常展示全部既有 Thread 与未读计数；
- [ ] `"$HOME/super/bin/team" ls` 正常识别正在运行的 `super` 与各 `tNNN` pane；
- [ ] `super-trajectory-sync` 日志无报错，在终端或看板发送一轮测试消息能正常上板；
- [ ] 若启用了 `super-web`，打开网页能看到所有历史 Thread、报告卡片与附件图片。

#### 一键回滚

回滚会还原脚本、服务文件、渲染文件和原来的入口软链接。新生成的 `super.json` 会移至备份目录保留。

两个迁移脚本对私有规则使用相同的回滚逻辑。迁走的普通文件会恢复到旧路径，根目录中的手工编辑会保留。多硬链接的原件始终留在原处，回滚只清理本次创建且未修改的副本。编辑、替换或调整过权限的副本会保留。通过其他硬链接对原件做的修改也会保留。

```bash
./scripts/migrate-from-legacy.sh \
  --rollback "$HOME/super/.migration-backup-<YYYYMMDD-HHMMSS>"

# 回滚后按需手动重启原服务：
systemctl --user daemon-reload
systemctl --user restart super-trajectory-sync.service
```

---

## 四、将 `super-web` 挂载到反向代理（保留单域名 / 单 Cookie / 单 PWA 体验）

如果你原本通过旧反代网关 / 上游 Web 终端（或 Caddy / Nginx）在同一个 HTTPS 域名与登录 Cookie 下同时使用 Web 终端（`/`）与 Super 看板（`/_super/`），可以让 `super-web` 仅监听本机回环并关闭自身登录页，交由上层反代统一鉴权与终结 TLS：

### 1. 启动反代模式下的 `super-web`

```bash
SUPER_HOME="$HOME/super" ~/dev/herdr-super/bin/super-web \
  --listen 127.0.0.1:7682 \
  --base-path /_super \
  --terminal-url / \
  --auth none
```

> **安全提醒**：使用 `--auth none` 时，**务必**保持 `--listen 127.0.0.1:<port>`（仅本机回环可达），绝对不要绑定 `0.0.0.0` 直接暴露在公网或局域网中！

如果通过 `systemd --user` 管理，只需在 `~/.config/systemd/user/super-web.service` 的 `ExecStart` 追加 `--base-path /_super --terminal-url / --auth none` 并重载重启即可。

### 2. 上层反向代理配置示例

#### 方式 A：上游 Web 终端 / 自定义反代网关

如果你的上游 Web 终端或反代网关支持自定义子路径上游，直接指向本地 `super-web`（具体参数名以你的网关实现为准）：

```bash
# 示例：将 /_super/* 代理至本地 super-web（127.0.0.1:7682）
your-upstream-gateway --super-upstream http://127.0.0.1:7682 ...
```

这样既保留原有的单域名、单登录 Cookie、顶栏跳转与统一 PWA 入口，又能直接享受 `herdr-super` 单仓同步演进的 `herdr-super-web` 新特性（或直接使用 `herdr-super-web --terminal` 内置 `/terminal`，彻底去掉上层反代）。

#### 方式 B：Caddy 反向代理

```caddyfile
terminal.example.com {
    # 在此处启用你的统一鉴权层（如 forward_auth / basicauth / OIDC）

    handle /_super* {
        reverse_proxy 127.0.0.1:7682 {
            header_up X-Forwarded-Proto {scheme}
            header_up X-Forwarded-Host {host}
        }
    }

    handle {
        reverse_proxy 127.0.0.1:7681
    }
}
```

#### 方式 C：Nginx 反向代理

```nginx
location /_super/ {
    proxy_pass http://127.0.0.1:7682/_super/;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    # 允许上传截图附件，并给流式/投递请求留足超时
    client_max_body_size 25m;
    proxy_read_timeout 360s;
    proxy_buffering off;
}
```

---

## 五、升级到 v2：拆分 `messages.json` 存储、四角色模型与无头 AGY `-p` Worker

### 1. v2 核心变化

| 维度 | v1 | v2（Clean Cutover，无双模回退） |
| --- | --- | --- |
| **存储结构** | `state/threads.json` 内嵌全部 `threads[].messages` | `state/threads.json`（`version: 2`）仅存轻量 Thread 索引与缓存统计（`msg_count`、`total_msg_count`、`unread_count`、`first_unread_id`、`latest_msg_id`、`preview`、`pending_count`、`failed_count`、`has_draft`），零内嵌 `messages`；全量消息独立存于 `threads/<tid>.d/messages.json`（`version: 1`，独立 `.lock` 原子写，严格按 `threads.json.lock` → `messages.json.lock` 顺序加锁） |
| **四角色消息模型** | 仅可见消息 + `reports.md` 文本追加 | 统一记录在 `messages.json`：对话可见角色 `user` / `incoming`（输入）与 `super`（Super 回复），叠加内部编排角色 `super_to_thread`（Super 派单/追问）与 `thread_to_super`（Thread 汇报输出）；短回报（`< 5` 非空行且 `≤ 1200` 字）直接内联给 Super，长回报推送 `panel show <tid> --output [m-id]`。历史 `reports.md` / `last-report.md` 只读保留在磁盘不动 |
| **记录导出** | 无统一导出 | CLI 提供 `panel export <tid> [--format md\|json] [--scope all\|visible] [--output <path>]`；`herdr-super-web` 后端保留 `/api/threads/{id}/export` 导出接口，看板界面支持切换「仅对话 / 全部记录」 |
| **AGY Worker 执行** | 交互式 PTY pane + 抓屏/轮询 | 无头运行，AGY 1.5.28 起优先使用 ACP，旧版或初始化不兼容时回退到 `-p`。原有 print 进程保持到本轮结束。会话 ID 继续用于续聊，进度仍写入 `agy-progress.log` 和 `agy-worker.json`，完结写入 `thread_to_super`。执行中纠偏见 [追问与纠偏](../README.md#追问与纠偏)。 |

### 2. 一键原子切换（`scripts/cutover-v2.sh`）

`scripts/cutover-v2.sh` **默认以 `--dry-run` 运行**（零文件修改、零服务变动），且全程显式检查并**绝不停止或触碰 `herdr` 与任何活跃 pane**。

#### 第一步：无副作用演练（或先在 `/tmp` 副本演练）

```bash
cd ~/dev/herdr-super

# 1) 只读预览：检查检测到的用户服务、备份路径、索引瘦身预估与 Super 提示词渲染位置
./scripts/cutover-v2.sh --super-home "$HOME/super"

# 2) 可选：在 /tmp 副本上完整演练 --apply 与 --rollback（加 --skip-services 不碰任何系统服务）
cp -a "$HOME/super" /tmp/super-staging
./scripts/cutover-v2.sh --super-home /tmp/super-staging --skip-services --apply
./scripts/cutover-v2.sh --rollback /tmp/super-staging/.v2-backup-<YYYYMMDD-HHMMSS> --skip-services
rm -rf /tmp/super-staging
```

#### 第二步：正式一键切换（`--apply`）

```bash
./scripts/cutover-v2.sh \
  --super-home "$HOME/super" \
  --build \
  --health-url http://127.0.0.1:7682 \
  --apply
```

`--apply` 会按顺序自动执行：
1. 检测用户服务（Linux `systemd --user` 的 `herdr-super-{web,sync,lark-gateway}`；macOS `launchd` 的 `com.herdr-super.*`），并显式确认不触碰 `herdr`；
2. 优雅停止相关用户服务；
3. 在 `$SUPER_HOME/.v2-backup-<YYYYMMDD-HHMMSS>/` 创建完整备份（完整拷贝 `state/`、`jobs/rendered/`、已有 `messages.json`，并在 `manifest.json` 记录新建 `messages.json` 的 Thread 清单）；
4. 执行幂等迁移与全量校验：`python3 scripts/migrate-v2-messages.py --super-home "$SUPER_HOME" --apply --verify`；
5. 通过 `super_config.ensure_super_prompt` 更新 `jobs/rendered/AGENTS.md` 和工作区入口软链接，保留手写文件和自定义链接；
6. 校验（或配合 `--build` 编译）`bin/herdr-super-web`；
7. 启动服务并执行健康检查（服务存活、`bin/panel ls`、可选 `--health-url` 探测 `/api/counts`）。

任何步骤失败时，脚本会在 stderr 直接打印精确的 `--rollback <backup_dir>` 恢复命令。

#### 第三步：单独校验或一键回滚

```bash
# 随时只读校验 v2 索引与所有 threads/<tid>.d/messages.json 一致性
python3 scripts/migrate-v2-messages.py --super-home "$HOME/super" --verify

# 一键回滚：停服务 -> 逐字节还原 state/ 与 jobs/rendered/ -> 移除本次新建的 messages.json（绝不删用户产物与历史 reports.md）-> 重启服务
./scripts/cutover-v2.sh --rollback "$HOME/super/.v2-backup-<YYYYMMDD-HHMMSS>"
```
