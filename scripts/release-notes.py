#!/usr/bin/env python3
"""Check the release note entries, and print the release notes as one page.

Each pull request adds its entry as a new file in docs/release-notes/unreleased/,
so two pull requests never edit the same lines. The page
docs/release-notes/unreleased.md holds the entries from before this rule. Its
last section is "## Breaking changes". The joined page is this page, and then
each entry in the order of the file names.

The check does not parse Markdown. Its rules are for single lines, so they also
apply inside a code block. Thus no entry can change how the entries after it
show. The check fails when:

- the last section of the page is not "## Breaking changes";
- a name in the directory is not lower-case letters, digits and "-", with ".md";
- an entry is not a regular file, is not UTF-8 text, or is over 64 KiB;
- an entry has a control character other than the line feed, for example a tab
  or a carriage return;
- the first line of an entry is not a "### " heading with text, or the entry
  has no text below it;
- a line starts with "#" or "##", also in a list or a quote;
- a line has only "=" or only "-" characters;
- a line starts with "<", or holds "<!--";
- a code fence is not exactly three backticks, or does not close;
- a link does not start with "https://", because a relative link cannot be
  correct in both the entry and the joined page;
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
import unicodedata

ROOT = pathlib.Path(__file__).resolve().parent.parent
NOTES = ROOT / "docs" / "release-notes"
PAGE = "unreleased.md"
ENTRIES = "unreleased"
SECTION = "## Breaking changes"
FILE_MAX = 64 << 10

FILE_NAME = re.compile(r"[a-z0-9]+(?:-[a-z0-9]+)*\.md")
# The "#" characters that can end a heading do not show, so the title has none.
TITLE = re.compile(r"### [^#\s](?:.*[^#\s])?")
# The start of a line, with the marks of a list and a quote.
START = r"[ >]*(?:(?:[-*+]|\d+[.)]) +[ >]*)*"
FENCE = re.compile(START + r"(`{3,}|~{3,})(.*)")

# Each rule is a pattern that no line of an entry can match, and the advice.
REFUSED = [
    (re.compile(START + r"##?(?: |$)"), 'starts a new section, use "###" or lower'),
    (re.compile(r"[ >]*(?:=+|-+) *$"), "can make a heading of the line above it"),
    (re.compile(START + r"<|.*<!--"), "can start HTML, which can hide the next entries"),
    (re.compile(r".*\](?:\(|: *)(?!https://)"), 'has a link that does not start with "https://"'),
]


def titles(text):
    """Return the lines that start with "### "."""
    return [line for line in text.split("\n") if line.startswith("### ")]


def fence_error(lines):
    """Return what is wrong with the code fences, or the empty string."""
    is_open = False
    for line in lines:
        mark = FENCE.match(line)
        if not mark:
            continue
        if mark[1] != "```":
            return f'"{line.strip()}": use exactly three backticks'
        if is_open and mark[2].strip():
            return f'"{line.strip()}": the code fence before it does not close'
        is_open = not is_open
    return "a code fence does not close" if is_open else ""


def entry_errors(name, text):
    """Return what is wrong with the text of one entry."""
    if any(unicodedata.category(c) in ("Cc", "Zl", "Zp") and c != "\n" for c in text):
        return [f"{name}: a control character, for example a tab or a carriage return"]
    first, *rest = text.split("\n")
    errors = []
    if not TITLE.fullmatch(first):
        errors.append(f'{name}: the first line is not a "### " heading with text')
    elif not "".join(rest).strip():
        errors.append(f"{name}: no text below the heading")
    for line in rest:
        errors += [f'{name}: "{line}" {why}' for rule, why in REFUSED if rule.match(line)]
    if error := fence_error(rest):
        errors.append(f"{name}: {error}")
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
    errors = []
    sections = [line for line in page.split("\n") if line.startswith("## ")]
    if sections[-1:] != [SECTION]:
        errors.append(f'{PAGE}: the last section is not "{SECTION}"')

    parts = [page.rstrip("\n")]
    owner = {title: PAGE for title in titles(page)}
    directory = notes / ENTRIES
    for path in sorted(directory.iterdir()) if directory.is_dir() else []:
        text, error = read_entry(path)
        found = [error] if error else entry_errors(path.name, text)
        errors += found
        if found:
            continue
        for title in titles(text):
            if title in owner:
                errors.append(f'{path.name}: "{title}" is in {owner[title]} too')
            owner[title] = path.name
        parts.append(text.rstrip("\n"))
    return "\n\n".join(parts) + "\n", errors


def selftest():
    """Check the rules on small examples. Return the failures."""
    page = f"# Notes\n\n{SECTION}\n\n### Old\n\n- Old text.\n"
    good = {
        "b-two.md": b"### Two\n\n- Two, [link](https://example.com).\n\n#### Part\n\n\n",
        "a-one.md": b"### One\n\n- ```sh\n  ls <dir>\n  ```\n\n```\nls\n```\n",
    }

    def one(body, want):
        return {"a.md": b"### A\n\n" + body + b"\n"}, want

    refused = {
        "upper case name": ({"Bad.md": b"### A\n\n- a\n"}, "lower-case"),
        "underscore name": ({"a_b.md": b"### A\n\n- a\n"}, "lower-case"),
        "other suffix": ({"a.txt": b"### A\n\n- a\n"}, "lower-case"),
        "no heading": ({"a.md": b"- a\n"}, "first line"),
        "blank first line": ({"a.md": b"\n### A\n\n- a\n"}, "first line"),
        "empty heading": ({"a.md": b"### ###\n\n- a\n"}, "first line"),
        "closed heading": ({"a.md": b"### Old ###\n\n- a\n"}, "first line"),
        "no text": one(b"", "no text"),
        "section": one(b"## B", "new section"),
        "title": one(b"# B", "new section"),
        "empty section": one(b"##", "new section"),
        "indented section": one(b"   ## B", "new section"),
        "section in a list": one(b"- 1. ## B", "new section"),
        "section in a quote": one(b"> ## B", "new section"),
        "underline -": one(b"B\n---", "heading of the line above"),
        "underline =": one(b"B\n=", "heading of the line above"),
        "indented underline": one(b"- B\n  ---  ", "heading of the line above"),
        "comment": one(b"text <!-- to do", "can start HTML"),
        "tag": one(b"<details>", "can start HTML"),
        "tag in a list": one(b"- <h2>B</h2>", "can start HTML"),
        "relative link": one(b"[a](../a.md)", "has a link"),
        "relative link definition": one(b"[a]: ../a.md", "has a link"),
        "open fence": one(b"```sh\nls", "does not close"),
        "open fence in a list": one(b"- ```sh\n  ls", "does not close"),
        "fence in a fence": one(b"```\nls\n```sh\nls", "does not close"),
        "long fence": one(b"````\nls\n````", "exactly three"),
        "tilde fence": one(b"~~~\nls\n~~~", "exactly three"),
        "carriage return": one(b"B\r---\r", "control character"),
        "tab": one(b"-\t## B", "control character"),
        "line separator": one("B\u2028".encode(), "control character"),
        "same as page": ({"a.md": b"### Old\n\n- a\n"}, "is in unreleased.md too"),
        "same as entry": ({"a.md": b"### A\n\n- a\n", "b.md": b"### A\n\n- b\n"}, "is in a.md too"),
        "not UTF-8": one(b"\xff", "not UTF-8"),
        "too large": one(b"a" * FILE_MAX, "the limit is"),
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
    joined = (
        page
        + "\n### One\n\n- ```sh\n  ls <dir>\n  ```\n\n```\nls\n```\n"
        + "\n### Two\n\n- Two, [link](https://example.com).\n\n#### Part\n"
    )
    if run(good) != (joined, []):
        failures.append("two entries: the joined page is not correct")
    for case, (files, want) in refused.items():
        errors = run(files)[1]
        if len(errors) != 1 or want not in errors[0]:
            failures.append(f"{case}: got {errors}")
    if not any("not a regular file" in e for e in run({}, link=True)[1]):
        failures.append("symbolic link: not refused")
    for text in (page + "\n## Fixes\n", "# Notes\n"):
        if not run({}, text=text)[1]:
            failures.append(f"page {text!r}: the last section is not refused")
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
