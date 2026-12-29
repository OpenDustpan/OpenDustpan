#!/usr/bin/env python3
"""Run a quick local check of the Go packages that a branch changes.

The check is fast and cheap. It is not complete: CI runs all the checks. The
script does these steps:

1. `go build ./...` for the full module. When it fails, the script stops.
2. The checks of the full repository that take seconds: go mod tidy, sqlc
   diff, sdk-surface, clients-check, nolint-check, files-check, ignored-check
   and subtestcheck.
3. golangci-lint and nilaway on the packages
   that hold a changed file. A nolintlint finding that a directive is unused
   does not fail the step: on a part of the packages a linter can stay
   silent where the full run reports, so the finding is not reliable.
   The full lint in CI keeps that check.
4. The linter exhaustruct on each package that imports a changed package, if
   the fields of an exported struct changed. A literal in such a package can
   miss the new field, and step 3 does not read the package. After 3 minutes
   the step stops, and the script writes the command to run it with no limit.
5. `go vet` of the packages with a build tag, for example ./e2e, once for each
   set of tags in the `//go:build` lines. `go build ./...` leaves these files
   out. The step only compiles and vets, and it runs only if a changed file is
   in such a package or in a package that it imports.
6. The tests that read the Go files of other packages, for example the list of
   the environment variables in ./internal/cli. These packages do not import
   what they read, so step 8 does not select them. The step runs if a Go file
   changed. The names are in REPO_SCANS.
7. The rules of the project in .semgrep on the changed files. When a rule
   changed, the step reads the full repository. It uses no network. The rules
   of the Semgrep registry run in `make semgrep` and in CI.
8. `go test` on those packages and on each package whose tests import one
   of them. The flags are the defaults, so the test cache stays valid: no
   -race and no -count. The packages under internal/store/ run in a second
   command with a longer limit, because their suites can take more than 20
   minutes on a busy machine.

Each step runs also when an earlier step fails, so that one run shows all
the failures.

A changed file is a file that differs between the merge base with the base
ref and the working tree, or an untracked file. A file belongs to the
package of its directory, or of the nearest parent directory that is a
package. The test step leaves out the two store packages, because their
suites are slow, unless a changed file is under pkg/store/ or internal/store/.

The script fails open. When it cannot find the changed files or the
packages, or a tool is not installed, it writes a note and skips that step.
Only a failed check gives a non-zero exit status.

Usage:
    test-changed.py [--base REF] [--timeout DURATION] [--store-timeout DURATION]
    test-changed.py --selftest

Standard library only.
"""

import json
import os
import re
import shutil
import subprocess
import sys
import tempfile

STORE_PREFIXES = ("pkg/store/", "internal/store/")
STORE_DIRS = ("internal/store/sqlite", "internal/store/postgres")
SLOW_PREFIX = "internal/store/"

# The module path of go.mod.
MODULE = "opendustpan.org/opendustpan"

# The time limit of the lint of the importing packages. golangci-lint exits with
# LINT_TIMEOUT when it reaches a limit.
IMPORTERS_LIMIT = "--timeout=3m"
LINT_TIMEOUT = 4

# The first line of an exported struct, alone or in a group of types. The last
# group is set when the struct has no field.
STRUCT_LINE = re.compile(r"^(type |\t)([A-Z]\w*)(?:\[.*\])? struct ?\{(\})?")

# The tests that read the Go files of packages that their own package does not
# import, by the directory of their package. Add a new test of this kind here.
REPO_SCANS = {
    "cmd/dustpan-launcher": ["TestOnlyOneHTTPClient"],
    "cmd/opendustpan": ["TestDocsReadersRunInTestDocs"],
    "internal/cli": ["TestEveryEnvReadIsDeclaredOrAllowed"],
    "internal/coderules": ["TestCatalogMatchesCode"],
    "pkg/freshstep": ["TestEveryFreshCallSiteUsesPolicy"],
    "pkg/launcher/run": ["TestLauncherStartsOnlyTheStepAndTheSweepHelper"],
}

# The terms of a //go:build line that the go command sets for the platform or
# for a flag. Every other term is a tag that somebody must pass with -tags.
GO_TERMS = {"linux", "darwin", "windows", "unix", "race", "ignore", "cgo", "amd64", "arm64"}
TAG = re.compile(r"[A-Za-z0-9_.]+")


def note(text):
    print(f"test-changed: {text}", file=sys.stderr, flush=True)


def git_lines(args):
    """Return the output lines of a git command, or None when it fails."""
    try:
        out = subprocess.run(["git", *args], capture_output=True, text=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError):
        return None
    return [line for line in out.splitlines() if line]


def changed_files(base):
    """Return the changed paths, relative to the repository root, or None."""
    merge_base = git_lines(["merge-base", "HEAD", base])
    if not merge_base:
        note(f"found no merge base with {base}; skipped the lint and the tests")
        return None
    diff = git_lines(["diff", "--name-only", "--no-renames", merge_base[0]])
    untracked = git_lines(["ls-files", "--others", "--exclude-standard"])
    if diff is None or untracked is None:
        note("git diff failed; skipped the lint and the tests")
        return None
    return sorted(set(diff) | set(untracked))


def parse_go_list(text, root):
    """Parse the JSON stream of `go list -e -test -json`.

    Return (dirs, graph). dirs maps a package directory, relative to root,
    to its import path. graph maps the import path of each package under
    test to the set of packages that its tests depend on.
    """
    decoder = json.JSONDecoder()
    dirs = {}
    graph = {}
    pos = 0
    while True:
        while pos < len(text) and text[pos].isspace():
            pos += 1
        if pos >= len(text):
            break
        obj, pos = decoder.raw_decode(text, pos)
        path = obj.get("ImportPath", "")
        if not path or path.endswith(".test"):
            continue
        # A test variant "p [p.test]" or "p_test [p.test]" names p in ForTest.
        owner = obj.get("ForTest") or path
        graph.setdefault(owner, set()).update(obj.get("Deps") or ())
        if obj.get("ForTest"):
            continue
        # Leave out a directory that has no file for this build, for example
        # one whose files all have a build tag.
        if not (obj.get("GoFiles") or obj.get("TestGoFiles") or obj.get("XTestGoFiles")):
            graph.pop(owner, None)
            continue
        directory = obj.get("Dir") or ""
        rel = os.path.relpath(directory, root) if directory else ""
        if rel and not rel.startswith(".."):
            dirs[rel] = path
    graph = {p: deps for p, deps in graph.items() if p in dirs.values()}
    return dirs, graph


def owning_package(file_name, dirs):
    """Return the import path of the package that holds file_name, or None."""
    directory = os.path.dirname(file_name)
    while directory:
        if directory in dirs:
            return dirs[directory]
        directory = os.path.dirname(directory)
    return None


def select(files, dirs, graph):
    """Return (lint_dirs, test_dirs): sorted directories relative to the root."""
    paths = {p for p in (owning_package(f, dirs) for f in files) if p}
    by_path = {p: d for d, p in dirs.items()}
    tested = {p for p, deps in graph.items() if p in paths or paths & deps}
    if not any(f.startswith(STORE_PREFIXES) for f in files):
        tested -= {dirs[d] for d in STORE_DIRS if d in dirs}
    lint_dirs = sorted(by_path[p] for p in paths if p in by_path)
    test_dirs = sorted(by_path[p] for p in tested if p in by_path)
    return lint_dirs, test_dirs


def load_packages(root):
    """Return (dirs, graph) from go list, or None when go list fails."""
    try:
        out = subprocess.run(
            ["go", "list", "-e", "-test",
             "-json=ImportPath,Dir,ForTest,Deps,GoFiles,TestGoFiles,XTestGoFiles", "./..."],
            capture_output=True, text=True, check=True, cwd=root,
        ).stdout
        return parse_go_list(out, root)
    except (OSError, subprocess.CalledProcessError, ValueError) as err:
        note(f"go list failed ({err}); skipped the lint and the tests")
        return None


def tags_of(line):
    """Return the tuple of the tags that a //go:build line needs, or None.

    None means that the file needs no tag of the project. A line that is not
    a plain "a && b" raises ValueError if it names a tag of the project,
    because the script cannot tell which sets of tags it needs.
    """
    expression = line.removeprefix("//go:build").strip()
    own = [t for t in TAG.findall(expression) if t not in GO_TERMS]
    if not own:
        return None
    terms = [t.strip() for t in expression.split("&&")]
    if not all(TAG.fullmatch(t) for t in terms):
        raise ValueError(f"cannot read the tags of {line!r}")
    return tuple(sorted(set(own)))


def tag_sets(lines):
    """Map each tuple of tags to the sorted directories of its files.

    lines has the form of `git grep`: a path, a colon and the build line.
    """
    sets = {}
    for entry in lines:
        path, _, line = entry.partition(":")
        tags = tags_of(line)
        if tags:
            sets.setdefault(tags, set()).add(os.path.dirname(path) or ".")
    return {tags: sorted(dirs) for tags, dirs in sorted(sets.items())}


def touches(files, dirs):
    """Return True if a file is in one of the package directories dirs, or
    below one with no package between, or changes the modules of the build."""
    known = {d: d for d in dirs}
    return any(f in ("go.mod", "go.sum") or owning_package(f, known) for f in files)


def tagged_checks(files, root):
    """Return (name, tool, argv) of the go vet run of each set of tags that a
    changed file can break."""
    lines = git_lines(["-C", root, "grep", "--untracked", "-E", "^//go:build ", "--", "*.go"])
    if lines is None:
        note("git grep failed; skipped the packages with a build tag")
        return []
    checks = []
    for tags, dirs in tag_sets(lines).items():
        flag = "-tags=" + ",".join(tags)
        pkgs = ["./" + d for d in dirs]
        name = "go vet " + flag
        try:
            out = subprocess.run(
                ["go", "list", "-e", "-test", "-deps", flag,
                 "-f", "{{if not .Standard}}{{.Dir}}{{end}}", *pkgs],
                capture_output=True, text=True, check=True, cwd=root,
            ).stdout
        except (OSError, subprocess.CalledProcessError) as err:
            note(f"go list failed ({err}); skipped {name}")
            continue
        rel = {os.path.relpath(d, root) for d in out.splitlines() if d}
        if touches(files, {d for d in rel if not d.startswith("..")} | set(dirs)):
            checks.append((name, "go", ["go", "vet", flag, *pkgs]))
    return checks


def missing_scans(scans, root):
    """Return the "directory test" names of scans that no test file declares.

    `go test -run` passes when no test has the name, so a renamed test would
    leave the step without a sign.
    """
    missing = []
    for directory, names in sorted(scans.items()):
        text = ""
        path = os.path.join(root, directory)
        for name in sorted(os.listdir(path)) if os.path.isdir(path) else []:
            if name.endswith("_test.go"):
                with open(os.path.join(path, name), encoding="utf-8") as f:
                    text += f.read()
        missing += [f"{directory} {n}" for n in names if f"\nfunc {n}(t *testing.T)" not in text]
    return missing


def scan_checks(files, timeout):
    """Return the (name, tool, argv) of the tests in REPO_SCANS, if a Go file
    changed."""
    if not any(f.endswith(".go") for f in files):
        return []
    names = "|".join(sorted(n for tests in REPO_SCANS.values() for n in tests))
    pkgs = ["./" + d for d in sorted(REPO_SCANS)]
    return [("scans of the repository", "go", ["go", "test", "-timeout", timeout, "-run", f"^({names})$", *pkgs])]


def exported_structs(text):
    """Return {name: fields} of the exported structs in Go source text.

    The text has the format of gofmt, so a struct ends at the first line that
    holds only the brace, with the indent of the declaration. The fields have
    no comment and no alignment, so a change of only these gives an equal value.
    """
    structs = {}
    name, end = "", ""
    for line in text.splitlines():
        if name and line != end:
            code = " ".join(line.split("//")[0].split())
            structs[name] += [code] if code else []
            continue
        name = ""
        m = STRUCT_LINE.match(line)
        if m:
            structs[m.group(2)] = []
            if not m.group(3):
                name, end = m.group(2), "}" if m.group(1) == "type " else "\t}"
    return structs


def changed_structs(files, old_text, new_text):
    """Return the sorted directories of the packages in which the fields of an
    exported struct changed.

    old_text and new_text return the text of a file before and after the change,
    or "". A new struct has no literal in another package yet.
    """
    changed = set()
    for directory in {os.path.dirname(f) for f in files}:
        old, new = {}, {}
        for f in files:
            if os.path.dirname(f) == directory and f.endswith(".go") and not f.endswith("_test.go"):
                old.update(exported_structs(old_text(f)))
                new.update(exported_structs(new_text(f)))
        if any(new[name] != fields for name, fields in old.items() if name in new):
            changed.add(directory)
    return sorted(changed)


def importer_checks(files, lint_dirs, base, root):
    """Return the (name, tool, argv) of the linter exhaustruct on the packages
    that import a package of changed_structs.

    A literal of a struct needs a direct import of its package. The search
    reads the text of the files, so it also finds a file with a build tag.
    """
    merge_base = git_lines(["merge-base", "HEAD", base]) or [base]

    def old_text(name):
        return "\n".join(git_lines(["show", f"{merge_base[0]}:{name}"]) or [])

    def new_text(name):
        path = os.path.join(root, name)
        if not os.path.isfile(path):
            return ""
        with open(path, encoding="utf-8") as f:
            return f.read()

    changed = changed_structs(files, old_text, new_text)
    if not changed:
        return []
    imports = [arg for d in changed for arg in ("-e", f'"{MODULE}/{d}"')]
    found = git_lines(["grep", "--untracked", "-l", "-F", *imports, "--", ":/*.go"]) or []
    dirs = {os.path.dirname(f) for f in found if "/testdata/" not in f and not f.startswith(".")}
    importers = ["./" + d for d in sorted(dirs - set(lint_dirs))]
    if not importers:
        return []
    note("the fields of an exported struct changed in " + ", ".join(changed))
    return [("exhaustruct on the importing packages", "golangci-lint",
             ["golangci-lint", "run", IMPORTERS_LIMIT, "--enable-only", "exhaustruct_v5", *importers])]


def semgrep_checks(files, root):
    """Return the (name, tool, argv) of the rules in .semgrep on the changed
    files that exist.

    The files in .semgrep are the rules and their test cases. A test case
    breaks its rule on purpose, so the step does not read it. A changed rule
    can match a file that did not change, so the step then reads all files.
    """
    paths = [f for f in files if not f.startswith(".semgrep/") and os.path.isfile(os.path.join(root, f))]
    if any(f.startswith(".semgrep/") for f in files):
        paths = ["."]
    if not paths:
        return []
    return [("rules in .semgrep", "semgrep", [
        "semgrep", "scan", "--error", "--metrics=off", "--disable-version-check", "--quiet",
        "--x-ignore-semgrepignore-files", "--config", ".semgrep", *paths])]


def run(args, root):
    print("+ " + " ".join(args), flush=True)
    return subprocess.run(args, cwd=root, check=False).returncode


def only_unused_directives(report):
    """Return True when the golangci-lint JSON report holds findings, and
    each one is a nolintlint finding that a directive is unused.

    A run on a part of the packages cannot tell if a directive is unused:
    the linter that the directive names can stay silent when the run does
    not load all packages. CI runs the full lint and keeps the check.
    """
    try:
        issues = json.loads(report).get("Issues") or []
    except (ValueError, AttributeError):
        return False
    return bool(issues) and all(
        i.get("FromLinter") == "nolintlint" and "is unused" in i.get("Text", "")
        for i in issues
    )


def lint_argv(args, report):
    """Keep the text report on stdout and save the findings as JSON."""
    return [*args, "--output.text.path=stdout", f"--output.json.path={report}"]


def run_lint(args, root):
    """Run golangci-lint, and return its
    status, or 0 when only nolintlint findings about an unused directive
    made it fail."""
    with tempfile.TemporaryDirectory() as tmp:
        report = os.path.join(tmp, "report.json")
        code = run(lint_argv(args, report), root)
        if code != 1 or not os.path.exists(report):
            return code
        with open(report, encoding="utf-8") as f:
            if only_unused_directives(f.read()):
                note("only nolintlint findings of an unused directive; not a failure of this partial run")
                return 0
    return code


def make(target, *variables):
    return ["make", "--no-print-directory", target, *variables]


def repo_checks(base):
    """Return (name, tool, argv) for each check of the full repository.

    Each one takes seconds, so it needs no selection. A check whose tool is
    not installed is skipped.
    """
    return [
        ("go mod tidy", "go", ["go", "mod", "tidy", "-diff"]),
        ("sqlc diff", "sqlc", ["sqlc", "diff"]),
        ("sdk-surface", "make", make("sdk-surface")),
        ("clients-check", "make", make("clients-check")),
        ("nolint-check", "make", make("nolint-check", f"BASE={base}")),
        ("files-check", "make", make("files-check", f"FILES_BASE={base}")),
        ("ignored-check", "make", make("ignored-check")),
        ("subtestcheck", "make", make("subtestcheck")),
    ]


def package_checks(lint_dirs, test_dirs, timeout, store_timeout):
    """Return (name, tool, argv) for each check of the selected packages."""
    lint = ["./" + d for d in lint_dirs]
    slow = ["./" + d for d in test_dirs if d.startswith(SLOW_PREFIX)]
    test = ["./" + d for d in test_dirs if not d.startswith(SLOW_PREFIX)]
    checks = []
    if lint:
        pkgs = " ".join(lint)
        checks += [
            ("golangci-lint", "golangci-lint", ["golangci-lint", "run", *lint]),
            ("nilaway", "make", make("nilaway", f"NILAWAY_PKGS={pkgs}")),
        ]
    if test:
        checks.append(("go test", "go", ["go", "test", "-timeout", timeout, *test]))
    if slow:
        checks.append(("go test of internal/store", "go", ["go", "test", "-timeout", store_timeout, *slow]))
    return checks


def main(argv):
    options = {"--base": "origin/main", "--timeout": "20m", "--store-timeout": "60m"}
    args = list(argv)
    while args:
        flag = args.pop(0)
        if flag not in options or not args:
            print(__doc__, file=sys.stderr)
            return 2
        options[flag] = args.pop(0)
    base = options["--base"]

    top = git_lines(["rev-parse", "--show-toplevel"])
    if not top:
        note("not in a git checkout; nothing to check")
        return 0
    root = top[0]

    # The other checks cannot pass when the build fails, so stop here.
    if run(["go", "build", "./..."], root) != 0:
        return 1

    checks = repo_checks(base)
    files = changed_files(base)
    packages = load_packages(root) if files else None
    if files == []:
        note(f"no changed file since the merge base with {base}; skipped the lint and the tests")
    if packages is not None:
        lint_dirs, test_dirs = select(files, *packages)
        if not test_dirs:
            note("no changed Go package; skipped the lint and the tests")
        checks += package_checks(lint_dirs, test_dirs, options["--timeout"], options["--store-timeout"])
        checks += importer_checks(files, lint_dirs, base, root)
    if files:
        checks += tagged_checks(files, root)
        checks += scan_checks(files, options["--timeout"])
        checks += semgrep_checks(files, root)

    # Run each check, also after a failure, so that one run shows all failures.
    failed = []
    stopped = []
    gone = missing_scans(REPO_SCANS, root)
    if gone:
        note("found no test for these names in REPO_SCANS of scripts/test-changed.py: " + ", ".join(gone))
        failed.append("names of REPO_SCANS")
    for name, tool, argv in checks:
        if shutil.which(tool) is None:
            note(f"{tool} is not installed; skipped {name}")
            continue
        runner = run_lint if tool == "golangci-lint" else run
        code = runner(argv, root)
        if code == LINT_TIMEOUT and IMPORTERS_LIMIT in argv:
            stopped.append(" ".join("--timeout=0" if a == IMPORTERS_LIMIT else a for a in argv))
        elif code != 0:
            failed.append(name)
    for command in stopped:
        note("not complete: exhaustruct on the importing packages took more than 3 minutes. Run: " + command)
    if failed:
        note("failed: " + ", ".join(failed))
        return 1
    return 0


def selftest():
    mod = "example.org/m"
    root = "/r"
    stream = "\n".join(json.dumps(o) for o in [
        {"ImportPath": f"{mod}/a", "Dir": "/r/a", "GoFiles": ["a.go"]},
        {"ImportPath": f"{mod}/a [{mod}/a.test]", "Dir": "/r/a", "ForTest": f"{mod}/a",
         "Deps": ["fmt"], "GoFiles": ["a.go"]},
        {"ImportPath": f"{mod}/b", "Dir": "/r/b", "GoFiles": ["b.go"], "Deps": [f"{mod}/a"]},
        {"ImportPath": f"{mod}/c", "Dir": "/r/c", "XTestGoFiles": ["c_test.go"]},
        {"ImportPath": f"{mod}/c_test [{mod}/c.test]", "Dir": "/r/c", "ForTest": f"{mod}/c",
         "Deps": [f"{mod}/b", f"{mod}/a"]},
        {"ImportPath": f"{mod}/c.test", "Dir": "/r/c", "Deps": [f"{mod}/a"]},
        {"ImportPath": f"{mod}/tagged", "Dir": "/r/tagged", "Error": {"Err": "build constraints"}},
        {"ImportPath": f"{mod}/internal/store/sqlite", "Dir": "/r/internal/store/sqlite",
         "GoFiles": ["s.go"], "Deps": [f"{mod}/a"]},
        {"ImportPath": f"{mod}/pkg/store/storetest", "Dir": "/r/pkg/store/storetest",
         "GoFiles": ["t.go"]},
    ])
    dirs, graph = parse_go_list(stream, root)
    assert "tagged" not in dirs, dirs
    assert f"{mod}/c.test" not in graph, graph

    cases = [
        # A change in a leaf package selects its reverse dependencies, without the store.
        (["a/a.go"], ["a"], ["a", "b", "c"]),
        # A test-only package is linted and tested.
        (["c/c_test.go"], ["c"], ["c"]),
        # A file in testdata belongs to the package above it.
        (["b/testdata/x.json"], ["b"], ["b", "c"]),
        # A change under pkg/store/ or internal/store/ keeps the store suites.
        (["a/a.go", "pkg/store/storetest/t.go"], ["a", "pkg/store/storetest"],
         ["a", "b", "c", "internal/store/sqlite", "pkg/store/storetest"]),
        # Files outside any package, deleted packages and tagged packages select nothing.
        (["README.md", "docs/x.md", "gone/g.go", "tagged/t.go"], [], []),
        ([], [], []),
    ]
    for files, want_lint, want_test in cases:
        got = select(files, dirs, graph)
        assert got == (want_lint, want_test), (files, got)

    # The sets of tags come from the build lines. A platform is not a tag.
    assert tag_sets([
        "e2e/a_test.go://go:build e2e",
        "e2e/ha/b_test.go://go:build e2e",
        "e2e/c_test.go://go:build e2e && soak",
        "e2e/d_test.go://go:build soak && e2e",
        "f/f.go://go:build faults && linux",
        "p/p.go://go:build !linux && !windows",
        "p/q.go://go:build linux || darwin",
        "p/r.go://go:build ignore",
    ]) == {("e2e",): ["e2e", "e2e/ha"], ("e2e", "soak"): ["e2e"], ("faults",): ["f"]}
    for line in ("//go:build !e2e", "//go:build e2e || soak", "//go:build e2e && (soak || linux)"):
        try:
            tags_of(line)
        except ValueError:
            continue
        raise AssertionError(line)

    # A changed file selects a tagged run through the directory of a package.
    assert touches(["pkg/a/a.go"], {"pkg/a"})
    assert touches(["e2e/testdata/x.json"], {"e2e"})
    assert touches(["go.mod"], {"pkg/a"})
    assert not touches(["pkg/b/b.go", "docs/x.md"], {"pkg/a"})

    # The scans run if a Go file changed, in any package.
    assert scan_checks(["docs/x.md", "Makefile"], "1m") == []
    [(_, _, argv)] = scan_checks(["docs/x.md", "gone/g.go"], "1m")
    assert argv[:4] == ["go", "test", "-timeout", "1m"], argv
    assert argv[-len(REPO_SCANS):] == ["./" + d for d in sorted(REPO_SCANS)], argv
    with tempfile.TemporaryDirectory() as tmp:
        os.mkdir(os.path.join(tmp, "a"))
        with open(os.path.join(tmp, "a", "a_test.go"), "w", encoding="utf-8") as f:
            f.write("package a\n\nfunc TestA(t *testing.T) {}\n")
        got = missing_scans({"a": ["TestA", "TestB"], "b": ["TestC"]}, tmp)
        assert got == ["a TestB", "b TestC"], got

    # A change of a field, also in a group of types, selects the package. A
    # change of a comment, the alignment, a method or a new struct does not.
    before = ("package a\n\n// T is a type.\ntype T struct {\n\tA int // one\n\tB struct {\n\t\tC int\n\t}\n}\n\n"
              "type (\n\tG[K any] struct {\n\t\tX K\n\t}\n\tE struct{}\n)\n\ntype low struct {\n\tA int\n}\n")
    assert exported_structs(before) == {"T": ["A int", "B struct {", "C int", "}"], "G": ["X K"], "E": []}
    for old, new, want in [
        ("\tA int // one", "\tA int\n\tD int", ["a"]),
        ("\t\tC int", "\t\tC, D int", ["a"]),
        ("\t\tX K", "\t\tX K\n\t\tY K", ["a"]),
        ("\tE struct{}", "\tE struct {\n\t\tY int\n\t}", ["a"]),
        ("// one", "// two", []),
        ("\tA int // one", "\tA   int", []),
        ("type low struct {", "type low struct {\n\tB int", []),
        ("type low", "type New struct {\n\tA int\n}\n\nfunc (T) M() {}\n\ntype low", []),
    ]:
        assert before.count(old) == 1, old
        after = before.replace(old, new)
        got = changed_structs(["a/a.go", "docs/x.md"], lambda f: before if f == "a/a.go" else "",
                              lambda f, text=after: text if f == "a/a.go" else "")
        assert got == want, (old, new, got)
    # A struct that moves to another file of its package does not change.
    moved = {"a/a.go": (before, ""), "a/b.go": ("", before), "a/a_test.go": ("type Z struct {\n}\n", "")}
    assert changed_structs(list(moved), lambda f: moved[f][0], lambda f: moved[f][1]) == []

    # The rules of the project read the changed files that exist, and all files
    # when a rule changed. They never read the test cases of the rules.
    with tempfile.TemporaryDirectory() as tmp:
        with open(os.path.join(tmp, "a.go"), "w", encoding="utf-8") as f:
            f.write("package a\n")
        for changed, want in [
            (["a.go", "gone.go"], ["a.go"]),
            (["a.go", ".semgrep/x.yml"], ["."]),
            (["gone.go"], None),
            ([], None),
        ]:
            got = semgrep_checks(changed, tmp)
            if want is None:
                assert got == [], (changed, got)
                continue
            assert [tool for _, tool, _ in got] == ["semgrep"], (changed, got)
            argv = got[0][2]
            assert argv[argv.index("--config"):] == ["--config", ".semgrep", *want], (changed, argv)

    # No selected package gives no package check, so no tool gets an empty list.
    assert package_checks([], [], "1m", "2m") == []
    names = [name for name, _, _ in package_checks([], ["b"], "1m", "2m")]
    assert names == ["go test"], names
    names = [name for name, _, _ in package_checks(["a"], ["a"], "1m", "2m")]
    assert names == ["golangci-lint", "nilaway", "go test"], names

    # Only the packages under internal/store/ get the longer limit.
    tests = [argv for _, _, argv in package_checks(
        [], ["a", "internal/store/sqlite", "pkg/store/storetest"], "1m", "2m")]
    assert tests == [
        ["go", "test", "-timeout", "1m", "./a", "./pkg/store/storetest"],
        ["go", "test", "-timeout", "2m", "./internal/store/sqlite"],
    ], tests

    # The lint step gets both report flags.
    lint_steps = [argv for _, tool, argv in package_checks(["a"], [], "1m", "2m") if tool == "golangci-lint"]
    assert len(lint_steps) == 1, lint_steps
    direct = lint_argv(lint_steps[0], "/t/r.json")
    assert direct[-2:] == ["--output.text.path=stdout", "--output.json.path=/t/r.json"], direct
    # A partial lint run does not fail on a nolintlint finding of an unused directive.
    # The marker is split, so that nolint-check does not read the text as a marker.
    MARK = "//" + "nolint"
    unused = {"FromLinter": "nolintlint", "Text": "directive `" + MARK + ":contextcheck // x` is unused for linter \"contextcheck\""}
    other = {"FromLinter": "nolintlint", "Text": "directive `" + MARK + "` should mention specific linter"}
    vet = {"FromLinter": "govet", "Text": "bad"}
    for issues, want in [
        ([unused], True),
        ([unused, unused], True),
        ([unused, vet], False),
        ([other], False),
        ([vet], False),
        ([], False),
        (None, False),
    ]:
        assert only_unused_directives(json.dumps({"Issues": issues})) is want, issues
    assert only_unused_directives("not json") is False
    assert only_unused_directives("[]") is False

    assert parse_go_list("", root) == ({}, {})
    assert parse_go_list("  \n", root) == ({}, {})
    print("selftest: ok")
    return 0


if __name__ == "__main__":
    if sys.argv[1:] == ["--selftest"]:
        sys.exit(selftest())
    sys.exit(main(sys.argv[1:]))
