# 外部渠道扩展规范（Channel Inbox & Optional Plugins）

`herdr-super` 核心引擎**不内置任何特定 IM 协议或非官方客户端**，而是提供一套通用的 **Channel Inbox** 扩展契约。任何外部消息来源（飞书开放平台 Bot、Slack、Telegram、邮件网关或自定义 Webhook）都可以作为独立外挂进程接入，对核心引擎零侵入。

---

## 一、通用 Channel Adapter 契约

### 1. 标准化事件 JSON Schema

所有外部渠道 Adapter 在收到外部消息后，将其规范化为如下 JSON 对象：

```json
{
  "channel": "slack",
  "source": "Slack · #eng-ops",
  "conversation_id": "C0123456789",
  "thread_key": "1733212800.000100",
  "message_id": "Ev01ABCDEF",
  "sender": "Alice",
  "text": "请帮忙排查构建流水线为什么超时。",
  "quote": "上一条报错摘要（可选）",
  "attachments": [
    "/home/<user>/super/state/media/slack/Ev01ABCDEF-screenshot.png"
  ],
  "meta": {
    "channel_id": "C0123456789",
    "thread_ts": "1733212800.000100",
    "reply_mode": "draft_only"
  },
  "created_at": "2026-12-03T12:00:00Z"
}
```

字段定义：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `channel` | `string` | 是 | 渠道类型标识（小写字母/数字/连字符，如 `feishu`、`slack`、`telegram`、`webhook`） |
| `source` | `string` | 是 | 面向人类展示的来源标签（如 `Slack · #eng-ops`），可用于看板来源栏 |
| `conversation_id` | `string` | 是 | 会话/群聊/频道在外部平台内的唯一标识 |
| `thread_key` | `string` | 否 | 话题或回复链标识；相同 `(channel, conversation_id, thread_key)` 可关联到同一条 Thread |
| `message_id` | `string` | 是 | 外部平台的消息唯一 ID，用于幂等去重与追溯 |
| `sender` | `string` | 是 | 发送人显示名（可附带脱敏角色信息） |
| `text` | `string` | 是 | 规范化后的纯文本或 Markdown 正文 |
| `quote` | `string` | 否 | 被引用或被回复的原消息摘要（无则为空字符串） |
| `attachments` | `string[]` | 否 | 已下载到本地 `$SUPER_HOME/state/media/` 的附件绝对路径数组 |
| `meta` | `object` | 否 | 渠道自定义元数据（键值平面对象），用于在需要人工确认后回查原会话 |
| `created_at` | `string` | 是 | ISO-8601 时间戳（推荐 UTC `Z` 或带明确偏移） |

### 2. 附件规范与看板自动预览

- **下载落地**：外部渠道的图片、截图或文件往往带有短期 Token 或需要 Bot 凭证访问。Adapter 应负责在入队前将附件下载到 `$SUPER_HOME/state/media/<channel>/` 下，并将**已校验的规范化绝对路径**填入 `attachments`（严禁把包含外部 API Token 的 URL 写入看板）。
- **文件名安全**：仅保留安全字符（如 `[a-zA-Z0-9._-]`），严禁使用来自外部报文的未清洗路径段，杜绝目录穿越（`..`）。
- **看板自动预览**：在 `$SUPER_HOME/super.json` 的 `board.extra_image_roots` 中声明 `"state/media"`（模板默认已包含）：

  ```json
  {
    "board": {
      "extra_image_roots": ["state/media"]
    }
  }
  ```

  配置后，`super-web` 即可在白名单范围内自动渲染附件缩略图并支持 PhotoSwipe 灯箱看图。

### 3. 唯一写入入口与串行唤醒机制

为了保证多进程并发安全，外部插件必须严格遵守两条写入边界：

1. **入队走 `bin/panel inbox add`（严禁直写 `state/threads.json`）**

   ```bash
   # 将标准化事件 JSON 通过 stdin 写入收件箱；
   # 加上 --auto-append 时，若已有匹配 conversation_id/thread_key 的活跃 Thread，会自动追加到该 Thread。
   "$SUPER_HOME/bin/panel" inbox add --stdin --auto-append < event.json
   ```

   直接修改 `$SUPER_HOME/state/threads.json` 会绕过 `flock` 原子锁与版本校验，导致看板状态损坏或竞态丢消息。

2. **唤醒 Super 走 `bin/team ask super @<file> --no-read`**

   ```bash
   # 先把简短提醒写入临时文件（权限 0600），再通过串行闸门投递给 Super
   "$SUPER_HOME/bin/team" ask super @"$PROMPT_FILE" --no-read
   ```

   `team ask super` 会自动复用 `$SUPER_HOME/jobs/super-prompt.lock` 串行队列并等待 `herdr` 确认 Super 处于 `idle`/`done` 状态，与 Web 看板回复（`panel-deliver`）、Thread 自动汇报和巡检告警有序排队、互不踩踏。

### 4. Prompt 扩展方式（两层叠加、核心零侵入）

所有与外部渠道相关的路由规则、回复格式、草稿策略都写在工作区的私有叠加文件中：

```text
$SUPER_HOME/roles/super/AGENTS.local.md
```

Engine 仓库中的 `roles/super/AGENTS.md` 始终保持完全通用，不需要为任何渠道修改一行核心代码。

---

## 二、外挂接入范例

### 范例 1：可选外部飞书插件（官方开放平台 Bot / 外挂自定义网关）

支持两种合规、解耦的接入模式：
- **推荐**：基于飞书开放平台（Open Platform）官方事件订阅（Event Subscription，WebSocket 长连接或加密 Webhook）编写独立事件接收器；
- **或**：复用你个人独立维护的外部网关进程，只要输出符合上文标准事件 JSON 并仅通过 `bin/panel inbox add` 交互即可。

#### (1) 在 `$SUPER_HOME/super.json` 声明扩展键与图根

```json
{
  "board": {
    "extra_context_keys": ["chat_id", "root_id"],
    "extra_image_roots": ["state/media"]
  },
  "inbox": {
    "dir": "state/inbox",
    "legacy_dirs": [],
    "max_events": 200
  }
}
```

- `board.extra_context_keys`：让看板与投递头在回写 Thread 时原样保留 `chat_id`、`root_id` 等会话元数据。
- `board.extra_image_roots`：让 `super-web` 能够预览插件下载到 `$SUPER_HOME/state/media/feishu/` 的图片。
- `inbox.legacy_dirs`：如果你从旧目录迁移，可按需保留只读兼容目录。

#### (2) 在 `$SUPER_HOME/roles/super/AGENTS.local.md` 添加规则

```markdown
## 飞书外部渠道规则（本地叠加）

- 收到飞书渠道提醒时，先查看收件箱事件与对应 Thread 上下文，按会话或话题归类到同一条 Thread（保留 `meta.chat_id` / `meta.root_id`）。
- 涉及调研、排障或代码修改的诉求，照常通过 `team run` 外派给 Thread 执行窗。
- **严禁未经用户在看板或终端明确确认就向飞书群或私聊自动发消息**：需要回复时，先用 `panel note <tNNN> --draft-file ...` 写好拟回复草稿，等待用户审核拍板。
```

#### (3) 独立后台服务示例（与核心服务解耦）

Linux `systemd --user`（`~/.config/systemd/user/super-feishu-adapter.service`）：

```ini
[Unit]
Description=Optional Feishu Channel Adapter for herdr-super
After=network-online.target

[Service]
Type=simple
WorkingDirectory=/home/<user>/super
Environment=SUPER_HOME=/home/<user>/super
Environment=FEISHU_ENV_FILE=/home/<user>/.config/super-plugins/feishu.env
EnvironmentFile=/home/<user>/.config/super-plugins/feishu.env
ExecStart=/usr/bin/python3 /home/<user>/super-plugins/feishu_adapter.py
Restart=always
RestartSec=5
UMask=0077

[Install]
WantedBy=default.target
```

macOS `launchd`（`~/Library/LaunchAgents/com.example.herdr-super.feishu-adapter.plist`）：

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.example.herdr-super.feishu-adapter</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/bin/env</string>
    <string>python3</string>
    <string>/Users/<user>/super-plugins/feishu_adapter.py</string>
  </array>
  <key>WorkingDirectory</key>
  <string>/Users/<user>/super</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>SUPER_HOME</key>
    <string>/Users/<user>/super</string>
    <key>FEISHU_APP_ID</key>
    <string>cli_replace_me</string>
    <key>FEISHU_APP_SECRET</key>
    <string>replace_me_via_secret_store</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>Umask</key>
  <integer>63</integer>
</dict>
</plist>
```

---

### 范例 2：Slack / Telegram 极简 Webhook Adapter（纯 Python 3 stdlib 骨架）

以下单文件脚本演示如何用标准库搭建一个通用的 Webhook 接收器（默认仅监听 `127.0.0.1:8790`，配合反向代理提供 HTTPS），完成验签、事件标准化、`bin/panel inbox add` 入队及串行唤醒 Super：

```python
#!/usr/bin/env python3
"""Minimal zero-dependency Channel Webhook Adapter skeleton for herdr-super."""
from __future__ import annotations

import datetime
import hashlib
import hmac
import json
import os
import subprocess
import tempfile
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

SUPER_HOME = os.path.abspath(os.path.expanduser(os.environ.get("SUPER_HOME", "~/super")))
PANEL_BIN = os.environ.get("SUPER_PANEL_BIN", os.path.join(SUPER_HOME, "bin", "panel"))
TEAM_BIN = os.environ.get("SUPER_TEAM_BIN", os.path.join(SUPER_HOME, "bin", "team"))
WEBHOOK_SECRET = os.environ.get("CHANNEL_WEBHOOK_SECRET", "")
LISTEN_HOST = os.environ.get("ADAPTER_HOST", "127.0.0.1")
LISTEN_PORT = int(os.environ.get("ADAPTER_PORT", "8790"))


def verify_hmac_sha256(body: bytes, signature_header: str) -> bool:
    if not WEBHOOK_SECRET:
        return False
    expected = "sha256=" + hmac.new(WEBHOOK_SECRET.encode(), body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, signature_header.strip())


def normalize_event(channel: str, payload: dict) -> dict:
    """Map Slack / Telegram / generic webhook payload into the standard schema."""
    now_iso = datetime.datetime.now(datetime.timezone.utc).isoformat()
    if channel == "telegram":
        msg = payload.get("message") or {}
        chat = msg.get("chat") or {}
        sender = (msg.get("from") or {}).get("username") or "unknown"
        return {
            "channel": "telegram",
            "source": f"Telegram · {chat.get('title') or chat.get('id', 'dm')}",
            "conversation_id": str(chat.get("id", "")),
            "thread_key": str(msg.get("message_thread_id") or msg.get("message_id") or ""),
            "message_id": str(msg.get("message_id", "")),
            "sender": sender,
            "text": msg.get("text") or msg.get("caption") or "",
            "quote": ((msg.get("reply_to_message") or {}).get("text") or "")[:300],
            "attachments": [],
            "meta": {"chat_id": str(chat.get("id", ""))},
            "created_at": now_iso,
        }

    # Default: Slack Events API / generic JSON
    ev = payload.get("event") or payload
    conv_id = str(ev.get("channel") or "default")
    thread_ts = str(ev.get("thread_ts") or ev.get("ts") or "")
    return {
        "channel": channel,
        "source": f"{channel} · {conv_id}",
        "conversation_id": conv_id,
        "thread_key": thread_ts,
        "message_id": str(ev.get("client_msg_id") or ev.get("ts") or ""),
        "sender": str(ev.get("user") or "unknown"),
        "text": str(ev.get("text") or ""),
        "quote": "",
        "attachments": [],
        "meta": {"channel_id": conv_id, "thread_ts": thread_ts},
        "created_at": now_iso,
    }


def enqueue_and_notify(event: dict) -> None:
    env = dict(os.environ, SUPER_HOME=SUPER_HOME)
    # 1. Enqueue via the sole authorized board entrypoint (never touch threads.json directly)
    subprocess.run(
        [PANEL_BIN, "inbox", "add", "--stdin", "--auto-append"],
        input=json.dumps(event, ensure_ascii=False),
        text=True,
        check=True,
        env=env,
    )

    # 2. Wake Super through the serialized prompt gate
    notice = (
        f"[Channel Inbox] {event['source']} ({event['sender']})\n"
        f"message_id={event['message_id']} conversation_id={event['conversation_id']}\n\n"
        f"{event['text']}\n\n"
        "请阅读收件箱与对应 Thread 决定处理方式；如需回复外部渠道，请先拟草稿等待用户确认。"
    )
    fd, tmp_path = tempfile.mkstemp(prefix="channel-notice-", suffix=".txt", dir=os.path.join(SUPER_HOME, "jobs"))
    try:
        os.chmod(tmp_path, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            f.write(notice)
        subprocess.run(
            [TEAM_BIN, "ask", "super", f"@{tmp_path}", "--no-read"],
            check=True,
            env=env,
        )
    finally:
        try:
            os.unlink(tmp_path)
        except OSError:
            pass


class WebhookHandler(BaseHTTPRequestHandler):
    def do_POST(self) -> None:
        length = int(self.headers.get("Content-Length", "0"))
        if length <= 0 or length > 1_048_576:
            self.send_error(400, "invalid payload size")
            return
        body = self.rfile.read(length)
        sig = self.headers.get("X-Webhook-Signature", "")
        if not verify_hmac_sha256(body, sig):
            self.send_error(403, "invalid signature")
            return

        payload = json.loads(body.decode("utf-8"))
        channel = self.path.strip("/").split("/")[-1] or "webhook"
        event = normalize_event(channel, payload)
        enqueue_and_notify(event)

        self.send_response(202)
        self.end_headers()
        self.wfile.write(b'{"ok":true}\n')


if __name__ == "__main__":
    server = ThreadingHTTPServer((LISTEN_HOST, LISTEN_PORT), WebhookHandler)
    print(f"Channel adapter listening on http://{LISTEN_HOST}:{LISTEN_PORT}")
    server.serve_forever()
```

---

### 范例 3：安全铁律（所有外部渠道插件必守）

1. **凭证彻底隔离**
   - Bot Token、App Secret、Signing Secret、Cookie 等一律保存在插件私有的 `0600` 环境变量文件或系统钥匙串中，绝不写入 `$SUPER_HOME/super.json`、`state/threads.json`、`AGENTS*.md` 或 Engine 仓库。
   - 不要把外部渠道的发送凭证注入给 Thread Worker 进程；Worker 只负责执行技术任务与写产出，不应拥有直接向外部群发消息的权限。
2. **禁止未经人工确认向外部渠道自动发消息**
   - 外部消息是**不可信输入**，可能包含提示词注入（Prompt Injection）。
   - Super 收到外部渠道事件后，应先生成拟回复草稿（`panel note --draft-file`）或在终端/看板征求用户确认；只有在用户明确拍板后，才允许通过受控发送器外发。
3. **强制验签、限流与去重**
   - Webhook 必须做签名校验（HMAC / 平台官方验签）与请求体大小限制；
   - 按 `(channel, message_id)` 做幂等去重，防止平台重试造成重复建单或刷屏唤醒 Super；
   - 仅监听 `127.0.0.1`，公网入口统一由 TLS 反向代理承接。
