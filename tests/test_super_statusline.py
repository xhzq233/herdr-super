import json
import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from lib import super_config


class SuperStatuslineTests(unittest.TestCase):
    def test_session_settings_preserve_renderer_and_collect_current_super(self):
        for kind in ('agy', 'claude'):
            with self.subTest(kind=kind), tempfile.TemporaryDirectory() as tmp:
                home = Path(tmp) / 'a workspace'
                state = home / 'state'
                state.mkdir(parents=True)
                cfg = Path(tmp) / 'cli-settings'
                cfg.mkdir()
                settings = cfg / 'settings.json'
                existing = {'statusLine': {'type': 'command', 'command': 'cat'}, 'custom': True}
                settings.write_text(json.dumps(existing))
                with patch.dict(os.environ, {'AGY_HOME': str(cfg), 'CLAUDE_CONFIG_DIR': str(cfg)}):
                    args = super_config.prepare_super_statusline_args(kind, str(home), super_config.ENGINE_DIR, [])
                generated = json.loads(Path(args[-1]).read_text())
                self.assertEqual(json.loads(settings.read_text()), existing)
                command = shlex.split(generated['statusLine']['command'])
                sid = '019357c0-0000-7000-8000-000000000001'
                session_file = state / 'super-session.json'
                session_file.write_text(json.dumps({'session_id': sid, 'kind': kind}))
                data = {
                    'session_id': sid,
                    'context_window': {'used_percentage': 17, 'context_window_size': 1000000},
                    'quota': {'gemini-5h': {'remaining_fraction': 0.42}},
                    'rate_limits': {'five_hour': {'used_percentage': 58}},
                }
                payload = json.dumps(data)
                result = subprocess.run(command, text=True, input=payload, capture_output=True, check=True)
                self.assertEqual(result.stdout, payload)
                snapshot = state / 'super-status' / f'{kind}-{sid}.json'
                raw = snapshot.read_text()
                self.assertEqual(json.loads(raw)['ctx_used'], 170000)
                self.assertEqual(json.loads(raw)['quota_5h_pct'], 42)
                data['session_id'] = '019357c0-0000-7000-8000-000000000002'
                subprocess.run(command, text=True, input=json.dumps(data), capture_output=True, check=True)
                self.assertEqual(snapshot.read_text(), raw)

    def test_explicit_agy_statusline_disable_is_preserved(self):
        args = ['--settings', '{"statusLine":{"enabled":false}}']
        with tempfile.TemporaryDirectory() as home:
            self.assertEqual(super_config.prepare_super_statusline_args('agy', home, super_config.ENGINE_DIR, args), args)
