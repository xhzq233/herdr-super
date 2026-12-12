"""Shared prompt migration for migrate-from-legacy.sh and cutover-v2.sh."""

from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import shutil
import sys


def copy_identity(info: os.stat_result) -> list[int]:
    """Skip atime: the renderer reads the copy on every launch."""
    return [info.st_dev, info.st_ino, info.st_mode, info.st_nlink, info.st_mtime_ns, info.st_ctime_ns]


def main() -> None:
    action, engine, path = sys.argv[1:]
    sys.path.insert(0, engine)
    from lib import super_config

    backup = Path(path)
    if action == "preview":
        home = Path(path)
    else:
        manifest = json.loads((backup / "manifest.json").read_text(encoding="utf-8"))
        home = Path(manifest.get("legacy_home") or manifest["super_home"])

    link = home / "AGENTS.md"
    local = home / "AGENTS.local.md"
    legacy = Path(super_config.legacy_super_local_path(str(home)))
    rendered = Path(super_config.rendered_super_prompt_path(str(home)))
    target = str(rendered.relative_to(home))
    if action in ("preview", "apply"):
        steps = super_config.super_prompt_steps(str(home))
        if action == "preview":
            for step in steps:
                print(f"  [dry-run] {step}")
            return

    record = backup / "super-prompt.json"
    saved_local = backup / "AGENTS.local.md"
    saved_render = backup / "rendered-AGENTS.md"
    # cutover-v2 already backs up and restores the entire jobs/rendered directory.
    standalone = "legacy_home" in manifest
    if action == "apply":
        local_action = super_config.super_local_action(str(home))
        if local_action == "move":
            shutil.copy2(legacy, saved_local, follow_symlinks=False)
        if standalone and os.path.lexists(rendered):
            shutil.copy2(rendered, saved_render, follow_symlinks=False)
        before = {
            "manual": super_config.super_prompt_link_action(str(home)) == "override",
            "local_action": local_action,
            "link": os.readlink(link) if link.is_symlink() else None,
        }
        if local_action == "copy":
            # Leave the original inode in place. Record the new copy before rendering
            # so even a failed render can be rolled back without trusting a live alias.
            before["copy_sha256"] = hashlib.sha256(legacy.read_bytes()).hexdigest()
            before["copy_identity"] = copy_identity(super_config.copy_super_local(str(home)))
        record.write_text(json.dumps(before), encoding="utf-8")
        super_config.ensure_super_prompt(str(home), engine_dir=engine)
        for step in steps:
            print(f"  [apply] {step}")
        return

    if action != "rollback":
        raise ValueError(action)
    if not record.is_file():  # Old backup or failed before rendering.
        return
    before = json.loads(record.read_text(encoding="utf-8"))
    if (not before["manual"] and before["link"] != target
            and link.is_symlink() and os.readlink(link) == target):
        link.unlink()
        if before["link"] is not None:
            link.symlink_to(before["link"])
    # Older backups used a saved symlink instead of recording the adoption action.
    local_action = before.get("local_action", "link" if saved_local.is_symlink() else "move")
    if local_action == "link":
        if local.is_symlink() and os.readlink(local) == str(legacy.relative_to(home)):
            local.unlink()
    elif local_action == "copy":
        # The source may have changed through another hard link since migration.
        # Never recreate or overwrite it, and leave edited/replaced copies intact.
        if (os.path.lexists(legacy) and os.path.lexists(local)
                and copy_identity(local.lstat()) == before.get("copy_identity")
                and hashlib.sha256(local.read_bytes()).hexdigest() == before.get("copy_sha256")):
            local.unlink()
    elif (local_action == "move" and saved_local.is_file() and not os.path.lexists(legacy)
          and not super_config.legacy_super_local_is_linked(str(home))):
        legacy.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(saved_local, legacy)
        # Keep edits made to the new private rules after migration.
        if not local.is_symlink() and local.is_file() and local.read_bytes() == saved_local.read_bytes():
            local.unlink()
    if standalone:
        if os.path.lexists(rendered):
            rendered.unlink()
        if os.path.lexists(saved_render):
            shutil.copy2(saved_render, rendered, follow_symlinks=False)


if __name__ == "__main__":
    main()
