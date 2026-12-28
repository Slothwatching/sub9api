"""Regression tests for CI skipping and the required merge gate."""

import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from ci_scope import FULL_JOBS, changed_paths, documentation_only, gate_errors, main, touches_apple_container


class ScopeTests(unittest.TestCase):
    def test_docs_and_runtime_boundary(self):
        self.assertTrue(documentation_only(["README.md", "AGENTS.md", "docs/DECISIONS.md", ".github/CODEOWNERS"]))
        for path in ["docs/legal/terms.md", "frontend/src/i18n/zh.ts", "backend/prompt.md",
                     "deploy/DOCKER.md", "docs/tool.py", "Dockerfile", ".dockerignore",
                     ".github/workflows/backend-ci.yml", "tools/ci_scope.py", "unknown.txt"]:
            with self.subTest(path=path):
                self.assertFalse(documentation_only(["README.md", path]))
        self.assertFalse(documentation_only([]))

    def test_gate_rejects_failure_cancellation_and_unexpected_skip(self):
        for mode in ("true", "false"):
            expected = "success" if mode == "true" else "skipped"
            needs = {name: {"result": expected} for name in FULL_JOBS}
            needs["changes"] = {"result": "success", "outputs": {"full": mode}}
            self.assertEqual(gate_errors(needs), [])
            for result in ("failure", "cancelled", "skipped" if mode == "true" else "success"):
                needs["test-unit"]["result"] = result
                self.assertIn("test-unit", gate_errors(needs))
        for changes in ({}, {"result": "failure"}, {"result": "success", "outputs": {"full": ""}}):
            self.assertTrue(gate_errors({"changes": changes}))

    def test_renamed_runtime_file_is_not_documentation(self):
        with tempfile.TemporaryDirectory() as directory:
            def git(*args):
                return subprocess.check_output(["git", "-C", directory, *args], text=True).strip()
            git("init", "-q")
            git("config", "user.name", "CI test")
            git("config", "user.email", "ci@example.invalid")
            Path(directory, "runtime.py").write_text("print('example')\n")
            git("add", ".")
            git("commit", "-qm", "runtime")
            base = git("rev-parse", "HEAD")
            git("mv", "runtime.py", "README.md")
            git("commit", "-qm", "rename")
            head = git("rev-parse", "HEAD")
            previous = os.getcwd()
            try:
                os.chdir(directory)
                paths = changed_paths(base, head)
            finally:
                os.chdir(previous)
            self.assertEqual(set(paths), {"runtime.py", "README.md"})
            self.assertFalse(documentation_only(paths))

    def test_manual_and_missing_push_base_run_full(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory, "output")
            event = Path(directory, "event.json")
            event.write_text(json.dumps({"before": "0" * 40, "after": "1" * 40}))
            for name in ("workflow_dispatch", "push"):
                with patch.dict(os.environ, {"GITHUB_EVENT_NAME": name, "GITHUB_EVENT_PATH": str(event),
                                             "GITHUB_OUTPUT": str(output)}), patch("sys.argv", ["ci_scope.py"]):
                    with patch("ci_scope.changed_paths", side_effect=ValueError("missing base")):
                        main()
                self.assertIn("full=true", output.read_text())
                self.assertIn("apple_container=true", output.read_text())
                output.unlink()

    def test_pr_uses_whole_branch_and_push_uses_before_after(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory, "output")
            event = Path(directory, "event.json")
            base, head, ancestor = "a" * 40, "b" * 40, "c" * 40
            scenarios = [
                ("pull_request", {"pull_request": {"base": {"sha": base}, "head": {"sha": head}}}, ancestor),
                ("push", {"before": base, "after": head}, base),
            ]
            for name, payload, expected_base in scenarios:
                event.write_text(json.dumps(payload))
                for paths, expected in [(["README.md"], "false"), (["backend/app.go", "README.md"], "true")]:
                    with patch.dict(os.environ, {"GITHUB_EVENT_NAME": name, "GITHUB_EVENT_PATH": str(event),
                                                 "GITHUB_OUTPUT": str(output)}), patch("sys.argv", ["ci_scope.py"]):
                        with patch("ci_scope.subprocess.check_output", return_value=ancestor + "\n"), \
                             patch("ci_scope.changed_paths", return_value=paths) as diff:
                            main()
                            diff.assert_called_once_with(expected_base, head)
                    self.assertEqual(output.read_text().strip(), f"full={expected}\napple_container=false")
                    output.unlink()

    def test_apple_container_scope_and_gate(self):
        self.assertFalse(touches_apple_container(["backend/app.go", "deploy/Caddyfile"]))
        self.assertTrue(touches_apple_container(["deploy/apple-container.sh"]))
        self.assertTrue(touches_apple_container(["deploy/tests/apple-container-test.sh"]))
        self.assertTrue(touches_apple_container(["deploy/tests/fixtures/bin/container"]))

        needs = {name: {"result": "success"} for name in FULL_JOBS}
        needs["changes"] = {"result": "success", "outputs": {"full": "true", "apple_container": "false"}}
        needs["shell-macos"] = {"result": "skipped"}
        self.assertEqual(gate_errors(needs), [])
        needs["shell-macos"] = {"result": "failure"}
        self.assertIn("shell-macos", gate_errors(needs))

        needs["changes"]["outputs"]["apple_container"] = "true"
        needs["shell-macos"] = {"result": "skipped"}
        self.assertIn("shell-macos", gate_errors(needs))
        needs["shell-macos"] = {"result": "success"}
        self.assertEqual(gate_errors(needs), [])

    def test_release_ready_needs_matches_ci_scope(self):
        repo_root = Path(__file__).resolve().parent.parent
        workflow = (repo_root / ".github/workflows/backend-ci.yml").read_text(encoding="utf-8")
        match = re.search(r"(?ms)^  release-ready:\n.*?^    needs:\s*\[([^\]]+)\]", workflow)
        self.assertIsNotNone(match, "Could not find release-ready needs list in backend-ci.yml")
        needs = {item.strip() for item in match.group(1).split(",") if item.strip()}
        self.assertEqual(needs, FULL_JOBS | {"changes", "shell-macos"})

    def test_service_unit_shards_are_exhaustive_and_disjoint(self):
        repo_root = Path(__file__).resolve().parent.parent
        workflow = (repo_root / ".github/workflows/backend-ci.yml").read_text(encoding="utf-8")
        patterns = [
            re.compile(pat)
            for pat in re.findall(r"run_pattern:\s*'([^']+)'", workflow)
        ]
        self.assertEqual(len(patterns), 4, f"Expected 4 non-empty service shard patterns, got {patterns}")

        synthetic = [
            "Test", "TestA", "TestC", "TestD", "TestH", "TestI", "TestO",
            "TestP", "TestZ", "Test_underscore", "Test123", "Testlower",
            "FuzzFoo", "ExampleBar",
        ]
        for name in synthetic:
            hits = [p.pattern for p in patterns if p.search(name)]
            self.assertEqual(len(hits), 1, f"Synthetic {name} matched {hits}")

        svc_dir = repo_root / "backend/internal/service"
        uncovered, overlapped = [], []
        checked = 0
        for path in sorted(svc_dir.glob("*_test.go")):
            text = path.read_text(encoding="utf-8", errors="replace")
            tag_match = re.search(r"^//go:build\s+(.+)$", text[:300], re.M)
            if tag_match and tag_match.group(1).strip() == "!unit":
                continue
            for fn_match in re.finditer(r"^func\s+((?:Test|Example|Fuzz)\w*)\s*\(", text, re.M):
                name = fn_match.group(1)
                if name == "TestMain":
                    continue
                checked += 1
                hits = [p.pattern for p in patterns if p.search(name)]
                if not hits:
                    uncovered.append((path.name, name))
                elif len(hits) > 1:
                    overlapped.append((path.name, name, hits))
        self.assertGreater(checked, 0)
        self.assertEqual(uncovered, [], f"Uncovered service tests: {uncovered[:10]}")
        self.assertEqual(overlapped, [], f"Overlapped service tests: {overlapped[:10]}")


if __name__ == "__main__":
    unittest.main()
