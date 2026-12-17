#!/usr/bin/env bash
# Run scripts/move-package.sh pkg/old internal/new on a clean checkout.
# Review the diff and refresh the SDK snapshot after the move.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
python3 -I - "$@" <<'PY'
import os
from pathlib import Path
import re
import subprocess
import sys


def git(*args):
    return subprocess.check_output(["git", *args])


if len(sys.argv) != 3 or not all(
    re.fullmatch(r"(pkg|internal)(/[a-zA-Z0-9_-]+)+", name) for name in sys.argv[1:]
):
    sys.exit("usage: scripts/move-package.sh <from> <to> (paths under pkg/ or internal/)")
src, dst = map(Path, sys.argv[1:])
if git("status", "--porcelain", "--untracked-files=all"):
    sys.exit("Start with a clean checkout.")
for path in (src, dst):
    if any(part.is_symlink() for part in (path, *path.parents)):
        sys.exit("A package path contains a symbolic link.")
if not src.is_dir() or dst.exists() or src in dst.parents or not git("ls-files", "--", str(src)):
    sys.exit("Use a tracked source directory and a new destination.")
if git("ls-files", "--others", "--", str(src)):
    sys.exit("Remove untracked files from the source directory first.")

module = "opendustpan.org/opendustpan/"
changes = {}
for raw in git("ls-files", "-z").split(b"\0"):
    path = Path(os.fsdecode(raw))
    if path.suffix == ".go":
        prefix = module
    elif str(path) in (".golangci.yml", "sqlc.yaml", "Makefile", "AGENTS.md"):
        prefix = ""
    else:
        continue
    if path.is_symlink():
        sys.exit("A file to check is a symbolic link.")
    pattern = r"(?<![\w.-])" + re.escape(prefix + str(src)) + r"(?![\w.-])"
    text = path.read_bytes().decode()
    updated = re.sub(pattern, prefix + str(dst), text)
    if updated != text:
        target = dst / path.relative_to(src) if src in path.parents else path
        changes[target] = updated

dst.parent.mkdir(parents=True, exist_ok=True)
git("mv", "--", str(src), str(dst))
for path, text in changes.items():
    path.write_bytes(text.encode())
PY
