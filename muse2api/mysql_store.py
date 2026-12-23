from __future__ import annotations

import json
import logging
import os
import shutil
import time
import base64
import hashlib
from pathlib import Path
from urllib.parse import parse_qs, unquote, urlparse

from store import Store, _LOCK

try:
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM
except ImportError:  # pragma: no cover
    AESGCM = None

try:
    import pymysql
except ImportError:  # pragma: no cover
    pymysql = None

log = logging.getLogger("muse2api.mysql_store")


class MySQLStore(Store):
    """Store-compatible MySQL persistence for Muse metadata.

    Media bytes remain in ``cfg.media_dir``. Accounts, tasks and media metadata
    are stored in the existing chatgpt2api MySQL database. Legacy JSON files are
    imported once with timestamped backups and remain untouched on failure.
    """

    def __init__(self, cfg, database_url: str):
        if pymysql is None:
            raise RuntimeError("MySQL 存储需要 PyMySQL 依赖")
        self.database_url = database_url
        self.store_key = os.environ.get("MUSE2API_STORE_KEY", "").strip()
        if self.store_key and AESGCM is None:
            raise RuntimeError("设置 MUSE2API_STORE_KEY 后需要 cryptography 依赖")
        self.db = self._connect(database_url)
        # Create the schema before Store.__init__. Store initialization can
        # normalize legacy account state and invoke persistence hooks.
        self._ensure_schema()
        super().__init__(cfg)
        self._import_legacy_once()
        self._load_from_mysql()

    @staticmethod
    def _connect(database_url: str):
        parsed = urlparse(database_url)
        if parsed.scheme not in {"mysql", "mysql+pymysql"}:
            raise ValueError("MUSE2API_DATABASE_URL 必须使用 mysql://")
        query = parse_qs(parsed.query)
        return pymysql.connect(
            host=parsed.hostname or "localhost",
            port=parsed.port or 3306,
            user=unquote(parsed.username or "root"),
            password=unquote(parsed.password or ""),
            database=(parsed.path or "/").lstrip("/") or None,
            charset="utf8mb4",
            autocommit=True,
            connect_timeout=int(query.get("connect_timeout", ["10"])[0]),
        )

    def _execute(self, sql: str, args=(), fetch=False):
        with self.db.cursor() as cur:
            cur.execute(sql, args)
            if fetch:
                return cur.fetchall()
        return None

    def _ensure_schema(self):
        statements = (
            """CREATE TABLE IF NOT EXISTS muse_accounts (
                id VARCHAR(64) PRIMARY KEY,
                payload LONGTEXT NOT NULL,
                created_at BIGINT NOT NULL DEFAULT 0,
                updated_at BIGINT NOT NULL DEFAULT 0
            ) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4""",
            """CREATE TABLE IF NOT EXISTS muse_tasks (
                id VARCHAR(128) PRIMARY KEY,
                payload LONGTEXT NOT NULL,
                created_at BIGINT NOT NULL DEFAULT 0,
                updated_at BIGINT NOT NULL DEFAULT 0,
                INDEX idx_muse_tasks_updated_at (updated_at)
            ) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4""",
            """CREATE TABLE IF NOT EXISTS muse_media (
                name VARCHAR(767) PRIMARY KEY,
                task_id VARCHAR(128) NOT NULL DEFAULT '',
                kind VARCHAR(32) NOT NULL DEFAULT '',
                payload LONGTEXT NOT NULL,
                created_at BIGINT NOT NULL DEFAULT 0,
                INDEX idx_muse_media_task_id (task_id),
                INDEX idx_muse_media_created_at (created_at)
            ) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4""",
            """CREATE TABLE IF NOT EXISTS muse_queue_state (
                id VARCHAR(64) PRIMARY KEY,
                payload LONGTEXT NOT NULL,
                updated_at BIGINT NOT NULL DEFAULT 0
            ) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4""",
            """CREATE TABLE IF NOT EXISTS muse_storage_meta (
                meta_key VARCHAR(128) PRIMARY KEY,
                meta_value LONGTEXT NOT NULL,
                updated_at BIGINT NOT NULL DEFAULT 0
            ) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4""",
        )
        for statement in statements:
            self._execute(statement)

    @staticmethod
    def _json(value) -> str:
        return json.dumps(value, ensure_ascii=False, separators=(",", ":"))

    def _encode_account(self, account: dict) -> str:
        raw = self._json(account).encode("utf-8")
        if not self.store_key:
            return raw.decode("utf-8")
        nonce = os.urandom(12)
        key = hashlib.sha256(self.store_key.encode("utf-8")).digest()
        encrypted = AESGCM(key).encrypt(nonce, raw, b"muse-account-v1")
        return "enc1:" + base64.urlsafe_b64encode(nonce + encrypted).decode("ascii")

    def _decode_account(self, value: str):
        if not value.startswith("enc1:"):
            return self._loads(value, None)
        if not self.store_key or AESGCM is None:
            raise RuntimeError("数据库账号记录已加密，请配置 MUSE2API_STORE_KEY")
        blob = base64.urlsafe_b64decode(value[5:].encode("ascii"))
        key = hashlib.sha256(self.store_key.encode("utf-8")).digest()
        raw = AESGCM(key).decrypt(blob[:12], blob[12:], b"muse-account-v1")
        return self._loads(raw.decode("utf-8"), None)

    @staticmethod
    def _loads(value, default):
        try:
            return json.loads(value)
        except (TypeError, ValueError):
            return default

    def _meta(self, key: str):
        rows = self._execute("SELECT meta_value FROM muse_storage_meta WHERE meta_key=%s", (key,), True)
        return rows[0][0] if rows else None

    def _set_meta(self, key: str, value: str):
        now = int(time.time())
        self._execute(
            "INSERT INTO muse_storage_meta(meta_key,meta_value,updated_at) VALUES(%s,%s,%s) "
            "ON DUPLICATE KEY UPDATE meta_value=VALUES(meta_value),updated_at=VALUES(updated_at)",
            (key, value, now),
        )

    def _backup(self, path: str):
        source = Path(path)
        if not source.is_file():
            return
        stamp = time.strftime("%Y%m%d%H%M%S", time.localtime())
        target = source.with_name(f"{source.name}.bak-{stamp}")
        shutil.copy2(source, target)

    def _import_legacy_once(self):
        if self._meta("legacy_json_import"):
            return
        try:
            # Take backups before any source file is read into the database.
            self._backup(self.cfg.accounts_file)
            self._backup(self.cfg.tasks_file)
            for account in self.accounts:
                self._upsert_account(account)
            tasks = self.tasks.values() if isinstance(self.tasks, dict) else self.tasks
            for task in tasks:
                if isinstance(task, dict):
                    self._upsert_task(task)
                    self._upsert_media_from_task(task)
            self._scan_media()
            self._set_meta("legacy_json_import", str(int(time.time())))
        except Exception:
            log.exception("Muse JSON 到 MySQL 迁移失败，保留原始 JSON 数据")
            raise

    def _load_from_mysql(self):
        account_rows = self._execute("SELECT payload FROM muse_accounts ORDER BY created_at,id", fetch=True)
        task_rows = self._execute("SELECT payload FROM muse_tasks ORDER BY created_at,id", fetch=True)
        if account_rows:
            self.accounts = [item for (payload,) in account_rows if (item := self._decode_account(payload))]
        if task_rows:
            self.tasks = {
                item["id"]: item
                for (payload,) in task_rows
                if (item := self._loads(payload, None)) and item.get("id")
            }
        self.seed_video_history_from_tasks()

    def _upsert_account(self, account: dict):
        now = int(time.time())
        self._execute(
            "INSERT INTO muse_accounts(id,payload,created_at,updated_at) VALUES(%s,%s,%s,%s) "
            "ON DUPLICATE KEY UPDATE payload=VALUES(payload),updated_at=VALUES(updated_at)",
            (account.get("id", ""), self._encode_account(account), int(account.get("created_at") or now), now),
        )

    def _upsert_task(self, task: dict):
        now = int(time.time())
        self._execute(
            "INSERT INTO muse_tasks(id,payload,created_at,updated_at) VALUES(%s,%s,%s,%s) "
            "ON DUPLICATE KEY UPDATE payload=VALUES(payload),updated_at=VALUES(updated_at)",
            (task.get("id", ""), self._json(task), int(task.get("created_at") or now), int(task.get("updated_at") or now)),
        )

    def _upsert_media(self, name: str, payload: dict, task_id: str = ""):
        now = int(time.time())
        self._execute(
            "INSERT INTO muse_media(name,task_id,kind,payload,created_at) VALUES(%s,%s,%s,%s,%s) "
            "ON DUPLICATE KEY UPDATE task_id=VALUES(task_id),kind=VALUES(kind),payload=VALUES(payload)",
            (name, task_id, str(payload.get("kind") or ""), self._json(payload), now),
        )

    def _upsert_media_from_task(self, task: dict):
        result = task.get("result")
        if not isinstance(result, dict):
            return
        name = result.get("filename")
        if name:
            self._upsert_media(name, result, str(task.get("id") or ""))

    def _scan_media(self):
        media_dir = Path(self.cfg.media_dir)
        if not media_dir.is_dir():
            return
        for path in media_dir.iterdir():
            if not path.is_file():
                continue
            payload = {
                "filename": path.name,
                "size": path.stat().st_size,
                "kind": "video" if path.suffix.lower() in {".mp4", ".webm", ".mov", ".m4v"} else "image",
                "url": f"/v1/media/{path.name}",
            }
            self._upsert_media(path.name, payload)

    def _persist_accounts(self):
        # MySQL is authoritative; JSON files are only read for one-time migration.
        for account in self.accounts:
            self._upsert_account(account)

    def _persist_tasks(self):
        # MySQL is authoritative; JSON files are only read for one-time migration.
        tasks = self.tasks.values() if isinstance(self.tasks, dict) else self.tasks
        for task in tasks:
            self._upsert_task(task)

    def add_account(self, *args, **kwargs):
        with _LOCK:
            item = super().add_account(*args, **kwargs)
            self._upsert_account(item)
            return item

    def delete_account(self, aid: str) -> bool:
        with _LOCK:
            changed = super().delete_account(aid)
            if changed:
                self._execute("DELETE FROM muse_accounts WHERE id=%s", (aid,))
            return changed

    def update_account(self, aid: str, **kw):
        with _LOCK:
            item = super().update_account(aid, **kw)
            if item:
                self._upsert_account(item)
            return item

    def record_video_success(self, aid: str):
        with _LOCK:
            completed_at = super().record_video_success(aid)
            item = super().get_account(aid)
            if item:
                self._upsert_account(item)
            return completed_at

    def mark_video_cooldown(self, aid: str, reason: str, mode: str = "quota") -> int:
        with _LOCK:
            result = super().mark_video_cooldown(aid, reason, mode)
            item = super().get_account(aid)
            if item:
                self._upsert_account(item)
            return result

    def clear_video_cooldown(self, aid: str) -> bool:
        with _LOCK:
            changed = super().clear_video_cooldown(aid)
            item = super().get_account(aid)
            if changed and item:
                self._upsert_account(item)
            return changed

    def touch_keepalive(self, aid: str, ok: bool | None = True, note: str = ""):
        with _LOCK:
            super().touch_keepalive(aid, ok, note)
            item = super().get_account(aid)
            if item:
                self._upsert_account(item)

    def mark(self, aid: str, ok: bool, note: str = ""):
        with _LOCK:
            super().mark(aid, ok, note)
            item = super().get_account(aid)
            if item:
                self._upsert_account(item)

    def create_task(self, kind: str, prompt: str) -> dict:
        with _LOCK:
            item = super().create_task(kind, prompt)
            self._upsert_task(item)
            return item

    def update_task(self, tid: str, **kw):
        with _LOCK:
            item = super().update_task(tid, **kw)
            if item:
                self._upsert_task(item)
                self._upsert_media_from_task(item)
            return item

    def delete_task(self, tid: str) -> bool:
        with _LOCK:
            changed = super().delete_task(tid)
            if changed:
                self._execute("DELETE FROM muse_tasks WHERE id=%s", (tid,))
            return changed

    def clear_tasks(self, keep: int = 0) -> int:
        with _LOCK:
            removed = super().clear_tasks(keep)
            keep_ids = tuple(self.tasks.keys())
            if keep_ids:
                placeholders = ",".join(["%s"] * len(keep_ids))
                self._execute(f"DELETE FROM muse_tasks WHERE id NOT IN ({placeholders})", keep_ids)
            else:
                self._execute("DELETE FROM muse_tasks")
            return removed

    def save_queue_state(self, state: dict):
        now = int(time.time())
        self._execute(
            "INSERT INTO muse_queue_state(id,payload,updated_at) VALUES('default',%s,%s) "
            "ON DUPLICATE KEY UPDATE payload=VALUES(payload),updated_at=VALUES(updated_at)",
            (self._json(state), now),
        )

    def load_queue_state(self) -> dict | None:
        rows = self._execute("SELECT payload FROM muse_queue_state WHERE id='default'", fetch=True)
        return self._loads(rows[0][0], None) if rows else None

    def close(self):
        try:
            self.db.close()
        finally:
            super_close = getattr(super(), "close", None)
            if super_close:
                super_close()


def build_store(cfg):
    database_url = os.environ.get("MUSE2API_DATABASE_URL") or os.environ.get("DATABASE_URL")
    if database_url and database_url.startswith(("mysql://", "mysql+pymysql://")):
        return MySQLStore(cfg, database_url)
    return Store(cfg)
