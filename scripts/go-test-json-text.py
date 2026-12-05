#!/usr/bin/env python3
"""Print the go test -json stream as the text of a go test run without -v.

The store jobs of CI run go test -json, so that the time of each test is
kept for the time files of the shards. This script reads the JSON events on
stdin as they arrive and prints what a run without -v prints: the output of
each test that fails, the output of the package (a panic, a race, a timeout)
and the ok or FAIL line. The output of a test that passes or skips is
dropped. A line that is not JSON (an error of the go command) is printed as
it is.

At the end it writes the slowest top-level tests, by the sum of the times of
their leaf tests, to stderr, and to the file that GITHUB_STEP_SUMMARY names
when it is set.

Usage:
    go-test-json-text.py [--slowest N] --run <json file> -- go test -json ...
    go test -json ... | go-test-json-text.py [--slowest N]
    go-test-json-text.py --selftest

With --run, the script runs the command, writes its JSON output to the file
and exits with the status of the command. Without --run, it reads stdin and
exits with status 0; the caller then takes the status of go test.

Standard library only.
"""

import io
import json
import os
import subprocess
import sys


class Printer:
    """Turn go test -json events into the text of a run without -v."""

    def __init__(self, out):
        self.out = out
        self.buffered = {}
        self.elapsed = {}

    def line(self, raw):
        try:
            event = json.loads(raw)
        except ValueError:
            self.out.write(raw if raw.endswith("\n") else raw + "\n")
            return
        if not isinstance(event, dict):
            return
        test = event.get("Test")
        action = event.get("Action")
        key = (event.get("Package"), test)
        if action == "output":
            if test is None:
                self.out.write(event.get("Output", ""))
            else:
                self.buffered.setdefault(key, []).append(event.get("Output", ""))
            return
        if test is None or action not in ("pass", "fail", "skip"):
            return
        lines = self.buffered.pop(key, [])
        if action == "fail":
            self.out.write("".join(lines))
        if event.get("Elapsed") is not None and action != "skip":
            self.elapsed[test] = float(event["Elapsed"])

    def slowest(self, n):
        """Return (name, seconds) of the n slowest top-level tests."""
        parents = {name.rsplit("/", 1)[0] for name in self.elapsed if "/" in name}
        totals = {}
        for name, seconds in self.elapsed.items():
            if name not in parents:
                top = name.split("/", 1)[0]
                totals[top] = totals.get(top, 0.0) + seconds
        return sorted(totals.items(), key=lambda kv: (-kv[1], kv[0]))[:n]


def report(rows, out):
    out.write("### Slowest top-level tests (sum of the leaf tests)\n\n| Test | Seconds |\n| --- | --- |\n")
    for name, seconds in rows:
        out.write(f"| {name} | {seconds:.1f} |\n")


USAGE = "go-test-json-text: usage: go-test-json-text.py [--slowest N] [--run <json file> -- <command>...]"


def main(argv):
    if argv == ["--selftest"]:
        return selftest()
    n = 15
    if len(argv) >= 2 and argv[0] == "--slowest":
        if not argv[1].isdigit():
            print(USAGE, file=sys.stderr)
            return 2
        n, argv = int(argv[1]), argv[2:]
    printer = Printer(sys.stdout)
    status = 0
    if argv and argv[0] == "--run":
        if len(argv) < 4 or argv[2] != "--" or not argv[1]:
            print(USAGE, file=sys.stderr)
            return 2
        status = run(argv[3:], argv[1], printer)
    elif argv:
        print(USAGE, file=sys.stderr)
        return 2
    else:
        for raw in sys.stdin:
            printer.line(raw)
            sys.stdout.flush()
    rows = printer.slowest(n)
    report(rows, sys.stderr)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as f:
            report(rows, f)
    return status


def run(cmd, path, printer):
    """Run cmd, write each line of its stdout to path and to printer, and
    return its exit status. Its stderr goes to the stderr of this script."""
    with open(path, "w", encoding="utf-8") as out:
        try:
            proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, text=True, errors="replace")
        except OSError as err:
            print(f"go-test-json-text: cannot run {cmd[0]}: {err}", file=sys.stderr)
            return 1
        for raw in proc.stdout:
            out.write(raw)
            printer.line(raw)
            sys.stdout.flush()
        return proc.wait()


def selftest():
    events = [
        {"Action": "start", "Package": "p"},
        {"Action": "run", "Package": "p", "Test": "TestA"},
        {"Action": "output", "Package": "p", "Test": "TestA", "Output": "=== RUN   TestA\n"},
        {"Action": "output", "Package": "p", "Test": "TestA/x", "Output": "hidden pass\n"},
        {"Action": "pass", "Package": "p", "Test": "TestA/x", "Elapsed": 3.0},
        {"Action": "output", "Package": "p", "Test": "TestA/y", "Output": "    a_test.go:9: boom\n"},
        {"Action": "fail", "Package": "p", "Test": "TestA/y", "Elapsed": 2.0},
        {"Action": "fail", "Package": "p", "Test": "TestA", "Elapsed": 0.1},
        {"Action": "output", "Package": "p", "Test": "TestB", "Output": "skipped text\n"},
        {"Action": "skip", "Package": "p", "Test": "TestB", "Elapsed": 0},
        {"Action": "pass", "Package": "p", "Test": "TestC", "Elapsed": 7.5},
        {"Action": "output", "Package": "p", "Output": "FAIL\topendustpan.org/p\t9.1s\n"},
        {"Action": "fail", "Package": "p", "Elapsed": 9.1},
    ]
    out = io.StringIO()
    printer = Printer(out)
    for e in events:
        printer.line(json.dumps(e))
    printer.line("# opendustpan.org/p [build failed]")
    got = out.getvalue()
    want = "    a_test.go:9: boom\n=== RUN   TestA\nFAIL\topendustpan.org/p\t9.1s\n# opendustpan.org/p [build failed]\n"
    if got != want:
        print(f"selftest: text = {got!r}, want {want!r}", file=sys.stderr)
        return 1
    if printer.slowest(5) != [("TestC", 7.5), ("TestA", 5.0)]:
        print(f"selftest: slowest = {printer.slowest(5)}", file=sys.stderr)
        return 1
    for code in (0, 3):
        path = os.path.join(os.environ.get("TMPDIR", "/tmp"), f"go-test-json-text-selftest-{os.getpid()}.json")
        line = json.dumps({"Action": "output", "Package": "p", "Output": "ok\tp\t0.1s\n"})
        out = io.StringIO()
        got = run([sys.executable, "-I", "-c", f"print({line!r}); raise SystemExit({code})"], path, Printer(out))
        with open(path, encoding="utf-8") as f:
            kept = f.read()
        os.remove(path)
        if got != code or kept.strip() != line or out.getvalue() != "ok\tp\t0.1s\n":
            print(f"selftest: run gave status {got}, file {kept!r}, text {out.getvalue()!r}", file=sys.stderr)
            return 1
    print("go-test-json-text: selftest passed", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
