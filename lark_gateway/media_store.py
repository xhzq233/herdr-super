"""Raster image local cache and Markdown image upload/rewrite helpers.

Responsibilities:
- Receive path: read-only download of images via Bridge, magic-byte validation,
  atomic write into `$SUPER_HOME/state/media/` (dir 0700, file 0600, 20MB cap),
  local cache reuse, and rendering into `![图片](/abs/path)`.
- Send path: scan Markdown body for `![alt](local_path)`, upload existing local
  raster images via Bridge, replace with `![alt](image_key)`, and return size
  metadata while leaving remote URLs and non-image paths untouched.
"""

from __future__ import annotations

import os
import re
import stat
import tempfile
import urllib.parse
from pathlib import Path
from typing import Any, Callable, Optional

from lib import super_config

MAX_IMAGE_BYTES = 20 * 1024 * 1024  # 20 MB
VALID_IMAGE_EXTS = {".jpg", ".jpeg", ".png", ".webp", ".gif"}
SAFE_KEY_RE = re.compile(r"^[A-Za-z0-9_.\-]{1,200}$")
MD_IMAGE_RE = re.compile(
    r'!\[([^\]\n]{0,300})\]\(\s*(<[^<>\n]{1,1024}>|[^\s()<>]{1,1024})(?:\s+(?:"[^"\n]*"|\'[^\'\n]*\'))?\s*\)'
)

_IMAGE_KEY_FALLBACK_RE = re.compile(r"imageKey=([A-Za-z0-9_.\-]+)")
_URI_SCHEME_RE = re.compile(r"^[A-Za-z][A-Za-z0-9+.-]*://")
_CACHED_EXTS = (".jpg", ".png", ".webp", ".gif")


def resolve_media_dir(cfg: dict[str, Any] | None = None) -> Path:
    c = cfg or {}
    super_home = super_config.get_super_home(str(c.get("super_dir") or "").strip() or None)
    cfg_dir = str(c.get("media_dir") or "").strip()
    if cfg_dir:
        expanded = os.path.expanduser(cfg_dir)
        if os.path.isabs(expanded):
            return Path(os.path.abspath(expanded))
        return Path(os.path.abspath(os.path.join(super_home, expanded)))
    env_dir = str(os.environ.get("SUPER_LARK_MEDIA_DIR") or "").strip()
    if env_dir:
        expanded = os.path.expanduser(env_dir)
        if os.path.isabs(expanded):
            return Path(os.path.abspath(expanded))
        return Path(os.path.abspath(os.path.join(super_home, expanded)))
    return Path(super_config.media_dir(super_home=super_home))


def sniff_image_ext_and_mime(data: bytes) -> tuple[str, str]:
    if not data or not isinstance(data, (bytes, bytearray)):
        return "", ""
    b = bytes(data)
    if b[:3] == b"\xff\xd8\xff":
        return ".jpg", "image/jpeg"
    if b[:8] == b"\x89PNG\r\n\x1a\n":
        return ".png", "image/png"
    if len(b) >= 12 and b[:4] == b"RIFF" and b[8:12] == b"WEBP":
        return ".webp", "image/webp"
    if b.startswith((b"GIF87a", b"GIF89a")):
        return ".gif", "image/gif"
    return "", ""


def extract_image_keys_from_message(msg: dict[str, Any]) -> list[str]:
    if not isinstance(msg, dict):
        return []
    raw_keys = msg.get("image_keys")
    keys: list[str] = []
    if isinstance(raw_keys, (list, tuple)):
        for k in raw_keys:
            ks = str(k or "").strip()
            if ks:
                keys.append(ks)
    if keys:
        return keys

    content = str(msg.get("content") or "")
    try:
        msg_type = int(msg.get("msg_type") or 0)
    except (TypeError, ValueError):
        msg_type = 0
    if msg_type == 5 or "imageKey=" in content:
        return [m for m in _IMAGE_KEY_FALLBACK_RE.findall(content) if m]
    return []


def _is_safe_key(key: str) -> bool:
    return bool(key and key not in (".", "..") and SAFE_KEY_RE.fullmatch(key))


def find_cached_media(media_dir: Path, key: str) -> Optional[Path]:
    k = str(key or "").strip()
    if not _is_safe_key(k):
        return None
    base = Path(media_dir)
    for ext in _CACHED_EXTS:
        p = base / f"{k}{ext}"
        try:
            st = p.stat()
            if stat.S_ISREG(st.st_mode) and st.st_size > 0:
                return p
        except OSError:
            continue
    return None


async def download_and_cache_image(
    gw: Any,
    *,
    msg_id: str,
    key: str,
    chat_id: str,
    media_dir: Path,
) -> Optional[Path]:
    k = str(key or "").strip()
    if not _is_safe_key(k):
        return None
    base = Path(media_dir)
    cached = find_cached_media(base, k)
    if cached is not None:
        return cached

    data, _content_type = await gw.download_media(
        msg_id=str(msg_id or ""),
        key=k,
        chat_id=str(chat_id or ""),
    )
    if not data or not isinstance(data, (bytes, bytearray)) or len(data) > MAX_IMAGE_BYTES:
        return None
    raw = bytes(data)
    ext, _mime = sniff_image_ext_and_mime(raw)
    if not ext:
        return None

    base.mkdir(parents=True, exist_ok=True, mode=0o700)
    try:
        os.chmod(base, 0o700)
    except OSError:
        pass

    final_path = base / f"{k}{ext}"
    fd, tmp_name = tempfile.mkstemp(prefix=".tmp-", suffix=ext, dir=str(base))
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "wb") as fh:
            fh.write(raw)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp_name, 0o600)
        os.replace(tmp_name, final_path)
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise
    return final_path


def render_content_with_local_images(content: str, msg_type: int, local_paths: list[str]) -> str:
    paths = [str(p) for p in (local_paths or ()) if p]
    if not paths:
        return content
    try:
        mtype = int(msg_type or 0)
    except (TypeError, ValueError):
        mtype = 0
    if mtype == 5:
        return "\n".join(f"![图片]({p})" for p in paths)

    text = str(content or "")
    idx = 0

    def _repl(match: re.Match[str]) -> str:
        nonlocal idx
        if idx < len(paths):
            out = f"![图片]({paths[idx]})"
            idx += 1
            return out
        return match.group(0)

    rendered = re.sub(r"\[图片\]", _repl, text)
    leftovers = paths[idx:]
    if leftovers:
        suffix = "\n".join(f"![图片]({p})" for p in leftovers)
        rendered = f"{rendered}\n{suffix}" if rendered.strip() else suffix
    return rendered


async def materialize_message_images(
    msg: dict[str, Any],
    gw: Any,
    media_dir: Path,
    log_fn: Optional[Callable[[str], None]] = None,
) -> tuple[str, list[str]]:
    orig_content = str((msg or {}).get("content") or "")
    keys = extract_image_keys_from_message(msg)
    if not keys:
        return orig_content, []

    msg_id = str(msg.get("msg_id") or "")
    chat_id = str(msg.get("chat_id") or "")
    try:
        msg_type = int(msg.get("msg_type") or 0)
    except (TypeError, ValueError):
        msg_type = 0

    paths: list[str] = []
    for key in keys:
        try:
            p = await download_and_cache_image(
                gw,
                msg_id=msg_id,
                key=key,
                chat_id=chat_id,
                media_dir=Path(media_dir),
            )
            if p is not None:
                paths.append(str(p))
        except Exception as exc:
            if log_fn:
                log_fn(f"下载图片失败(fail-open) msg={msg_id} key={key}: {exc}")

    if not paths:
        return orig_content, []
    new_content = render_content_with_local_images(orig_content, msg_type, paths)
    return new_content, paths


def _resolve_local_image_candidate(raw_dest: str) -> Optional[Path]:
    dest = (raw_dest or "").strip()
    if not dest:
        return None
    if dest.startswith("<") and dest.endswith(">"):
        dest = dest[1:-1].strip()
    if not dest:
        return None

    if dest.startswith("file://"):
        parsed = urllib.parse.urlparse(dest)
        if parsed.scheme != "file" or parsed.netloc not in ("", "localhost"):
            return None
        candidate_str = urllib.parse.unquote(parsed.path or "")
    elif _URI_SCHEME_RE.match(dest):
        return None
    elif dest.startswith("~/") or dest == "~":
        candidate_str = os.path.expanduser(dest)
    else:
        candidate_str = dest

    if not candidate_str:
        return None
    p = Path(candidate_str)
    try:
        st = p.stat()
        if not stat.S_ISREG(st.st_mode) or st.st_size <= 0:
            return None
    except OSError:
        return None

    ext_ok = p.suffix.lower() in VALID_IMAGE_EXTS
    sniff_ext = ""
    try:
        with p.open("rb") as fh:
            head = fh.read(16)
        sniff_ext, _ = sniff_image_ext_and_mime(head)
    except OSError:
        return None

    if not (ext_ok or sniff_ext):
        return None
    return p.resolve()


async def prepare_markdown_images_for_send(
    text: str,
    gw: Any,
) -> tuple[str, dict[str, dict[str, int]], list[dict[str, Any]]]:
    src = str(text or "")
    matches = list(MD_IMAGE_RE.finditer(src))
    if not matches:
        return src, {}, []

    out_parts: list[str] = []
    pos = 0
    upload_cache: dict[str, dict[str, Any]] = {}
    images_meta: dict[str, dict[str, int]] = {}
    uploaded_list: list[dict[str, Any]] = []

    for m in matches:
        out_parts.append(src[pos : m.start()])
        alt = m.group(1)
        raw_dest = m.group(2)
        resolved = _resolve_local_image_candidate(raw_dest)
        if resolved is None:
            out_parts.append(m.group(0))
            pos = m.end()
            continue

        resolved_str = str(resolved)
        if resolved_str in upload_cache:
            up = upload_cache[resolved_str]
        else:
            up = await gw.upload_image(resolved_str)
            upload_cache[resolved_str] = up
            key = str((up or {}).get("image_key") or "").strip()
            if not key:
                raise RuntimeError(f"上传图片未返回有效 image_key: {resolved_str}")
            w = int((up or {}).get("width") or 0)
            h = int((up or {}).get("height") or 0)
            images_meta[key] = {"width": w, "height": h}
            uploaded_list.append(
                {
                    "path": resolved_str,
                    "image_key": key,
                    "width": w,
                    "height": h,
                }
            )

        key = str((up or {}).get("image_key") or "").strip()
        out_parts.append(f"![{alt}]({key})")
        pos = m.end()

    out_parts.append(src[pos:])
    return "".join(out_parts), images_meta, uploaded_list
