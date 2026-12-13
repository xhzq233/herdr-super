"""Forward a Stop signal only to the owning local Super ACP runner."""
import json
import os
import shlex
import socket
import sys


def main():
    path = os.environ.get("HERDR_AGY_STOP")
    if not path:
        return
    event = json.load(sys.stdin)
    sid = event.get("conversationId")
    if (event.get("hookEventName") != "Stop" or not sid
            or event.get("rootConversationId") != sid
            or event.get("error") or event.get("terminationReason") != "NO_TOOL_CALL"
            or event.get("continuationActive") is not False
            or type(event.get("fullyIdle")) is not bool):
        return
    msg = {"stop": sid, "idle": event["fullyIdle"], "text": event.get("lastUserInput")}
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(2)
        conn.connect(path)
        conn.sendall((json.dumps(msg, ensure_ascii=False) + "\n").encode())
        conn.recv(1)  # Wait for the runner to consume the event and close.


if sys.argv[1:] == ["--config"]:
    command = 'if [ -n "$HERDR_AGY_STOP" ]; then ' + shlex.join(
        [sys.executable, os.path.abspath(__file__)]) + '; else echo "{}"; fi'
    print(json.dumps({"herdr-super": {"enabled": True, "Stop": [
        {"type": "command", "command": command, "timeout": 5}]}}, indent=2))
    sys.exit(0)

try:
    main()
except (OSError, ValueError, TypeError):
    pass
print("{}")
