#!/usr/bin/env python3
"""Idempotent, backup-first cleanup for legacy site_user_groups.raw_payload blobs.

Only Python's standard library is used so it runs on macOS and on the NAS host.
Safety invariants:
  1. --dry-run opens the database strictly read-only (SQLite mode=ro URI).
  2. Real runs create an online SQLite backup and verify `PRAGMA integrity_check`
     plus matching site_user_groups row count on the backup BEFORE any write.
  3. Free disk space must exceed (db + wal size) * 1.2 in both DB dir and backup dir.
  4. Updates run in small `BEGIN IMMEDIATE` batches (default 50 rows) with PASSIVE
     checkpoint between batches, and are resumable on crash or interruption.
  5. wal_checkpoint(TRUNCATE) always scans (busy, log, checkpointed); busy != 0
     aborts with a non-zero exit code BEFORE VACUUM (never falsely reports success).
"""

import argparse
import json
import os
import shutil
import sqlite3
import sys
import time
from datetime import datetime, timezone


class PruneError(Exception):
    pass


class CheckpointBusyError(PruneError):
    pass


def log(message: str) -> None:
    print(message, file=sys.stderr, flush=True)


def file_size(path: str) -> int:
    return os.path.getsize(path) if os.path.exists(path) else 0


def db_stats(conn: sqlite3.Connection, db_path: str) -> dict:
    page_count = conn.execute("PRAGMA page_count").fetchone()[0]
    page_size = conn.execute("PRAGMA page_size").fetchone()[0]
    freelist = conn.execute("PRAGMA freelist_count").fetchone()[0]
    total_rows = conn.execute("SELECT COUNT(*) FROM site_user_groups").fetchone()[0]
    non_empty_rows, raw_bytes = conn.execute(
        "SELECT COUNT(*), COALESCE(SUM(length(raw_payload)), 0) "
        "FROM site_user_groups WHERE COALESCE(length(raw_payload), 0) > 0"
    ).fetchone()
    wal_path = db_path + "-wal"
    return {
        "db_bytes": file_size(db_path),
        "wal_bytes": file_size(wal_path),
        "page_count": page_count,
        "page_size": page_size,
        "freelist_count": freelist,
        "total_rows": total_rows,
        "non_empty_rows": non_empty_rows,
        "raw_payload_bytes": raw_bytes,
    }


def ensure_capacity(db_path: str, backup_dir: str) -> None:
    need = (file_size(db_path) + file_size(db_path + "-wal")) * 1.2
    for label, path in (("database directory", os.path.dirname(os.path.abspath(db_path)) or "."), ("backup directory", backup_dir)):
        free = shutil.disk_usage(path).free
        if free < need:
            raise PruneError(
                f"insufficient free disk in {label} ({path}): free={free} bytes, required>={int(need)} bytes"
            )


def verify_backup(src: sqlite3.Connection, db_path: str, backup_path: str) -> None:
    src_count = src.execute("SELECT COUNT(*) FROM site_user_groups").fetchone()[0]
    dst = sqlite3.connect(backup_path)
    try:
        rows = [r[0] for r in dst.execute("PRAGMA integrity_check").fetchall()]
        if rows != ["ok"]:
            raise PruneError(f"backup integrity_check failed: {rows[:5]}")
        dst_count = dst.execute("SELECT COUNT(*) FROM site_user_groups").fetchone()[0]
        if dst_count != src_count:
            raise PruneError(f"backup row count mismatch: backup={dst_count}, source={src_count}")
    finally:
        dst.close()


def run_truncate_checkpoint(conn: sqlite3.Connection) -> tuple:
    try:
        row = conn.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()
    except sqlite3.OperationalError as exc:
        if "locked" in str(exc).lower() or "busy" in str(exc).lower():
            raise CheckpointBusyError(f"wal_checkpoint(TRUNCATE) raised {exc}; aborting before VACUUM") from exc
        raise
    if row is None or len(row) < 3:
        raise PruneError(f"unexpected wal_checkpoint result: {row!r}")
    busy, log_frames, checkpointed = int(row[0]), int(row[1]), int(row[2])
    if busy != 0:
        raise CheckpointBusyError(
            f"wal_checkpoint(TRUNCATE) busy={busy} log={log_frames} checkpointed={checkpointed}; "
            "aborting before VACUUM (active readers/writers holding WAL)"
        )
    return busy, log_frames, checkpointed


def prune(args: argparse.Namespace) -> dict:
    started = time.monotonic()
    db_path = os.path.abspath(args.db)
    if not os.path.isfile(db_path):
        raise PruneError(f"database file not found: {db_path}")

    # 安全默认：除非显式传入 --apply，任何情况都只跑只读 dry-run（即便误传了 --backup-dir 也不写库）。
    effective_dry_run = args.dry_run or not args.apply
    if effective_dry_run and not args.dry_run:
        log("NOTICE: --apply not provided; running in read-only dry-run mode (no data will be modified)")
    if effective_dry_run:
        uri = f"file:{db_path}?mode=ro"
        conn = sqlite3.connect(uri, uri=True, timeout=args.busy_timeout_ms / 1000.0)
        try:
            stats = db_stats(conn, db_path)
            stats["quick_check"] = conn.execute("PRAGMA quick_check").fetchone()[0]
        finally:
            conn.close()
        stats.update({"ok": True, "dry_run": True, "updated_rows": 0, "elapsed_seconds": round(time.monotonic() - started, 3)})
        return stats

    log(f"APPLYING changes to database: {db_path}")

    backup_dir = os.path.abspath(args.backup_dir)
    os.makedirs(backup_dir, exist_ok=True)
    ensure_capacity(db_path, backup_dir)

    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    backup_path = os.path.join(backup_dir, f"octopus-pre-prune-{stamp}-{os.getpid()}.db")
    if os.path.exists(backup_path):
        raise PruneError(f"refusing to overwrite existing backup file: {backup_path}")

    log(f"creating online backup to {backup_path}")
    src_ro = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True, timeout=args.busy_timeout_ms / 1000.0)
    try:
        dst = sqlite3.connect(backup_path)
        try:
            src_ro.backup(dst)
        finally:
            dst.close()
        verify_backup(src_ro, db_path, backup_path)
    finally:
        src_ro.close()
    log("backup verified with integrity_check")

    conn = sqlite3.connect(db_path, isolation_level=None, timeout=args.busy_timeout_ms / 1000.0)
    try:
        before = db_stats(conn, db_path)
        # Capture pre-existing foreign key violations count so cleanup never masks or worsens them.
        fk_violations_before = len(conn.execute("PRAGMA foreign_key_check").fetchall())
        batch_size = args.batch_size
        updated_total = 0
        while True:
            conn.execute("BEGIN IMMEDIATE")
            try:
                ids = [
                    r[0]
                    for r in conn.execute(
                        "SELECT id FROM site_user_groups WHERE COALESCE(length(raw_payload), 0) > 0 "
                        "ORDER BY id LIMIT ?",
                        (batch_size,),
                    ).fetchall()
                ]
                if not ids:
                    conn.execute("COMMIT")
                    break
                placeholders = ",".join("?" for _ in ids)
                conn.execute(
                    f"UPDATE site_user_groups SET raw_payload = '' WHERE id IN ({placeholders})",
                    ids,
                )
                conn.execute("COMMIT")
            except Exception:
                if conn.in_transaction:
                    conn.execute("ROLLBACK")
                raise

            updated_total += len(ids)
            passive = conn.execute("PRAGMA wal_checkpoint(PASSIVE)").fetchone()
            log(f"pruned {len(ids)} rows (total {updated_total}); passive checkpoint={passive}")

        remaining = db_stats(conn, db_path)["non_empty_rows"]
        if remaining != 0:
            raise PruneError(f"non_empty_rows still {remaining} after pruning loop")

        run_truncate_checkpoint(conn)
        if not args.skip_vacuum:
            log("running VACUUM")
            conn.execute("VACUUM")
        run_truncate_checkpoint(conn)

        integrity = [r[0] for r in conn.execute("PRAGMA integrity_check").fetchall()]
        if integrity != ["ok"]:
            raise PruneError(f"post-prune integrity_check failed: {integrity[:5]}")
        fk_violations_after = len(conn.execute("PRAGMA foreign_key_check").fetchall())
        if fk_violations_after > fk_violations_before:
            raise PruneError(
                f"foreign_key_check violations increased from {fk_violations_before} to {fk_violations_after}"
            )
        after = db_stats(conn, db_path)
        return {
            "ok": True,
            "dry_run": False,
            "backup_path": backup_path,
            "updated_rows": updated_total,
            "before": before,
            "after": after,
            "elapsed_seconds": round(time.monotonic() - started, 3),
        }
    finally:
        conn.close()


def parse_args(argv=None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--db", required=True, help="path to octopus SQLite database")
    parser.add_argument("--backup-dir", help="directory for pre-prune verified online backup (required unless --dry-run)")
    parser.add_argument("--batch-size", type=int, default=50, help="rows per transaction (default: 50)")
    parser.add_argument("--busy-timeout-ms", type=int, default=60000, help="SQLite busy timeout in ms (default: 60000)")
    parser.add_argument("--skip-vacuum", action="store_true", help="skip VACUUM after pruning and checkpointing")
    parser.add_argument("--apply", action="store_true", help="explicitly confirm real database writes (without this flag script always runs read-only dry-run)")
    parser.add_argument("--dry-run", action="store_true", help="force read-only statistics mode (also the default when --apply is absent)")
    args = parser.parse_args(argv)
    if args.batch_size < 1 or args.batch_size > 500:
        parser.error("--batch-size must be between 1 and 500")
    if args.apply and args.dry_run:
        parser.error("--apply and --dry-run are mutually exclusive")
    if args.apply and not args.backup_dir:
        parser.error("--backup-dir is required with --apply (backup is verified before any write)")
    return args


def main(argv=None) -> int:
    args = parse_args(argv)
    try:
        result = prune(args)
    except PruneError as exc:
        print(json.dumps({"ok": False, "error": str(exc), "error_type": type(exc).__name__}, ensure_ascii=False))
        return 1
    except sqlite3.Error as exc:
        print(json.dumps({"ok": False, "error": str(exc), "error_type": "sqlite3.Error"}, ensure_ascii=False))
        return 2
    print(json.dumps(result, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    sys.exit(main())
