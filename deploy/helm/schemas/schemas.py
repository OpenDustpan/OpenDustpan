"""Keep the Kubernetes schemas that `make chart-lint` uses in this repository.

`chart-lint` validates the output of the chart with kubeconform. The schemas are
files in this directory, so that the lint needs no network. They come from
https://github.com/yannh/kubernetes-json-schema at the commit that
`schemas.json` names. A stored file holds the same JSON value as the file of
that commit, with no white space between the tokens, which makes it half as
large. `schemas.json` has the SHA-256 of both forms.

Usage:
    schemas.py check                                      no network
    schemas.py add <Kubernetes version> <apiVersion>/<Kind>...
    schemas.py update <commit>
    schemas.py --selftest                                 no network

`check` fails if a file is missing, changed or not in `schemas.json`. `add`
stores one more schema from the recorded commit. `update` reads each recorded
schema again from another commit. Both read the files with git, which checks
each file against the commit. Read the diff of `schemas.json` before you commit
it.

Standard library only.
"""

import hashlib
import json
import re
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
RECORD = "schemas.json"
SOURCE = "https://github.com/yannh/kubernetes-json-schema"
OTHER_FILES = {RECORD, "LICENSE", "README.md", "schemas.py"}

COMMIT = re.compile(r"[0-9a-f]{40}")
VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+")
RESOURCE = re.compile(r"(?:([a-z0-9]+(?:[.-][a-z0-9]+)*)/)?(v[0-9]+(?:(?:alpha|beta)[0-9]+)?)/([A-Z][A-Za-z0-9]*)")
STORED = re.compile(r"v[0-9]+\.[0-9]+\.[0-9]+-standalone-strict/[a-z0-9-]+\.json")


class Problem(Exception):
    """A fault that the user can act on."""


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def compact(data):
    """Return the JSON value of data with no white space between the tokens."""
    return json.dumps(json.loads(data), separators=(",", ":"), ensure_ascii=False).encode() + b"\n"


def stored_path(version, resource):
    """Return the path of a schema, as kubeconform builds it for -strict."""
    if not VERSION.fullmatch(version):
        raise Problem(f"{version!r} is not a Kubernetes version such as 1.37.0")
    match = RESOURCE.fullmatch(resource)
    if not match:
        raise Problem(f"{resource!r} is not <apiVersion>/<Kind>, for example apps/v1/Deployment or v1/Service")
    group, api, kind = match.groups()
    parts = [kind.lower(), *([group.split(".")[0]] if group else []), api]
    return f"v{version}-standalone-strict/{'-'.join(parts)}.json"


def read_record(root):
    record = json.loads((root / RECORD).read_text())
    if not COMMIT.fullmatch(record["commit"]):
        raise Problem(f"{RECORD}: the commit is not a full commit ID")
    for path in record["files"]:
        if not STORED.fullmatch(path):
            raise Problem(f"{RECORD}: {path!r} is not the path of a schema")
    return record


def check(root):
    """Return the faults of the files in root against the record."""
    files = read_record(root)["files"]
    faults = []
    for path, sums in files.items():
        file = root / path
        if file.is_symlink() or not file.is_file():
            faults.append(f"{path} is missing or not a regular file")
        elif sha256(file.read_bytes()) != sums["sha256"]:
            faults.append(f"{path} does not have the SHA-256 in {RECORD}")
    for file in sorted(root.rglob("*")):
        path = file.relative_to(root).as_posix()
        if not file.is_dir() and path not in files and path not in OTHER_FILES:
            faults.append(f"{path} is not in {RECORD}")
    return faults


def git(repo, *args):
    return subprocess.run(["git", "-C", repo, *args], check=True, stdout=subprocess.PIPE).stdout


def fetch(commit, paths):
    """Return the content of each path at commit. git checks it against commit."""
    if not COMMIT.fullmatch(commit):
        raise Problem(f"{commit!r} is not a full commit ID of 40 characters")
    with tempfile.TemporaryDirectory() as repo:
        git(repo, "init", "--quiet")
        git(repo, "remote", "add", "origin", SOURCE)
        git(repo, "config", "remote.origin.promisor", "true")
        git(repo, "config", "remote.origin.partialclonefilter", "blob:none")
        git(repo, "fetch", "--quiet", "--depth=1", "--filter=blob:none", "origin", commit)
        out = {}
        for path in paths:
            if not git(repo, "ls-tree", "--name-only", commit, "--", path):
                raise Problem(f"{SOURCE} has no {path} at {commit}: check the kind and the version")
            out[path] = git(repo, "cat-file", "blob", f"{commit}:{path}")
        return out


def store(root, record, contents):
    for path, data in contents.items():
        small = compact(data)
        file = root / path
        file.parent.mkdir(exist_ok=True)
        file.write_bytes(small)
        record["files"][path] = {"sha256": sha256(small), "upstream_sha256": sha256(data)}
    record["files"] = dict(sorted(record["files"].items()))
    (root / RECORD).write_text(json.dumps(record, indent=2) + "\n")


def selftest():
    want = {
        ("1.37.0", "apps/v1/Deployment"): "v1.37.0-standalone-strict/deployment-apps-v1.json",
        ("1.35.0", "networking.k8s.io/v1/Ingress"): "v1.35.0-standalone-strict/ingress-networking-v1.json",
        ("1.35.0", "v1/Service"): "v1.35.0-standalone-strict/service-v1.json",
    }
    for args, path in want.items():
        assert stored_path(*args) == path, args
    hostile = [("1.37", "v1/Service"), ("../1.37.0", "v1/Service"), ("1.37.0", "../v1/Service")]
    hostile += [("1.37.0", "v1/../Service"), ("1.37.0", "Service"), ("1.37.0", "v1/Service\n"), ("-1.37.0", "v1/A")]
    for args in hostile:
        try:
            stored_path(*args)
        except Problem:
            continue
        raise AssertionError(f"stored_path accepted {args}")
    for commit in ("master", "--upload-pack=x", "a" * 39, "a" * 40 + "\n"):
        try:
            fetch(commit, [])
        except Problem:
            continue
        raise AssertionError(f"fetch accepted {commit!r}")

    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        path = stored_path("1.37.0", "v1/Service")
        store(root, {"commit": "a" * 40, "files": {}}, {path: b'{ "type" : "\xc3\xa9",\n "a": [1, 2.0] }'})
        assert (root / path).read_bytes() == b'{"type":"\xc3\xa9","a":[1,2.0]}\n'
        assert check(root) == [], check(root)
        good = (root / path).read_bytes()
        (root / path).write_bytes(good + b" ")
        assert check(root) == [f"{path} does not have the SHA-256 in {RECORD}"], check(root)
        (root / path).unlink()
        assert check(root) == [f"{path} is missing or not a regular file"], check(root)
        (root / path).symlink_to(root / RECORD)
        assert check(root) == [f"{path} is missing or not a regular file"], check(root)
        (root / path).unlink()
        (root / path).write_bytes(good)
        (root / "extra.json").write_bytes(b"{}")
        assert check(root) == [f"extra.json is not in {RECORD}"], check(root)
        (root / RECORD).write_text(json.dumps({"commit": "a" * 40, "files": {"../x.json": {}}}))
        try:
            check(root)
        except Problem:
            pass
        else:
            raise AssertionError("check accepted a path outside the directory")
    print("chart schemas: selftest ok")


def main(argv):
    if argv == ["--selftest"]:
        selftest()
    elif argv == ["check"]:
        faults = check(HERE)
        if faults:
            print("FAIL: " + "\nFAIL: ".join(faults), file=sys.stderr)
            return 1
        print("chart schemas: ok")
    elif len(argv) >= 3 and argv[0] == "add":
        record = read_record(HERE)
        store(HERE, record, fetch(record["commit"], [stored_path(argv[1], r) for r in argv[2:]]))
    elif len(argv) == 2 and argv[0] == "update":
        record = read_record(HERE)
        contents = fetch(argv[1], list(record["files"]))
        record["commit"] = argv[1]
        store(HERE, record, contents)
    else:
        print(__doc__, file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except Problem as problem:
        sys.exit(f"FAIL: {problem}")
    except subprocess.CalledProcessError as error:
        sys.exit(f"FAIL: git {error.cmd[3]} failed. The network may be down. Run the command again.")
