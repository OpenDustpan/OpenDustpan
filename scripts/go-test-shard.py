#!/usr/bin/env python3
"""Select the Go test packages of one shard of the go job of CI.

The go job of CI runs make test-ci-other in shards, each on its own runner.
This script reads the package paths on stdin, one on each line, and writes
the paths of one shard. The shards get about the same test time:

- A package with a time in scripts/go-test-times.txt goes to the shard with
  the least time so far, the longest package first. The result changes only
  when the time file changes.
- A package with no time goes to a shard by the SHA-256 hash of its path. A
  new package thus never moves another package to a different shard. A move
  makes the go command run the tests of the package again, because the test
  results are in the build cache of the shard.

Each package goes to exactly one shard. With no shard argument, the script
writes all packages.

Usage:
    go-test-shard.py [<shard>/<count>]     <shard> from 1 to <count>
    go-test-shard.py --times-from-log <go test log>...
    go-test-shard.py --selftest

Standard library only.
"""

import hashlib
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


def main(argv):
    if argv == ["--selftest"]:
        return selftest()
    if len(argv) >= 2 and argv[0] == "--times-from-log":
        lines = []
        for path in argv[1:]:
            with open(path, encoding="utf-8", errors="replace") as f:
                lines.extend(times_from_log(f.read()))
        print("\n".join(sorted(set(lines))))
        return 0
    if len(argv) > 1:
        print("go-test-shard: usage: go-test-shard.py [<shard>/<count>]", file=sys.stderr)
        return 2
    packages = [line.strip() for line in sys.stdin if line.strip()]
    if not packages:
        print("go-test-shard: no package on stdin", file=sys.stderr)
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
    with open(TIMES_FILE, encoding="utf-8") as f:
        times = read_times(f.read())
    selected = assign(packages, times, count)[shard - 1]
    if not selected:
        print(f"go-test-shard: shard {shard}/{count} has no package", file=sys.stderr)
        return 1
    seconds = sum(times.get(p, 0) for p in selected)
    print(
        f"go-test-shard: shard {shard}/{count}: {len(selected)} of {len(packages)} packages, "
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

    with open(TIMES_FILE, encoding="utf-8") as f:
        read_times(f.read())
    print("go-test-shard: selftest passed", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
