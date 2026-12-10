/**
 * Pi Super lifecycle extension: atomically writes a spool event to
 * `$SUPER_HOME/jobs/super-events/` when a Pi Super run settles (`agent_settled`),
 * so `super-trajectory-sync.py` can post the final reply back to the active
 * Herdr Super board thread without blocking Pi's TUI.
 *
 * Loaded per-process via `pi -e <engine>/scripts/pi-super-hook.ts` by `bin/team`.
 */

import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { randomBytes } from "crypto";
import * as fs from "fs";
import * as os from "os";
import * as path from "path";

const UUID_RE = /([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/i;

function resolveSuperEventsDir(): string {
	const override = (process.env.SUPER_SUPER_EVENTS_DIR || "").trim();
	if (override) {
		return path.resolve(override.replace(/^~(?=$|\/)/, os.homedir()));
	}
	const superHome = (process.env.SUPER_HOME || process.env.SUPER_DIR || "").trim();
	const base = superHome
		? path.resolve(superHome.replace(/^~(?=$|\/)/, os.homedir()))
		: path.join(os.homedir(), "super");
	return path.join(base, "jobs", "super-events");
}

function extractTextFromMessage(msg: unknown): string {
	if (!msg || typeof msg !== "object") return "";
	const record = msg as Record<string, unknown>;
	if (record.role !== "assistant") return "";
	const content = record.content;
	if (typeof content === "string") return content.trim();
	if (!Array.isArray(content)) return "";
	const parts: string[] = [];
	for (const blk of content) {
		if (!blk || typeof blk !== "object") continue;
		const b = blk as Record<string, unknown>;
		if (b.type === "text" && typeof b.text === "string" && b.text.trim()) {
			parts.push(b.text);
		}
	}
	return parts.join("\n\n").trim();
}

function transcriptAnchor(transcriptPath: string): string {
	if (!transcriptPath) return `ts:${Date.now()}`;
	try {
		const st = fs.statSync(transcriptPath);
		let tailId = "";
		try {
			const readSize = Math.min(st.size, 32768);
			const buf = Buffer.alloc(readSize);
			const fd = fs.openSync(transcriptPath, "r");
			try {
				fs.readSync(fd, buf, 0, readSize, Math.max(0, st.size - readSize));
			} finally {
				fs.closeSync(fd);
			}
			const lines = buf.toString("utf-8").split("\n");
			for (let i = lines.length - 1; i >= 0; i--) {
				const raw = lines[i].trim();
				if (!raw) continue;
				try {
					const rec = JSON.parse(raw) as Record<string, unknown>;
					const uid = rec.id;
					if (typeof uid === "string" && uid) {
						tailId = uid;
						break;
					}
				} catch {
					// ignore partial first line
				}
			}
		} catch {
			// ignore read error
		}
		return tailId ? `sz:${st.size}:${tailId}` : `sz:${st.size}`;
	} catch {
		return `ts:${Date.now()}`;
	}
}

function resolveSessionId(sessionFile: string, ctx: unknown): string {
	try {
		const sm = (ctx as { sessionManager?: { getSessionId?: () => string | undefined } })?.sessionManager;
		const sid = sm?.getSessionId?.();
		if (typeof sid === "string" && sid.trim()) return sid.trim().toLowerCase();
	} catch {
		// fall through
	}
	if (sessionFile) {
		const m = UUID_RE.exec(path.basename(sessionFile));
		if (m) return m[1].toLowerCase();
	}
	return "";
}

function writeSpoolEventAtomic(event: Record<string, unknown>): void {
	const spoolDir = resolveSuperEventsDir();
	fs.mkdirSync(spoolDir, { recursive: true, mode: 0o700 });
	const ms = Math.floor(Number(event.ts || Date.now() / 1000) * 1000);
	const uid = randomBytes(4).toString("hex");
	const finalPath = path.join(spoolDir, `${ms}-${process.pid}-${uid}.json`);
	const tmpPath = path.join(spoolDir, `.tmp.${process.pid}.${uid}`);
	const fd = fs.openSync(tmpPath, "wx", 0o600);
	try {
		fs.writeFileSync(fd, `${JSON.stringify(event)}\n`, "utf-8");
		fs.closeSync(fd);
		fs.renameSync(tmpPath, finalPath);
	} catch (err) {
		try {
			fs.closeSync(fd);
		} catch {
			// already closed
		}
		try {
			fs.unlinkSync(tmpPath);
		} catch {
			// ignore cleanup error
		}
		throw err;
	}
}

export default function (pi: ExtensionAPI) {
	let lastAssistantText = "";

	pi.on("agent_start", async () => {
		lastAssistantText = "";
	});

	pi.on("agent_end", async (event) => {
		try {
			const messages = Array.isArray(event?.messages) ? event.messages : [];
			for (let i = messages.length - 1; i >= 0; i--) {
				const txt = extractTextFromMessage(messages[i]);
				if (txt) {
					lastAssistantText = txt;
					break;
				}
			}
		} catch {
			// never interfere with Pi TUI
		}
	});

	pi.on("agent_settled", async (event, ctx) => {
		try {
			const sessionFile = ctx?.sessionManager?.getSessionFile?.() || "";
			const sessionId = resolveSessionId(sessionFile, ctx);
			const paneId = (process.env.HERDR_PANE_ID || "").trim();
			if (!sessionId && !paneId) return;

			const aborted = Boolean((event as { aborted?: boolean } | undefined)?.aborted);
			const text = lastAssistantText;
			lastAssistantText = "";

			const evName = aborted ? "StopFailure" : "Stop";
			const kind = aborted ? "error" : text.trim() ? "auto" : "empty";

			writeSpoolEventAtomic({
				version: 1,
				source: "pi",
				role: "super",
				event: evName,
				kind,
				session_id: sessionId,
				pane_id: paneId,
				cwd: ctx?.cwd || process.cwd(),
				transcript_path: sessionFile,
				anchor: transcriptAnchor(sessionFile),
				text,
				error: aborted ? "aborted" : "",
				error_details: "",
				ts: Date.now() / 1000,
			});
		} catch {
			// never block or pollute Pi terminal
		}
	});
}
