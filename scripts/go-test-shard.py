#!/usr/bin/env python3
"""Select the Go test packages or the tests of one shard of a CI job.

The go job of CI runs make test-ci-other in shards, each on its own runner,
and each store job runs the top-level tests of its store package in shards.
This script reads the items (package paths or test names) on stdin, one on
each line, and writes the items of one shard. The shards get about the same
test time:

- An item with a time in the time file (scripts/go-test-times.txt, or the
  file of --times) goes to the shard with the least time so far, the longest
  item first. The result changes only when the time file changes.
- An item with no time goes to a shard by the SHA-256 hash of its name. A
  new item thus never moves another item to a different shard. A move makes
  the go command run the tests of a package again, because the test results
  are in the build cache of the shard.

Each item goes to exactly one shard. With no shard argument, the script
writes all items.

Usage:
    go-test-shard.py [--times <file>] [<shard>/<count>]   <shard> from 1 to <count>
    go-test-shard.py --times-from-log <go test log>...
    go-test-shard.py --times-from-json <go test -json output>...
    go-test-shard.py --selftest

Standard library only.
"""

import hashlib
import json
import os
import re
import sys

TIMES_FILE = os.path.join(os.path.dirname(os.path.abspath(__file__)), "go-test-times.txt")

MAX_COUNT = 16

SHARD_ARG = re.compile(r"^([1-9][0-9]?)/([1-9][0-9]?)$")

# A package line of go test: "ok  <path> <seconds>s" or "FAIL <path> <seconds>s",
# after any prefix of the CI log.
RESULT_LINE = re.compile(r"(?:^|\s)(?:ok|FAIL)\s+(\S+)\s+([0-9]+(?:\.[0-9]+)?)s\s*$")


def parse_shard(arg):
    """Return (shard, count) for "<shard>/<count>", or None if not valid."""
    m = SHARD_ARG.match(arg)
    if not m:
        return None
    shard, count = int(m.group(1)), int(m.group(2))
    if count > MAX_COUNT or shard > count:
        return None
    return shard, count


def read_times(text):
    """Return {path: seconds} from the lines of a time file."""
    times = {}
    for number, line in enumerate(text.splitlines(), 1):
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        fields = line.split()
        if len(fields) != 2 or not re.fullmatch(r"[0-9]+(?:\.[0-9]+)?", fields[1]):
            raise ValueError(f"line {number}: want '<package> <seconds>', got {line!r}")
        times[fields[0]] = float(fields[1])
    return times


def assign(packages, times, count):
    """Return a list of count sorted lists of packages."""
    shards = [[] for _ in range(count)]
    load = [0.0] * count
    known = sorted((p for p in set(packages) if p in times), key=lambda p: (-times[p], p))
    for p in known:
        i = min(range(count), key=lambda k: (load[k], k))
        shards[i].append(p)
        load[i] += times[p]
    for p in sorted(set(packages) - set(known)):
        i = int.from_bytes(hashlib.sha256(p.encode()).digest()[:8], "big") % count
        shards[i].append(p)
    return [sorted(s) for s in shards]


def times_from_log(text):
    """Return the time file lines of the package results in a go test log."""
    found = {}
    for line in text.splitlines():
        m = RESULT_LINE.search(line)
        if m:
            found[m.group(1)] = round(float(m.group(2)))
    return [f"{p} {max(s, 1)}" for p, s in sorted(found.items())]


def times_from_json(text):
    """Return the time file lines of the top-level tests in go test -json output.

    The time of a top-level test is the sum of the times of its leaf tests: a
    parent of parallel subtests reports almost no time of its own.
    """
    elapsed = {}
    for line in text.splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            continue
        name = event.get("Test")
        if name and event.get("Action") in ("pass", "fail") and event.get("Elapsed") is not None:
            elapsed[name] = float(event["Elapsed"])
    parents = {name.rsplit("/", 1)[0] for name in elapsed if "/" in name}
    totals = {}
    for name, seconds in elapsed.items():
        if name not in parents:
            top = name.split("/", 1)[0]
            totals[top] = totals.get(top, 0.0) + seconds
    return [f"{name} {max(round(seconds), 1)}" for name, seconds in sorted(totals.items())]


def main(argv):
    if argv == ["--selftest"]:
        return selftest()
    for flag, parse in (("--times-from-log", times_from_log), ("--times-from-json", times_from_json)):
        if len(argv) >= 2 and argv[0] == flag:
            lines = []
            for path in argv[1:]:
                with open(path, encoding="utf-8", errors="replace") as f:
                    lines.extend(parse(f.read()))
            print("\n".join(sorted(set(lines))))
            return 0
    times_file = TIMES_FILE
    if len(argv) >= 2 and argv[0] == "--times":
        times_file, argv = argv[1], argv[2:]
    if len(argv) > 1:
        print("go-test-shard: usage: go-test-shard.py [--times <file>] [<shard>/<count>]", file=sys.stderr)
        return 2
    packages = [line.strip() for line in sys.stdin if line.strip()]
    if not packages:
        print("go-test-shard: no item on stdin", file=sys.stderr)
        return 1
    if not argv:
        print("\n".join(packages))
        return 0
    parsed = parse_shard(argv[0])
    if parsed is None:
        print(
            f"go-test-shard: bad shard {argv[0]!r}: use <shard>/<count>, from 1/1 to {MAX_COUNT}/{MAX_COUNT}",
            file=sys.stderr,
        )
        return 2
    shard, count = parsed
    with open(times_file, encoding="utf-8") as f:
        times = read_times(f.read())
    selected = assign(packages, times, count)[shard - 1]
    if not selected:
        print(f"go-test-shard: shard {shard}/{count} has no item", file=sys.stderr)
        return 1
    seconds = sum(times.get(p, 0) for p in selected)
    print(
        f"go-test-shard: shard {shard}/{count}: {len(selected)} of {len(packages)} items, "
        f"{seconds:.0f} s of measured test time",
        file=sys.stderr,
    )
    print("\n".join(selected))
    return 0


def selftest():
    for arg, want in [
        ("1/4", (1, 4)),
        ("4/4", (4, 4)),
        ("16/16", (16, 16)),
        ("0/4", None),
        ("5/4", None),
        ("1/17", None),
        ("1/0", None),
        ("1/4 ", None),
        ("a/b", None),
        ("-1/4", None),
    ]:
        if parse_shard(arg) != want:
            print(f"selftest: parse_shard({arg!r}) = {parse_shard(arg)}, want {want}", file=sys.stderr)
            return 1

    times = read_times("# comment\n\na 100\nb 60\nc 50\nd 40.5\n")
    if times != {"a": 100, "b": 60, "c": 50, "d": 40.5}:
        print(f"selftest: read_times gave {times}", file=sys.stderr)
        return 1
    try:
        read_times("a\n")
        print("selftest: read_times accepted a line with no time", file=sys.stderr)
        return 1
    except ValueError:
        pass

    packages = ["a", "b", "c", "d", "n1", "n2", "n3", "n4", "n5"]
    shards = assign(packages, times, 2)
    if sorted(p for s in shards for p in s) != sorted(packages):
        print(f"selftest: the shards {shards} do not hold each package once", file=sys.stderr)
        return 1
    if "a" not in shards[0] or "b" not in shards[1] or "c" not in shards[1] or "d" not in shards[0]:
        print(f"selftest: the measured packages are not balanced: {shards}", file=sys.stderr)
        return 1
    more = assign(packages + ["n6"], times, 2)
    for i in range(2):
        if set(shards[i]) - set(more[i]):
            print("selftest: a new package moved another package to a different shard", file=sys.stderr)
            return 1
    if assign(list(reversed(packages)), times, 2) != shards:
        print("selftest: the order of the input changed the shards", file=sys.stderr)
        return 1

    log = "\n".join(
        [
            "go\tTest\t2026-12-05T11:07:38.1977323Z ok  \topendustpan.org/opendustpan/pkg/audit\t185.116s",
            "FAIL\topendustpan.org/opendustpan/pkg/x\t2.4s",
            "ok  \topendustpan.org/opendustpan/pkg/y\t(cached)",
            "?   \topendustpan.org/opendustpan/pkg/z\t[no test files]",
            "ok  \topendustpan.org/opendustpan/pkg/w\t0.020s",
        ]
    )
    got = times_from_log(log)
    want = [
        "opendustpan.org/opendustpan/pkg/audit 185",
        "opendustpan.org/opendustpan/pkg/w 1",
        "opendustpan.org/opendustpan/pkg/x 2",
    ]
    if got != want:
        print(f"selftest: times_from_log gave {got}, want {want}", file=sys.stderr)
        return 1

    events = "\n".join(
        json.dumps(e)
        for e in [
            {"Action": "pass", "Test": "TestA/x", "Elapsed": 10.4},
            {"Action": "pass", "Test": "TestA/y/z", "Elapsed": 5.2},
            {"Action": "pass", "Test": "TestA/y", "Elapsed": 5.3},
            {"Action": "pass", "Test": "TestA", "Elapsed": 0.01},
            {"Action": "fail", "Test": "TestB", "Elapsed": 0.2},
            {"Action": "run", "Test": "TestC"},
            {"Action": "pass", "Elapsed": 30},
        ]
    )
    got = times_from_json(events + "\nnot json\n")
    want = ["TestA 16", "TestB 1"]
    if got != want:
        print(f"selftest: times_from_json gave {got}, want {want}", file=sys.stderr)
        return 1

    script_dir = os.path.dirname(os.path.abspath(__file__))
    for name in ("go-test-times.txt", "store-test-times-sqlite.txt", "store-test-times-postgres.txt"):
        with open(os.path.join(script_dir, name), encoding="utf-8") as f:
            read_times(f.read())
    print("go-test-shard: selftest passed", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
