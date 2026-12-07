# 迁移与 v2 升级指南

本指南包含两部分：
- **第一部分（第一～四节）**：从旧版单目录 `$HOME/super` 平滑迁移到 **Engine / Workspace 分离架构**（`scripts/migrate-from-legacy.sh`）；
- **第二部分（第五节）**：从 **v1 单文件存储** 一键原子切换到 **v2 拆分 `messages.json` 存储 + 四角色消息模型 + 无头 AGY `-p` Worker**（`scripts/cutover-v2.sh`）。

两部分均遵循**绝不触碰运行中的 `herdr` / `super` pane、默认 `--dry-run`、支持一键回滚**的安全原则。

---

## 一、架构对比：迁移前后发生了什么变化

| 维度 | 旧单目录模式（`$HOME/super`） | 新分离模式（`herdr-super` Engine + `$SUPER_HOME` Workspace） |
| --- | --- | --- |
| **代码位置** | `bin/`、`scripts/`、`roles/` 与私有数据混在同一目录 | 通用引擎代码独立在 `$ENGINE_DIR`（如 `~/dev/herdr-super`），可随时升级或分享 |
| **运行态数据** | `$HOME/super/{state,threads,jobs,context}/` | **完全留在原位** `$HOME/super/`（作为私有 `$SUPER_HOME`） |
| **个性化配置** | 硬编码在 `bin/team`、`bin/panel` 与 `service` 文件中 | 集中到 `$HOME/super/super.json` 与 `roles/*/AGENTS.local.md` |
| **旧路径兼容** | 外部 cron / statusline / hook 直接调 `$HOME/super/bin/*` | 由薄 exec wrapper 自动注入 `SUPER_HOME` 并委托给 `$ENGINE_DIR` |
| **Web 看板** | 内嵌在旧反代网关 / 上游 Web 终端中 | 独立零依赖 Go 二进制 `herdr-super-web`（兼容别名 `super-web`），支持独立运行、内置 `/terminal` 或挂在反代之后 |

```text
┌──────────────────────────────────────────────────────────┐
│  Engine 仓 ($ENGINE_DIR, e.g. ~/dev/herdr-super)         │
│    bin/{team,panel,panel-deliver,super-web}              │
│    scripts/{super-trajectory-sync.py,claude-stop-hook.py}│
│    roles/{super,worker}/AGENTS.md   (通用基线)            │
└──────────────────────────▲───────────────────────────────┘
                           │ 薄 exec wrapper (自动注入 SUPER_HOME)
┌──────────────────────────┴───────────────────────────────┐
│  私有 Workspace ($SUPER_HOME, 保留原 $HOME/super 不动)    │
│    super.json                       (本机/模型/会话配置)  │
│    roles/{super,worker}/AGENTS.local.md (私有规则叠加)   │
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
- `state/threads.json`、`threads/`、`context/`、`jobs/` 全部标记为 `[keep]`；
- 待备份与替换为薄 wrapper 的 5 个核心入口：`bin/team`、`bin/panel`、`bin/panel-deliver`、`scripts/super-trajectory-sync.py`、`scripts/claude-stop-hook.py`；
- 备份目录路径：`$HOME/super/.migration-backup-<YYYYMMDD-HHMMSS>/`。

### 步骤 3：生成与核对个人 `super.json` 与 `AGENTS.local.md`

正式切换前（或切换后重启守护前），准备两项工作区私有配置：

1. **提取私有提示词到 `AGENTS.local.md`**
   - 将你原 `$HOME/super/roles/super/AGENTS.md` 中的个人规则（如项目表路径、远端 `<ssh-host>` 约定、外部渠道纪律）整理到 `$HOME/super/roles/super/AGENTS.local.md`。
   - 如有 Worker 补充约定，写入 `$HOME/super/roles/worker/AGENTS.local.md`。
   - **注意叠加优先级**：若工作区仍保留旧的 `$HOME/super/roles/<role>/AGENTS.md`，引擎会优先用它覆盖 Engine 仓的通用基线。建议拆分完私有段后将旧 `AGENTS.md` 归档或移除，以便后续同步享用 Engine 仓的通用基线更新（再自动叠加你的 `AGENTS.local.md`）。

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

如任何环节不符合预期，直接执行脚本提示的回滚命令，即可从备份清单精确还原原有脚本与服务文件（生成的 `super.json` 会被安全移至备份目录保留，不丢编辑内容）：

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
| **AGY Worker 执行** | 交互式 PTY pane + 抓屏/轮询 | `lib/agy_worker.py` 改为无头 `agy --output-format stream-json --dangerously-skip-permissions [--add-dir ...] [--resume <cid>] [--model ...] [--effort ...] -p <prompt>`：实时写入 `agy-progress.log` / `agy-worker.json`（`team peek` / `team ls` / `team watch` 可见），首条 `init` 即持久化 `conversation_id` 供续聊，完结原子写入 `thread_to_super` 并自动退出（0 残留内存）。Claude Worker 与交互式 Super pane 保持不变 |

### 2. 一键原子切换（`scripts/cutover-v2.sh`）

`scripts/cutover-v2.sh` **默认以 `--dry-run` 运行**（零文件修改、零服务变动），且全程显式检查并**绝不停止或触碰 `herdr` 与任何活跃 pane**。

#### 第一步：无副作用演练（或先在 `/tmp` 副本演练）

```bash
cd ~/dev/herdr-super

# 1) 只读预览：检查检测到的用户服务、备份路径、索引瘦身预估与角色重渲染目标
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
5. 通过 `super_config.prepare_role_dir` 重渲染 `jobs/rendered/roles/{super,worker}/AGENTS.md`；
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
