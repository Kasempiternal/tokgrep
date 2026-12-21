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

    def test_codex_custom_tool_call_powershell_commandcode_and_multihost_merge(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            base = pathlib.Path(tmp)
            now = dt.datetime(2026, 12, 21, 10, 0, 0, tzinfo=dt.timezone.utc)
            ts = "2026-12-21T09:00:00Z"

            # Modern Codex custom_tool_call (`exec` JS wrapper) + archived_sessions + structured error output
            codex_dir = base / ".codex" / "sessions" / "2026" / "12" / "21"
            codex_arch = base / ".codex" / "archived_sessions"
            codex_dir.mkdir(parents=True)
            codex_arch.mkdir(parents=True)
            (codex_dir / "astra.jsonl").write_text(
                "\n".join([
                    json.dumps({
                        "timestamp": ts,
                        "payload": {
                            "type": "custom_tool_call",
                            "name": "exec",
                            "input": 'text((await tools.exec_command({cmd:`tokgrep -s Foo ./Source; tokgrep map ./BuildTools`})).output)',
                        },
                    }),
                    json.dumps({
                        "timestamp": ts,
                        "payload": {
                            "type": "custom_tool_call",
                            "name": "exec",
                            "input": 'await eval(load(""))(`Get-Content ./Source/App.cpp`)',
                        },
                    }),
                    json.dumps({
                        "timestamp": ts,
                        "payload": {
                            "type": "custom_tool_call_output",
                            "output": [{"type": "input_text", "text": "tokgrep error: unknown flag \"-tpy\""}],
                        },
                    }),
                ]) + "\n",
                encoding="utf-8",
            )
            (codex_arch / "old.jsonl").write_text(
                json.dumps({
                    "timestamp": ts,
                    "payload": {
                        "type": "custom_tool_call",
                        "name": "exec",
                        "input": 'await eval(load(""))(`Select-String -Path ./src/*.py -Pattern Foo`)',
                    },
                }) + "\n",
                encoding="utf-8",
            )

            # Antigravity direct tool call + Windows PowerShell bypasses + pipe exclusion + remote exclusion
            agy_dir = base / ".gemini" / "antigravity" / "brain" / "swarm1" / ".system_generated" / "logs"
            agy_dir.mkdir(parents=True)
            (agy_dir / "transcript.jsonl").write_text(
                "\n".join([
                    json.dumps({"created_at": ts, "tool_calls": [{"name": "tokgrep_search", "args": {"pattern": "Foo", "path": "."}}]}),
                    json.dumps({"created_at": ts, "tool_calls": [{"name": "run_command", "args": {"CommandLine": "Get-ChildItem -Recurse -Filter *.cpp"}}]}),
                    json.dumps({"created_at": ts, "tool_calls": [{"name": "run_command", "args": {"CommandLine": "Get-Content app.log | Select-String error"}}]}),
                    json.dumps({"created_at": ts, "tool_calls": [{"name": "run_command", "args": {"CommandLine": "colab exec vm1 -- bash -lc 'echo ok; grep foo /tmp/x'"}}]}),
                ]) + "\n",
                encoding="utf-8",
            )

            # Command Code session (plus checkpoint file that must be skipped)
            cc_dir = base / ".commandcode" / "projects" / "demo"
            cc_dir.mkdir(parents=True)
            (cc_dir / "s1.jsonl").write_text(
                json.dumps({"timestamp": ts, "message": {"content": [{"type": "tool_use", "name": "grep", "input": {"pattern": "Foo"}}]}}),
                encoding="utf-8",
            )
            (cc_dir / "s1.checkpoints.jsonl").write_text(
                json.dumps({"timestamp": ts, "message": {"content": [{"type": "tool_use", "name": "grep", "input": {"pattern": "SkipMe"}}]}}),
                encoding="utf-8",
            )

            t_win = base / "win_tel.jsonl"
            t_win.write_text(
                json.dumps({
                    "ts": ts,
                    "os": "windows",
                    "repo_id": "11223344",
                    "cmd": "cli:search",
                    "mode": "compact",
                    "raw_bytes": 12000,
                    "emitted_bytes": 2000,
                    "files_matched": 3,
                    "elapsed_ms": 15.0,
                }) + "\n",
                encoding="utf-8",
            )
            win_payload, win_daily = collect_telemetry.collect(
                hours=24.0,
                telemetry_paths=[t_win],
                home_dir=base,
                now_utc=now,
                include_full_history=True,
                host_name="windows",
            )
            sess = win_payload["session_audit"]
            self.assertEqual(sess["by_harness"]["codex"]["tokgrep_cli"], 2)
            self.assertEqual(sess["by_harness"]["codex"]["tokgrep_mcp"], 0)
            self.assertEqual(sess["by_harness"]["codex"]["raw_shell_search"], 1)
            self.assertEqual(sess["by_harness"]["antigravity"]["tokgrep_mcp"], 1)
            self.assertEqual(sess["by_harness"]["antigravity"]["raw_shell_search"], 1)
            self.assertEqual(sess["by_harness"]["antigravity"]["excluded_remote_or_pipe_grep"], 2)
            self.assertEqual(sess["by_harness"]["command_code"]["native_search"], 1)
            self.assertEqual(sess["tokgrep_error_turns"]["cli_unknown_flag"], 1)
            self.assertEqual(sess["shell_bypass_reasons"]["powershell_select_string"], 1)
            self.assertEqual(sess["shell_bypass_reasons"]["powershell_gci_recurse"], 1)
            self.assertEqual(sess["search_to_read_chaining"]["tokgrep_scope"]["followed_by_read"], 1)
            self.assertEqual(sess["search_to_read_chaining"]["tokgrep_non_scope"]["followed_by_read"], 1)
            self.assertIn("full_history_session_audit", win_payload)

            # Multi-host merge preserves both macOS and Windows totals bottom-up
            t_mac = base / "mac_tel.jsonl"
            t_mac.write_text(
                json.dumps({
                    "ts": ts,
                    "os": "darwin",
                    "repo_id": "aabbccdd",
                    "cmd": "mcp:tokgrep_search",
                    "mode": "compact",
                    "raw_bytes": 8000,
                    "emitted_bytes": 1000,
                    "files_matched": 2,
                    "elapsed_ms": 10.0,
                }) + "\n",
                encoding="utf-8",
            )
            mac_payload, mac_daily = collect_telemetry.collect(
                hours=24.0,
                telemetry_paths=[t_mac],
                home_dir=base / "empty_home",
                now_utc=now,
                host_name="macos",
            )
            merged, merged_daily = collect_telemetry.merge_host_snapshots(
                {"macos": mac_payload, "windows": win_payload},
                {"macos": mac_daily, "windows": win_daily},
            )
            self.assertEqual(merged["hosts_included"], ["macos", "windows"])
            self.assertEqual(merged["cumulative_telemetry"]["calls"], 2)
            self.assertEqual(sum(r["calls"] for r in merged_daily), 2)
            self.assertEqual(merged["hosts"]["macos"]["calls"], 1)
            self.assertEqual(merged["hosts"]["windows"]["calls"], 1)

            # OSS audit catches Windows user paths too
            import oss_audit
            leak_dir = base / "leak_repo"
            leak_dir.mkdir()
            fake_win_path = "C:" + "\\\\" + "Users" + "\\\\" + "secret_fixture" + "\\\\" + "repo"
            (leak_dir / "bad.json").write_text('{"p": "' + fake_win_path + '"}\n', encoding="utf-8")
            findings = oss_audit.audit_repo(str(leak_dir))
            self.assertTrue(any("hardcoded local user path" in f for f in findings), findings)


if __name__ == "__main__":
    unittest.main()
