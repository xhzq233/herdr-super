# Lark Gateway 与 Bridge 解耦部署指南

`herdr-super` 内置纯 Python 3 标准库实现的可开关 **Lark Gateway** 模块（默认关闭：`lark_gateway.enabled = false`），用于把外部飞书消息通道与 Super 看板/调度引擎安全解耦对接。

> **开源许可边界**：`herdr-super` 主仓库保持 100% MIT 开源且零第三方 Python 依赖，**不内嵌**上游非 MIT 的飞书协议逆向代码。Bridge 传输层使用独立维护的 zero-LLM gateway-mode Fork（[`https://github.com/xhzq233/LarkAgentX`](https://github.com/xhzq233/LarkAgentX)），通过标准 HTTP/SSE Loopback 协议与 `herdr-super` 通信。

---

## 架构与解耦原则

```text
+---------------------------+        HTTP / SSE + Bearer Token        +-----------------------------------+
|  Lark Bridge (Fork)       | <=====================================> |  herdr-super-lark-gateway (Brain) |
|  (zero-LLM transport)     |   direct (127.0.0.1:8766)               |  - 事件去重 / 静默合并 (debounce) |
|  - 扫码登录 / 长连收发     |   OR ssh_tunnel (内置自动重连 SSH 隧道)  |  - /check-handled 已读/已回跳过   |
|  - /events /send /history |                                         |  - /ai 直达、群聊 @ 过滤、媒体落盘 |
|  - /check-handled /react  |                                         |  - 投递给 Super & bin/panel 看板   |
+---------------------------+                                         +-----------------------------------+
```

- **默认关闭**：未开启时 `herdr-super-lark-gateway` 启动后立即日志提示并正常退出（exit 0），零资源占用。
- **零侵入单仓切换**：仅改 `$SUPER_HOME/super.json` 中的 `lark_gateway.bridge.transport`，无需改一行代码即可在三种部署拓扑间切换。

---

## 三种部署拓扑

### 1. 纯 Mac 单机部署（`transport: "direct"`）

Super、Web 看板+终端、`herdr-super-lark-gateway` 与 LarkAgentX Fork Bridge 全部运行在同一台 macOS 上：

```json
{
  "lark_gateway": {
    "enabled": true,
    "state_dir": "~/.local/share/herdr-super/lark-gateway",
    "media_dir": "state/media",
    "bridge": {
      "repo": "https://github.com/xhzq233/LarkAgentX",
      "transport": "direct",
      "url": "http://127.0.0.1:8766",
      "token_file": "~/.local/share/herdr-super/lark-bridge/gateway.token"
    }
  }
}
```

### 2. 纯 Linux 单机部署（`transport: "direct"`）

与纯 Mac 相同，所有服务（含 Bridge）跑在同一台 Linux 主机上，用 `systemd --user` 管理 `herdr-super-web.service`、`herdr-super-sync.service`、`herdr-super-lark-gateway.service`（以及可选的 `herdr-super-lark-bridge.service`）。

### 3. Linux + Mac 跨机分离部署（`transport: "ssh_tunnel"`）

适合将重度编排与 Web 服务放在 Linux Devbox/云主机，而将飞书长连 Bridge 留在常开 Mac 上：

1. **Mac 端**拉取并运行轻量 zero-LLM Bridge（仅监听 `127.0.0.1:8766`，不暴露公网端口，启用 `gateway.token`）：
   ```bash
   git clone https://github.com/xhzq233/LarkAgentX.git
   cd LarkAgentX && python3 -m venv .venv && .venv/bin/pip install -e .
   .venv/bin/lark auth qr
   ./bin/start.sh gateway --caffeinate
   ```
2. **Linux 端**配置 `bridge.transport = "ssh_tunnel"`，将同一份 `gateway.token` 同步到 Linux（权限 `0600`）：
   ```json
   {
     "lark_gateway": {
       "enabled": true,
       "state_dir": "~/.local/share/herdr-super/lark-gateway",
       "media_dir": "state/media",
       "bridge": {
         "repo": "https://github.com/xhzq233/LarkAgentX",
         "transport": "ssh_tunnel",
         "token_file": "~/.local/share/herdr-super/lark-gateway/gateway.token",
         "ssh": {
           "host": "my-mac",
           "local_port": 18766,
           "remote_host": "127.0.0.1",
           "remote_port": 8766
         }
       }
     }
   }
   ```
3. 启动 `herdr-super-lark-gateway.service`：守护进程会自动拉起并看护 `ssh -N -L 127.0.0.1:18766:127.0.0.1:8766 <host>`，断线自动指数退避重连，无需额外维护独立 tunnel 服务。

---

## `lark-ctl` 常用命令

安装后 `bin/lark-ctl` 自动读取 `$SUPER_HOME/super.json`（可通过 `--super-home` 覆盖）：

```bash
# 只读健康检查（绝不向飞书发消息）
lark-ctl health --json

# 拉取指定会话历史（只读；真实话题带 [话题:<anchor>]，主会话引用带 [引用:<msg_id>]，普通消息无前缀）
lark-ctl history <chat_id> --limit 10 [--anchor <topic_root_id>] [--remote] [--download-media]

# 查看状态与待确认队列（只读）
lark-ctl status --probe --json
lark-ctl pending

# 发消息 / 表态（需符合工作区规则确认后再发）
# --root-id 回复到真实话题/子线程内；--quote-id 在主会话内引用回复（不进入子话题）
lark-ctl send-chat <chat_id> "收到，已处理。" [--root-id <topic_root_id>] [--quote-id <msg_id>] [--mention <uid:name>] [-m]
lark-ctl react <msg_id> OK [--delete]
```

---

## Bridge HTTP/SSE 接口契约

任何兼容下列 Loopback HTTP/SSE 协议的外部 Bridge（如用户的 `LarkAgentX` gateway-mode Fork，或自定义官方飞书 Bot Bridge）均可零改动接入 `herdr-super-lark-gateway`：

- **鉴权与绑定**：仅监听回环地址（如 `127.0.0.1:8766`），除 `GET /health` 外所有接口要求 `Authorization: Bearer <token>`（`0600` 文件存储）。
- **端点清单**：

| 方法与路径 | 说明 |
| --- | --- |
| `GET /health` | 返回 `{"ok": true, "boot_id": "...", "last_seq": 0, ...}` 健康与游标信息 |
| `GET /events?since=<seq>&boot_id=<id>` | SSE 实时事件流（新消息 / reaction 事件，含 `seq` 增量游标及 `is_thread` / `scope` / `anchor` / `quote_id`） |
| `GET /events/poll?since=<seq>&timeout=<sec>` | SSE 不可用时的长轮询兜底接口 |
| `POST /send` | 发送文本 / Markdown / 图文，支持 `chat_id`、`text`、`markdown`、`root_id`（话题/子线程回复）、`quote_id`（主会话引用回复）、`mentions`、`image_key`/`images` |
| `POST /self-chat` | 向自己会话发送私密提醒或 `/ai` 进度反馈 |
| `GET /history?chat_id=<id>&limit=<n>&anchor=<id>` | 拉取会话近期消息历史（只读，每条消息含 `is_thread` / `scope` / `anchor` / `quote_id` / `parent_id`） |
| `GET /message?msg_id=<id>&chat_id=<cid>` | 查询单条消息详情（含 `is_thread` / `scope` / `reply_to` 父消息与媒体元数据，只读） |
| `POST /check-handled` | 只读检查主人是否已读 / 已回复 / 已表态（供延迟合并后自动跳过） |
| `POST /media/upload` | 上传本地图片换取 `image_key` |
| `GET /media/download?key=<k>&msg_id=<id>&chat_id=<cid>` | 只读下载消息内图片字节流 |
| `POST /react` | 对指定消息添加或取消表情回复（`msg_id`、`emoji`、`delete`） |
| `POST /notify/macos` | 可选：在 Bridge 所在 Mac 上弹系统通知 |

- **话题与引用语义（`is_thread` / `quote_id` / `root_id`）**：
  - `is_thread: true`（`scope: "topic"`）仅用于话题群消息或普通群真实子话题回复，此时 `anchor` 为非空话题锚点，`POST /send` 传入 `root_id` 可回复至该话题。
  - `is_thread: false`（`scope: "chat"`）用于主会话普通消息、主会话引用回复及私聊消息，此时 `anchor` 为空，`parent_id` / `quote_id` / `reply_to` 保留引用关系；即使底层飞书协议携带 `root_id`，下游也不得将其视为话题锚点或写入 Thread `thread_key`/`root_id`。主会话引用回复请使用 `POST /send` 的 `quote_id`（而非 `root_id`）。
  - 对未输出 `is_thread`/`scope` 的旧版 Bridge，路由层按安全降级规则区分真实话题（话题群、负 `position` 子线程回复等）与普通群主会话引用（正 `position` 降级为主会话）。

如需在本地离线联调协议，可运行内置纯标准库参考服务端：

```bash
./bin/herdr-super-lark-bridge --backend builtin --host 127.0.0.1 --port 8766
```
