#!/usr/bin/env python3
"""Check the release note entries, and print the release notes as one page.

Each pull request adds its entry as a new file in docs/release-notes/unreleased/,
so two pull requests never edit the same lines. The page
docs/release-notes/unreleased.md holds the entries from before this rule. Its
last section is "## Breaking changes". The joined page is this page, and then
each entry in the order of the file names.

The check fails when:

- the last section of the page is not "## Breaking changes";
- a name in the directory is not lower-case letters, digits and "-", with ".md";
- an entry is not a regular file, is not UTF-8 text, or is over 64 KiB;
- the first line of an entry is not a "### " heading, or the entry has no text
  below it;
- an entry has a "#" or "##" heading, or a line of "=" or "-" below a text
  line, which starts a new section of the page;
- an entry has a code fence that does not close;
- two entries have the same "### " heading.

Usage:
    release-notes.py             print the joined page
    release-notes.py --check     fail when an entry is not correct
    release-notes.py --selftest

Standard library only.
"""

import pathlib
import re
import stat
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parent.parent
NOTES = ROOT / "docs" / "release-notes"
PAGE = "unreleased.md"
ENTRIES = "unreleased"
SECTION = "## Breaking changes"
FILE_MAX = 64 << 10

FILE_NAME = re.compile(r"[a-z0-9]+(?:-[a-z0-9]+)*\.md")
HEADING = re.compile(r" {0,3}(#{1,6})(?:[ \t]|$)")
# A line of "=" or "-" makes a heading of the text line above it.
UNDERLINE = re.compile(r" {0,3}(?:=+|-+)[ \t]*")
FENCE = re.compile(r" {0,3}(`{3,}(?=[^`]*$)|~{3,})(.*)$")


def headings(text):
    """Return the heading lines outside code fences, and whether a fence stays open."""
    found = []
    fence = above = ""
    for line in text.split("\n"):
        mark = FENCE.match(line)
        if fence:
            closes = mark and mark[1].startswith(fence) and not mark[2].strip()
            fence = "" if closes else fence
        elif mark:
            fence = mark[1]
        elif HEADING.match(line):
            found.append(line.strip())
        elif above and UNDERLINE.fullmatch(line):
            found.append(f"## {above}")
        above = "" if fence or mark or HEADING.match(line) else line.strip()
    return found, bool(fence)


def entry_errors(name, text):
    """Return what is wrong with the text of one entry."""
    errors = []
    first, _, rest = text.partition("\n")
    if not re.fullmatch(r"### \S.*", first):
        errors.append(f'{name}: the first line is not a "### " heading')
    elif not rest.strip():
        errors.append(f"{name}: no text below the heading")
    found, is_open = headings(text)
    for heading in found:
        if HEADING.match(heading)[1] in ("#", "##"):
            errors.append(f'{name}: "{heading}" starts a new section, use "###" or lower')
    if is_open:
        errors.append(f"{name}: a code fence does not close")
    return errors


def read_entry(path):
    """Return the text and the error of one entry. One of the two is empty."""
    if not FILE_NAME.fullmatch(path.name):
        return "", f'{path.name}: use lower-case letters, digits and "-", with ".md"'
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode):
        return "", f"{path.name}: not a regular file"
    if info.st_size > FILE_MAX:
        return "", f"{path.name}: {info.st_size} bytes, the limit is {FILE_MAX}"
    try:
        return path.read_bytes().decode("utf-8"), ""
    except UnicodeDecodeError:
        return "", f"{path.name}: not UTF-8 text"


def join(notes):
    """Return the joined page and the list of errors."""
    page = (notes / PAGE).read_text(encoding="utf-8")
    page_headings, page_open = headings(page)
    errors = []
    sections = [h for h in page_headings if HEADING.match(h)[1] == "##"]
    if page_open or not sections or sections[-1] != SECTION:
        errors.append(f'{PAGE}: the last section is not "{SECTION}"')

    parts = [page.rstrip("\n")]
    owner = {h: PAGE for h in page_headings if h.startswith("### ")}
    directory = notes / ENTRIES
    for path in sorted(directory.iterdir()) if directory.is_dir() else []:
        text, error = read_entry(path)
        found = [error] if error else entry_errors(path.name, text)
        errors += found
        if found:
            continue
        for heading in headings(text)[0]:
            if not heading.startswith("### "):
                continue
            if heading in owner:
                errors.append(f'{path.name}: "{heading}" is in {owner[heading]} too')
            owner[heading] = path.name
        parts.append(text.rstrip("\n"))
    return "\n\n".join(parts) + "\n", errors


def selftest():
    """Check the rules on small examples. Return the failures."""
    page = f"# Notes\n\n{SECTION}\n\n### Old\n\n- Old text.\n"
    good = {"b-two.md": b"### Two\n\n- Two.\n", "a-one.md": b"### One\n\n```sh\n# a comment\nb\n---\n```\n"}
    refused = {
        "upper case name": ({"Bad.md": b"### A\n\n- a\n"}, "lower-case"),
        "other suffix": ({"a.txt": b"### A\n\n- a\n"}, "lower-case"),
        "no heading": ({"a.md": b"- a\n"}, "first line"),
        "blank first line": ({"a.md": b"\n### A\n\n- a\n"}, "first line"),
        "no text": ({"a.md": b"### A\n\n"}, "no text"),
        "section": ({"a.md": b"### A\n\n## B\n\n- b\n"}, "new section"),
        "title": ({"a.md": b"### A\n\n# B\n\n- b\n"}, "new section"),
        "underline": ({"a.md": b"### A\n\nB\n---\n\n- b\n"}, "new section"),
        "open fence": ({"a.md": b"### A\n\n```sh\nls\n"}, "does not close"),
        "same as page": ({"a.md": b"### Old\n\n- a\n"}, "is in unreleased.md too"),
        "same as entry": ({"a.md": b"### A\n\n- a\n", "b.md": b"### A\n\n- b\n"}, "is in a.md too"),
        "not UTF-8": ({"a.md": b"### A\n\n\xff\n"}, "not UTF-8"),
        "too large": ({"a.md": b"### A\n\n" + b"a" * FILE_MAX}, "the limit is"),
    }
    failures = []

    def run(files, text=page, link=False):
        with tempfile.TemporaryDirectory() as tmp:
            notes = pathlib.Path(tmp)
            (notes / PAGE).write_text(text, encoding="utf-8")
            if files or link:
                (notes / ENTRIES).mkdir()
            for name, data in files.items():
                (notes / ENTRIES / name).write_bytes(data)
            if link:
                (notes / ENTRIES / "a.md").symlink_to(notes / PAGE)
            return join(notes)

    if run({}) != (page, []):
        failures.append("no directory: the page changed")
    joined = page + "\n### One\n\n```sh\n# a comment\nb\n---\n```\n\n### Two\n\n- Two.\n"
    if run(good) != (joined, []):
        failures.append("two entries: the joined page is not correct")
    for case, (files, want) in refused.items():
        errors = run(files)[1]
        if len(errors) != 1 or want not in errors[0]:
            failures.append(f"{case}: got {errors}")
    if not any("not a regular file" in e for e in run({}, link=True)[1]):
        failures.append("symbolic link: not refused")
    if not run({}, text=page + "\n## Fixes\n")[1]:
        failures.append("page with another last section: not refused")
    return failures


def main(args):
    if args == ["--selftest"]:
        failures = selftest()
        for failure in failures:
            print(f"release-notes selftest: {failure}", file=sys.stderr)
        if not failures:
            print("release-notes selftest: ok")
        return 1 if failures else 0
    if args not in ([], ["--check"]):
        print("usage: release-notes.py [--check | --selftest]", file=sys.stderr)
        return 2
    page, errors = join(NOTES)
    for error in errors:
        print(f"release-notes: {error}", file=sys.stderr)
    if errors:
        return 1
    if not args:
        sys.stdout.write(page)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
