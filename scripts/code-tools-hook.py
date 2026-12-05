#!/usr/bin/env python3
"""Claude Code hook: point an agent to the gopls MCP tools.

The repository connects the gopls MCP server (.mcp.json), and
.claude/rules/gopls.md says when to use it. Agents often search for a Go
symbol with Grep and skip the gopls tools. Grep also finds comments, strings
and other symbols with the same name. go_symbol_references finds the exact
references.

Usage (from .claude/settings.json):
    code-tools-hook.py pre       PreToolUse hook of the Grep tool
    code-tools-hook.py post      PostToolUse hook of Edit, MultiEdit and Write
    code-tools-hook.py --selftest

pre: the first Grep in a session for a Go symbol name gets a deny with the
reason. The reason names the gopls tools. A second Grep for the same name
runs, so an agent without the gopls server loses one call only.

post: after the first edit of a Go file in a session, the hook adds a
reminder to run go_diagnostics on that file.

The hook is guidance, not a security control. On a malformed input or an
error it prints nothing and exits 0, so the tool call runs.

The hook keeps a marker file for each reminder in a directory for the
session under the temporary directory.

Standard library only.
"""

import hashlib
import json
import os
import re
import sys
import tempfile
import unittest

# A Go symbol: Name, pkg.Name or Type.Method. One optional \b at each end.
SYMBOL = re.compile(r"^(?:\\b)?([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)?)(?:\\b)?$")

# Directories that hold no Go code. A Grep there is a text search.
TEXT_DIRS = ("docs/", "openspec/", "deploy/", ".agents/", ".claude/", ".opencode/")

DENY_REASON = (
    "The pattern {name} is a Go symbol. Use the gopls MCP tools: go_search finds the "
    "definition and go_symbol_references finds each reference. Grep also finds comments "
    "and strings. If the gopls tools are not connected, send the same Grep again. It "
    "will run."
)

POST_CONTEXT = (
    "The Go file {path} changed. When the edits of this step are complete, run the gopls "
    "tool go_diagnostics with this path before go test."
)


def is_symbol(pattern):
    """Return the symbol name if the pattern is one Go symbol, else None.

    A one-word lowercase pattern such as "config" is usually a text search,
    so a name must start with an uppercase letter, contain a dot, or have an
    uppercase letter after its first letter.
    """
    if not isinstance(pattern, str):
        return None
    match = SYMBOL.match(pattern)
    if match is None:
        return None
    name = match.group(1)
    if len(name) < 3:
        return None
    if name[0].isupper() or "." in name or any(c.isupper() for c in name[1:]):
        return name
    return None


def go_scope(tool_input):
    """Return True if the Grep searches Go files."""
    file_type = tool_input.get("type")
    glob = tool_input.get("glob")
    path = tool_input.get("path")
    if isinstance(file_type, str) and file_type:
        return file_type == "go"
    if isinstance(glob, str) and glob:
        return ".go" in glob
    if isinstance(path, str) and path:
        rel = path
        root = os.environ.get("CLAUDE_PROJECT_DIR", "")
        if root and rel.startswith(root.rstrip("/") + "/"):
            rel = rel[len(root.rstrip("/")) + 1 :]
        if (rel.rstrip("/") + "/").startswith(TEXT_DIRS):
            return False
        base = os.path.basename(rel.rstrip("/"))
        if "." in base and not base.endswith(".go"):
            return False
    return True


def state_dir(session_id):
    """Return the marker directory of the session, or None."""
    if not isinstance(session_id, str) or not session_id:
        return None
    safe = re.sub(r"[^A-Za-z0-9_-]", "_", session_id)[:128]
    return os.path.join(tempfile.gettempdir(), "opendustpan-code-tools-hook", safe)


def first_time(directory, key):
    """Record key for the session. Return True if it was not recorded before."""
    if directory is None:
        return True
    os.makedirs(directory, mode=0o700, exist_ok=True)
    marker = os.path.join(directory, hashlib.sha256(key.encode()).hexdigest()[:32])
    try:
        fd = os.open(marker, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    except FileExistsError:
        return False
    os.close(fd)
    return True


def pre(event):
    """Return the hook output for a PreToolUse event, or None."""
    if event.get("tool_name") != "Grep":
        return None
    tool_input = event.get("tool_input")
    if not isinstance(tool_input, dict):
        return None
    name = is_symbol(tool_input.get("pattern"))
    if name is None or not go_scope(tool_input):
        return None
    if not first_time(state_dir(event.get("session_id")), "grep:" + name):
        return None
    return {
        "hookSpecificOutput": {
            "hookEventName": "PreToolUse",
            "permissionDecision": "deny",
            "permissionDecisionReason": DENY_REASON.format(name=name),
        }
    }


def post(event):
    """Return the hook output for a PostToolUse event, or None."""
    if event.get("tool_name") not in ("Edit", "MultiEdit", "Write"):
        return None
    tool_input = event.get("tool_input")
    if not isinstance(tool_input, dict):
        return None
    path = tool_input.get("file_path")
    if not isinstance(path, str) or not path.endswith(".go"):
        return None
    if not first_time(state_dir(event.get("session_id")), "edit:" + path):
        return None
    # Keep CR and LF out of the text that goes into the context.
    clean = path.replace("\r", "").replace("\n", "")
    return {
        "hookSpecificOutput": {
            "hookEventName": "PostToolUse",
            "additionalContext": POST_CONTEXT.format(path=clean),
        }
    }


def main(argv):
    if len(argv) == 2 and argv[1] == "--selftest":
        suite = unittest.defaultTestLoader.loadTestsFromTestCase(SelfTest)
        result = unittest.TextTestRunner(stream=sys.stderr, verbosity=0).run(suite)
        return 0 if result.wasSuccessful() else 1
    if len(argv) != 2 or argv[1] not in ("pre", "post"):
        print("usage: code-tools-hook.py pre|post|--selftest", file=sys.stderr)
        return 2
    try:
        event = json.load(sys.stdin)
        if not isinstance(event, dict):
            return 0
        out = pre(event) if argv[1] == "pre" else post(event)
    except (ValueError, OSError):
        # Guidance only: an error must not stop the tool call.
        return 0
    if out is not None:
        json.dump(out, sys.stdout)
    return 0


class SelfTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.old = tempfile.tempdir
        tempfile.tempdir = self.tmp.name

    def tearDown(self):
        tempfile.tempdir = self.old
        self.tmp.cleanup()

    def test_is_symbol(self):
        cases = {
            "Policy": "Policy",
            "MinVersionFor": "MinVersionFor",
            "tlspolicy.New": "tlspolicy.New",
            "\\bNewServer\\b": "NewServer",
            "minVersion": "minVersion",
            "config": None,
            "Ab": None,
            "MinVersion: tls": None,
            "func New(": None,
            "foo|Bar": None,
            "": None,
            None: None,
            7: None,
        }
        for pattern, want in cases.items():
            with self.subTest(pattern=pattern):
                self.assertEqual(is_symbol(pattern), want)

    def test_go_scope(self):
        cases = [
            ({}, True),
            ({"type": "go"}, True),
            ({"type": "md"}, False),
            ({"glob": "**/*.go"}, True),
            ({"glob": "*.md"}, False),
            ({"path": "internal/cli"}, True),
            ({"path": "docs/adr"}, False),
            ({"path": "openspec/changes/x"}, False),
            ({"path": "GLOSSARY.md"}, False),
            ({"path": "pkg/dustpan/dustpan.go"}, True),
        ]
        for tool_input, want in cases:
            with self.subTest(tool_input=tool_input):
                self.assertEqual(go_scope(tool_input), want)

    def test_pre_denies_once(self):
        event = {"tool_name": "Grep", "session_id": "s1", "tool_input": {"pattern": "NewServer"}}
        first = pre(event)
        self.assertEqual(first["hookSpecificOutput"]["permissionDecision"], "deny")
        self.assertIn("go_symbol_references", first["hookSpecificOutput"]["permissionDecisionReason"])
        self.assertIsNone(pre(event))
        other = dict(event, session_id="s2")
        self.assertIsNotNone(pre(other))

    def test_pre_ignores(self):
        cases = [
            {"tool_name": "Glob", "session_id": "s", "tool_input": {"pattern": "NewServer"}},
            {"tool_name": "Grep", "session_id": "s", "tool_input": {"pattern": "a text search"}},
            {"tool_name": "Grep", "session_id": "s", "tool_input": {"pattern": "Policy", "path": "docs"}},
            {"tool_name": "Grep", "session_id": "s", "tool_input": "Policy"},
        ]
        for event in cases:
            with self.subTest(event=event):
                self.assertIsNone(pre(event))

    def test_post_once_per_file(self):
        event = {"tool_name": "Edit", "session_id": "s", "tool_input": {"file_path": "/r/a.go"}}
        first = post(event)
        self.assertIn("go_diagnostics", first["hookSpecificOutput"]["additionalContext"])
        self.assertIsNone(post(event))
        self.assertIsNone(post({"tool_name": "Edit", "session_id": "s", "tool_input": {"file_path": "/r/a.md"}}))

    def test_post_strips_line_breaks(self):
        event = {"tool_name": "Write", "session_id": "s", "tool_input": {"file_path": "/r/x\nINJECT\r.go"}}
        text = post(event)["hookSpecificOutput"]["additionalContext"]
        self.assertNotIn("\n", text)
        self.assertNotIn("\r", text)

    def test_session_id_is_contained(self):
        directory = state_dir("../../etc")
        self.assertEqual(os.path.dirname(os.path.dirname(directory)), tempfile.gettempdir())
        self.assertIsNone(state_dir(""))
        self.assertIsNone(state_dir(None))


if __name__ == "__main__":
    sys.exit(main(sys.argv))
