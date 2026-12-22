#!/usr/bin/env python3
"""Migrate legacy Muse JSON metadata into the configured MySQL database.

Run from the all-in-one image with MUSE2API_DATABASE_URL or DATABASE_URL set.
The migration is idempotent and leaves the source JSON files intact.
"""
from __future__ import annotations

import os

from config import CFG
from mysql_store import build_store


def main() -> None:
    if not (os.environ.get("MUSE2API_DATABASE_URL") or os.environ.get("DATABASE_URL")):
        raise SystemExit("请设置 MUSE2API_DATABASE_URL 或 DATABASE_URL")
    store = build_store(CFG)
    print({"accounts": len(store.accounts), "tasks": len(store.tasks), "media_dir": CFG.media_dir})
    close = getattr(store, "close", None)
    if close:
        close()


if __name__ == "__main__":
    main()
