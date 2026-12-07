#!/usr/bin/env node
'use strict';

// Claude Code statusLine wrapper: preserves the exact terminal output format
// (`[<display_name>] <used_pct>% of <context_window_size>`) and silently
// snapshots whitelisted rate_limits fields for the Super panel. Zero network
// requests; never logs or writes raw payloads, emails, tokens or paths.
const fs = require('fs');
const os = require('os');
const path = require('path');

function resolveTargetFile(opts = {}) {
  if (opts.targetFile) return opts.targetFile;
  if (process.env.CLAUDE_STATUSLINE_FILE) return process.env.CLAUDE_STATUSLINE_FILE;
  const superHome = process.env.SUPER_HOME || process.env.SUPER_DIR || path.join(os.homedir(), 'super');
  return path.join(superHome, 'state', 'claude-statusline.json');
}

function finiteNumber(value) {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function formatLine(data) {
  const obj = data && typeof data === 'object' ? data : {};
  const rawName = obj.model && typeof obj.model === 'object' ? obj.model.display_name : undefined;
  const displayName = rawName === undefined || rawName === null ? 'null' : String(rawName);
  const cw = obj.context_window && typeof obj.context_window === 'object' ? obj.context_window : {};
  const rawUsed = cw.used_percentage;
  const usedPct = rawUsed === undefined || rawUsed === null || rawUsed === false ? 0 : rawUsed;
  const rawSize = cw.context_window_size;
  const windowSize = rawSize === undefined || rawSize === null ? 'null' : String(rawSize);
  return `[${displayName}] ${usedPct}% of ${windowSize}`;
}

function parseResetMs(raw) {
  if (raw === undefined || raw === null || raw === '') return null;
  let ms = NaN;
  if (typeof raw === 'number') {
    ms = raw < 1e12 ? raw * 1000 : raw;
  } else if (/^\d+(\.\d+)?$/.test(String(raw).trim())) {
    const n = Number(String(raw).trim());
    ms = n < 1e12 ? n * 1000 : n;
  } else {
    ms = Date.parse(String(raw));
  }
  if (!Number.isFinite(ms) || ms <= 86400000) return null;
  return Math.round(ms);
}

function extractWindow(bucket) {
  if (!bucket || typeof bucket !== 'object') return { pct: null, resetMs: null };
  const used = finiteNumber(bucket.used_percentage);
  if (used === null) return { pct: null, resetMs: null };
  const clamped = Math.min(100, Math.max(0, used));
  const pct = Math.round(100 - clamped);
  const resetMs = parseResetMs(bucket.resets_at);
  return { pct, resetMs };
}

function extractClaudeSnapshot(data, now = Date.now()) {
  if (!data || typeof data !== 'object') return null;
  const rl = data.rate_limits;
  if (!rl || typeof rl !== 'object') return null;
  const w5h = extractWindow(rl.five_hour);
  const w7d = extractWindow(rl.seven_day);
  if (w5h.pct === null && w7d.pct === null) return null;
  return {
    five_hour_pct: w5h.pct,
    five_hour_reset_ms: w5h.resetMs,
    seven_day_pct: w7d.pct,
    seven_day_reset_ms: w7d.resetMs,
    updated_at: new Date(now).toISOString(),
  };
}

function writeClaudeSnapshot(data, opts = {}) {
  let tmp = '';
  try {
    const snap = extractClaudeSnapshot(data, opts.now ?? Date.now());
    if (!snap) return false;
    const target = resolveTargetFile(opts);
    fs.mkdirSync(path.dirname(target), { recursive: true, mode: 0o700 });
    tmp = `${target}.${process.pid}.tmp`;
    fs.writeFileSync(tmp, JSON.stringify(snap) + '\n', { mode: 0o600 });
    fs.chmodSync(tmp, 0o600);
    fs.renameSync(tmp, target);
    tmp = '';
    return true;
  } catch {
    if (tmp) {
      try { fs.unlinkSync(tmp); } catch {}
    }
    return false;
  }
}

if (require.main === module) {
  let data = {};
  try {
    const raw = fs.readFileSync(0, 'utf8');
    if (raw.trim()) data = JSON.parse(raw);
  } catch {}
  process.stdout.write(formatLine(data) + '\n');
  try { writeClaudeSnapshot(data); } catch {}
}

module.exports = { formatLine, parseResetMs, extractClaudeSnapshot, writeClaudeSnapshot, resolveTargetFile };
