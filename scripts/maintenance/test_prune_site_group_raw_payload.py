#!/usr/bin/env python3
import importlib.util
import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "prune_site_group_raw_payload.py")


def load_module():
    spec = importlib.util.spec_from_file_location("prune_mod", SCRIPT)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class PruneRawPayloadScriptTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.db_path = os.path.join(self.tmp.name, "octopus.db")
        self.backup_dir = os.path.join(self.tmp.name, "backups")
        self._seed_db()

    def _seed_db(self):
        conn = sqlite3.connect(self.db_path)
        try:
            conn.execute("PRAGMA journal_mode=WAL")
            conn.execute(
                "CREATE TABLE site_user_groups (id INTEGER PRIMARY KEY AUTOINCREMENT, group_key TEXT NOT NULL, raw_payload TEXT)"
            )
            rows = [(f"g{i}", "") for i in range(4)] + [(f"big{i}", "x" * 100000) for i in range(3)]
            conn.executemany("INSERT INTO site_user_groups (group_key, raw_payload) VALUES (?, ?)", rows)
            conn.commit()
            conn.execute("PRAGMA wal_checkpoint(TRUNCATE)")
        finally:
            conn.close()

    def _run(self, *extra):
        proc = subprocess.run(
            [sys.executable, SCRIPT, "--db", self.db_path, *extra],
            capture_output=True,
            text=True,
            timeout=30,
        )
        payload = json.loads(proc.stdout.strip().splitlines()[-1])
        return proc.returncode, payload

    def _total_blob_bytes(self):
        conn = sqlite3.connect(self.db_path)
        try:
            return conn.execute("SELECT COALESCE(SUM(length(raw_payload)), 0) FROM site_user_groups").fetchone()[0]
        finally:
            conn.close()

    def test_dry_run_is_strictly_read_only(self):
        before_size = os.path.getsize(self.db_path)
        code, out = self._run("--dry-run")
        self.assertEqual(code, 0, out)
        self.assertTrue(out["ok"] and out["dry_run"])
        self.assertEqual(out["non_empty_rows"], 3)
        self.assertEqual(out["raw_payload_bytes"], 300000)
        self.assertEqual(os.path.getsize(self.db_path), before_size)
        self.assertFalse(os.path.exists(self.backup_dir))

    def test_default_without_apply_is_read_only_even_with_backup_dir(self):
        code, out = self._run("--backup-dir", self.backup_dir)
        self.assertEqual(code, 0, out)
        self.assertTrue(out["dry_run"])
        self.assertEqual(self._total_blob_bytes(), 300000)
        self.assertFalse(os.path.exists(self.backup_dir) and os.listdir(self.backup_dir))

    def test_real_apply_verifies_backup_shrinks_db_and_is_idempotent(self):
        code, out1 = self._run("--apply", "--backup-dir", self.backup_dir, "--batch-size", "1", "--busy-timeout-ms", "500")
        self.assertEqual(code, 0, out1)
        self.assertTrue(out1["ok"])
        self.assertEqual(out1["updated_rows"], 3)
        self.assertEqual(out1["after"]["non_empty_rows"], 0)
        self.assertEqual(out1["after"]["raw_payload_bytes"], 0)
        self.assertLess(out1["after"]["db_bytes"], out1["before"]["db_bytes"] // 2)
        self.assertLess(out1["after"]["wal_bytes"], 64 * 1024)

        bconn = sqlite3.connect(out1["backup_path"])
        try:
            remaining_blob = bconn.execute("SELECT COALESCE(SUM(length(raw_payload)), 0) FROM site_user_groups").fetchone()[0]
            self.assertEqual(remaining_blob, 300000)
            self.assertEqual(bconn.execute("PRAGMA integrity_check").fetchone()[0], "ok")
        finally:
            bconn.close()

        code, out2 = self._run("--apply", "--backup-dir", self.backup_dir, "--busy-timeout-ms", "500")
        self.assertEqual(code, 0, out2)
        self.assertEqual(out2["updated_rows"], 0)

    def test_apply_requires_backup_dir(self):
        proc = subprocess.run(
            [sys.executable, SCRIPT, "--db", self.db_path, "--apply"],
            capture_output=True,
            text=True,
            timeout=10,
        )
        self.assertNotEqual(proc.returncode, 0)
        self.assertEqual(self._total_blob_bytes(), 300000)

    def test_busy_reader_blocks_truncate_checkpoint_then_resumes_cleanly(self):
        reader = sqlite3.connect(self.db_path, isolation_level=None, timeout=1)
        try:
            reader.execute("BEGIN")
            reader.execute("SELECT COUNT(*) FROM site_user_groups").fetchall()
            mod = load_module()
            args = mod.parse_args([
                "--db", self.db_path, "--apply", "--backup-dir", self.backup_dir,
                "--batch-size", "50", "--busy-timeout-ms", "250",
            ])
            with self.assertRaises(mod.CheckpointBusyError):
                mod.prune(args)
        finally:
            reader.close()

        code, out = self._run("--apply", "--backup-dir", self.backup_dir, "--busy-timeout-ms", "500")
        self.assertEqual(code, 0, out)
        self.assertTrue(out["ok"])
        self.assertEqual(out["after"]["non_empty_rows"], 0)

    def test_insufficient_disk_guard_refuses_before_backup(self):
        mod = load_module()
        fake_usage = type("Usage", (), {"total": 100, "used": 99, "free": 1024})()
        args = mod.parse_args([
            "--db", self.db_path, "--apply", "--backup-dir", self.backup_dir, "--busy-timeout-ms", "300",
        ])
        with mock.patch.object(mod.shutil, "disk_usage", return_value=fake_usage):
            with self.assertRaises(mod.PruneError):
                mod.prune(args)
        self.assertFalse(os.path.exists(self.backup_dir) and os.listdir(self.backup_dir))
        self.assertEqual(self._total_blob_bytes(), 300000)


if __name__ == "__main__":
    unittest.main()
