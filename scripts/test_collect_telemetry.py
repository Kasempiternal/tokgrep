#!/usr/bin/env python3
"""Unit tests for scripts/collect_telemetry.py."""
from __future__ import annotations

import datetime as dt
import json
import pathlib
import tempfile
import unittest

import collect_telemetry


class CollectTelemetryTest(unittest.TestCase):
    def test_dedup_reconciliation_and_session_classification(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            base = pathlib.Path(tmp)
            t1 = base / "agrep_tel.jsonl"
            t2 = base / "tokgrep_tel.jsonl"

            dup_row = {
                "ts": "2026-12-01T10:00:00Z",
                "repo_id": "a1b2c3d4",
                "cmd": "mcp:agrep_search",
                "mode": "compact",
                "raw_bytes": 60000,
                "emitted_bytes": 4000,
                "files_matched": 8,
                "elapsed_ms": 18.5,
            }
            tiny_row = {
                "ts": "2026-12-01T11:00:00Z",
                "repo_id": "e5f60718",
                "cmd": "mcp:tokgrep_search",
                "mode": "compact",
                "raw_bytes": 200,
                "emitted_bytes": 480,
                "files_matched": 1,
                "elapsed_ms": 9.2,
            }
            rec_row = {
                "ts": "2026-11-30T08:00:00Z",
                "repo_id": "a1b2c3d4",
                "cmd": "cli:scope",
                "mode": "scope",
                "raw_bytes": 8200,
                "emitted_bytes": 1600,
                "files_matched": 2,
                "elapsed_ms": 14.0,
                "fallback": True,
                "fallback_stage": "snake_camel",
            }
            t1.write_text(json.dumps(dup_row) + "\n" + json.dumps(rec_row) + "\n", encoding="utf-8")
            dup_alias = dict(dup_row, cmd="mcp:tokgrep_search")
            t2.write_text(json.dumps(dup_alias) + "\n" + json.dumps(tiny_row) + "\n", encoding="utf-8")

            fake_user_dir = "/" + "Users" + "/secret_fixture"
            claude_dir = base / ".claude" / "projects" / "demo"
            claude_dir.mkdir(parents=True)
            (claude_dir / "s1.jsonl").write_text(
                "\n".join([
                    json.dumps({"timestamp": "2026-11-25T10:00:00Z", "message": {"content": [{"type": "tool_use", "name": "Bash", "input": {"command": "grep -rn stale_old_turn src/"}}]}}),
                    json.dumps({"timestamp": "2026-12-01T09:00:00Z", "message": {"content": [{"type": "tool_use", "name": "Bash", "input": {"command": "kubectl exec pod-1 -- bash -lc 'echo ok; grep -E vllm /tmp/run.log'"}}]}}),
                    json.dumps({"timestamp": "2026-12-01T09:05:00Z", "message": {"content": [{"type": "tool_use", "name": "Bash", "input": {"command": "ps aux | grep python"}}]}}),
                    json.dumps({"timestamp": "2026-12-01T10:00:00Z", "message": {"content": [{"type": "tool_use", "name": "mcp__tokgrep__tokgrep_scope", "input": {"pattern": " secret_path ", "path": fake_user_dir}}]}}),
                    json.dumps({"timestamp": "2026-12-01T10:01:00Z", "message": {"content": [{"type": "tool_use", "name": "Edit", "input": {"file_path": fake_user_dir + "/a.py"}}]}}),
                    json.dumps({"timestamp": "2026-12-01T10:02:00Z", "message": {"content": [{"type": "tool_use", "name": "Read", "input": {"file_path": fake_user_dir + "/b.py"}}]}}),
                    json.dumps({"timestamp": "2026-12-01T10:03:00Z", "message": {"content": [{"type": "tool_use", "name": "Bash", "input": {"command": "rg -C 3 foo src/"}}]}}),
                    json.dumps({"timestamp": "2026-12-01T10:04:00Z", "message": {"content": [{"type": "tool_use", "name": "Read", "input": {"file_path": fake_user_dir + "/a.py"}}]}}),
                    json.dumps({"timestamp": "2026-12-01T10:05:00Z", "message": {"content": [{"type": "tool_result", "content": 'error: unknown argument "budget" for tokgrep_batch'}]}}),
                    json.dumps({"timestamp": "2026-12-01T10:06:00Z", "message": {"content": [{"type": "tool_result", "content": 'tokgrep error: unknown map flag --depth'}]}}),
                ]) + "\n",
                encoding="utf-8",
            )

            agy_dir = base / ".gemini" / "antigravity" / "brain" / "sess1" / ".system_generated" / "logs"
            agy_dir.mkdir(parents=True)
            (agy_dir / "transcript.jsonl").write_text(
                "\n".join([
                    json.dumps({"created_at": "2026-12-01T10:10:00Z", "type": "PLANNER_RESPONSE", "thinking": 'error: unknown argument "budget" for tokgrep_batch'}),
                    json.dumps({"created_at": "2026-12-01T10:11:00Z", "type": "GENERIC", "status": "DONE", "content": "Showing lines 1-2 of 2\n1: tokgrep error: unknown map flag --depth"}),
                    json.dumps({"created_at": "2026-12-01T10:12:00Z", "type": "GENERIC", "status": "DONE", "content": "Command exited with code 0.\n\nCommand output:\ntokgrep error: unknown map flag --depth\n"}),
                    json.dumps({"created_at": "2026-12-01T10:13:00Z", "type": "GENERIC", "status": "ERROR", "error": 'error: unknown argument "scope" for tokgrep_search'}),
                    json.dumps({"created_at": "2026-12-01T10:14:00Z", "type": "GENERIC", "status": "DONE", "content": "Command exited with code 2.\n\nCommand output:\ntokgrep error: unknown map flag -d\n"}),
                ]) + "\n",
                encoding="utf-8",
            )

            now = dt.datetime(2026, 12, 1, 12, 0, 0, tzinfo=dt.timezone.utc)
            payload, daily = collect_telemetry.collect(
                hours=24.0,
                tz_name="Europe/Madrid",
                telemetry_paths=[t1, t2],
                home_dir=base,
                now_utc=now,
            )

            cum = payload["cumulative_telemetry"]
            self.assertEqual(cum["calls"], 3)
            self.assertEqual(sum(m["calls"] for m in cum["by_mode"].values()), 3)
            self.assertEqual(sum(r["calls"] for r in daily), 3)
            self.assertEqual(cum["raw_overflows_gt_46kb"], 1)
            self.assertEqual(cum["tiny_result_overhead_calls"], 1)
            self.assertEqual(cum["fallback_recovered"], 1)
            self.assertEqual(payload["window_telemetry"]["calls"], 2)

            sess = payload["session_audit"]
            self.assertEqual(sess["search_actions"], 2)
            self.assertEqual(sess["tokgrep_actions"], 1)
            self.assertEqual(sess["excluded_remote_or_pipe_grep"], 2)
            self.assertEqual(sess["shell_bypass_reasons"], {"context_window_flags_CAB": 1})
            self.assertEqual(sess["tokgrep_error_turns"], {"mcp_unknown_arg": 2, "cli_unknown_flag": 2})
            self.assertEqual(sess["search_to_read_chaining"]["tokgrep_scope"]["followed_by_read"], 0)
            self.assertEqual(sess["search_to_read_chaining"]["raw_or_native"]["followed_by_read"], 1)
            blob = json.dumps(payload)
            self.assertNotIn(fake_user_dir, blob)
            self.assertNotIn("secret_path", blob)
            self.assertEqual(collect_telemetry._classify_shell_cmd("tokgrep scope 'foo' src/"), "tokgrep_scope")
            md_96 = collect_telemetry.render_markdown(dict(payload, window_hours=96.0))
            self.assertIn("Last 96h", md_96)
            self.assertNotIn("Last 24h", md_96)


if __name__ == "__main__":
    unittest.main()
