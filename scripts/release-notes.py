#!/usr/bin/env python3
"""Check the release note entries, and print the release notes as one page.

Each pull request adds its entry as a new file in docs/release-notes/unreleased/,
so two pull requests never edit the same lines. The page
docs/release-notes/unreleased.md holds the entries from before this rule. Its
last section is "## Breaking changes". The joined page is this page, and then
each entry in the order of the file names.

No entry may start a section of the page, or change how the entries after it
show. The check does not parse Markdown. It accepts only lines that are safe by
themselves. The check fails when:

- the last section of the page is not "## Breaking changes";
- a name in the directory is not lower-case letters, digits and "-", with ".md";
- an entry is not a regular file, is not UTF-8 text, or is over 64 KiB;
- an entry has a control character other than the line feed, for example a tab
  or a carriage return;
- the first line of an entry is not a "### " heading, or the entry has no text
  below it;
- two entries have the same "### " heading;
- a code block does not close, or a line in it holds three backticks.

A code block starts with a line of three backticks and an optional language
name of letters and digits, and ends with a line of three backticks. Both lines have no indent. The
check also fails on a line outside a code block that:

- holds three backticks or "~~~" in another form;
- has a double or an escaped backtick, or inline code that does not close on
  the same line;
- starts with "#" or "##", also in a list or a quote;
- is a lower heading with an indent, or with "#" at the start or the end of its
  text;
- has only "=" or only "-" characters;
- has "<" before a letter, "/", "!" or "?", outside inline code;
- has a link that does not start with "https://", outside inline code. A
  relative link cannot be correct in both the entry and the joined page;
- has a link definition, for example "[a]: https://example.com", outside inline
  code. It applies to the other entries too;
- has inline code directly after a URL, which can take the first backtick;
- has inline code with "|" and "<", which a table splits.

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
# Markdown removes "#" characters at the end of a heading, so "### A #" shows as
# "### A". A heading has none there, so equal headings are equal lines.
HEADING = re.compile(r"#{3,6} [^#\s](?:.*[^#\s])?")
FENCE_START = re.compile(r"```[A-Za-z0-9]*")
FENCE_END = "```"
CODE_SPAN = re.compile(r"`[^`]*`")
# The start of a line, with the marks of a list and a quote.
START = r"(?:[ >]|[-*+] |\d+[.)] )*"

# Each rule is a pattern that no line outside a code block can match, and what
# the line does.
REFUSED = [
    (re.compile(r"```|~~~"), "is not a correct start or end of a code block"),
    (re.compile(r"``|\\`"), "has a double or an escaped backtick"),
    (re.compile(r"^[^`]*`(?:[^`]*`[^`]*`)*[^`]*$"), "has inline code that does not close"),
    (re.compile(rf"^{START}##?(?: |$)"), 'starts a new section, use "###" or lower'),
    (re.compile(r"^[ >]*(?:=+|-+) *$"), "can make a heading of the line above it"),
]
# These rules read the line with a single backtick in place of each inline code.
REFUSED_TEXT = [
    (re.compile(r"<[A-Za-z/!?]"), "has HTML, which can hide the next entries"),
    (re.compile(r"\]\((?!https://)"), 'has a link that does not start with "https://"'),
    (re.compile(r"\]:"), "has a link definition, which applies to the other entries too"),
    (re.compile(r"(?i)(?:://|www\.)[^ ]*`"), "has inline code directly after a URL"),
]
LOWER_HEADING = re.compile(rf"^{START}#{{3,6}}(?: |$)")


def split_blocks(text):
    """Return the lines outside and inside code blocks, and whether a block stays open."""
    lines = []
    code = []
    in_block = False
    for line in text.split("\n"):
        if in_block:
            in_block = line != FENCE_END
            code += [line] if in_block else []
        elif FENCE_START.fullmatch(line):
            in_block = True
        else:
            lines.append(line)
    return lines, code, in_block


def titles(text):
    """Return the lines that are a "### " heading."""
    return [line for line in split_blocks(text)[0] if line.startswith("### ")]


def line_error(line):
    """Return what is wrong with one line outside the code blocks."""
    for rule, why in REFUSED:
        if rule.search(line):
            return why
    # A heading in a list is refused too, because it does not start the line.
    if LOWER_HEADING.search(line) and not HEADING.fullmatch(line):
        return 'is not a correct heading: no indent, and no "#" at the start or end of its text'
    for rule, why in REFUSED_TEXT:
        if rule.search(CODE_SPAN.sub("`", line)):
            return why
    if any("|" in code and "<" in code for code in CODE_SPAN.findall(line)):
        return 'has inline code with "|" and "<", which a table splits'
    return ""


def entry_errors(name, text):
    """Return what is wrong with the text of one entry."""
    if any(unicodedata.category(c) in ("Cc", "Zl", "Zp") and c != "\n" for c in text):
        return [f"{name}: a control character, for example a tab or a carriage return"]
    first, _, rest = text.partition("\n")
    errors = []
    if not first.startswith("### "):
        errors.append(f'{name}: the first line is not a "### " heading')
    elif not rest.strip():
        errors.append(f"{name}: no text below the heading")
    lines, code, is_open = split_blocks(text)
    errors += [f'{name}: "{line}" {why}' for line in lines if (why := line_error(line))]
    # Markdown ends a block at more forms of the last line than the check does.
    errors += [f'{name}: "{line}" holds three backticks in a code block' for line in code if "```" in line]
    if is_open:
        errors.append(f"{name}: a code block does not close")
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
    good_one = (
        "### One\n\n- `ls <dir>`, `a[0]: b` and 1 < 2.\n\n"
        "```json5\n# a comment\n## B\n### Two\nls <dir>\n---\n~~~\n```\n"
    )
    good_two = (
        "### Two\n\n- Two, [link](https://example.com).\n\n#### Part\n\n"
        "- `https://example.com/<name>`, `a|b`, https://example.com `<name>`\n"
    )
    good = {"b-two.md": good_two.encode() + b"\n\n", "a-one.md": good_one.encode()}

    def one(body, want):
        return {"a.md": b"### A\n\n" + body + b"\n"}, want

    refused = {
        "upper case name": ({"Bad.md": b"### A\n\n- a\n"}, "lower-case"),
        "underscore name": ({"a_b.md": b"### A\n\n- a\n"}, "lower-case"),
        "other suffix": ({"a.txt": b"### A\n\n- a\n"}, "lower-case"),
        "no heading": ({"a.md": b"- a\n"}, "first line"),
        "blank first line": ({"a.md": b"\n### A\n\n- a\n"}, "first line"),
        "no text": one(b"", "no text"),
        "section": one(b"## B", "new section"),
        "title": one(b"# B", "new section"),
        "empty section": one(b"##", "new section"),
        "indented section": one(b"   ## B", "new section"),
        "section in a list": one(b"- * + 1. 2) ## B", "new section"),
        "section in a quote": one(b"> ## B", "new section"),
        "heading with no text": one(b"###", "not a correct heading"),
        "lowest heading in a list": one(b"- ###### B", "not a correct heading"),
        "empty heading": one(b"### ###", "not a correct heading"),
        "heading that starts with #": one(b"### #B", "not a correct heading"),
        "heading that ends with #": one(b"### Old ###", "not a correct heading"),
        "indented heading": one(b"  ### Old", "not a correct heading"),
        "underline -": one(b"B\n---", "heading of the line above"),
        "underline =": one(b"B\n=", "heading of the line above"),
        "indented underline": one(b"- B\n  ---  ", "heading of the line above"),
        "underline in a quote": one(b"> B\n> ---", "heading of the line above"),
        "comment": one(b"text <!-- to do", "has HTML"),
        "tag": one(b"text <details>", "has HTML"),
        "upper case tag": one(b"text <DETAILS>", "has HTML"),
        "end tag": one(b"text </p>", "has HTML"),
        "processing instruction": one(b"<?a", "has HTML"),
        "tag between code": one(b"`a` <b> `c`", "has HTML"),
        "relative link": one(b"[a](../a.md)", "has a link"),
        "http link": one(b"[a](http://example.com)", "has a link"),
        "link definition": one(b"[a]: https://example.com", "has a link definition"),
        "code after a URL": one(b"https://example.com/`<b>`", "directly after a URL"),
        "code after a www name": one(b"WWW.example.com/`<b>`", "directly after a URL"),
        "code that a table splits": one(b"| `a | <b> | c` |", "a table splits"),
        "open block": one(b"```sh\nls", "does not close"),
        "block closed with an indent": one(b"```\nls\n  ```\n```", "in a code block"),
        "block closed with a space": one(b"```\nls\n``` \n```", "in a code block"),
        "block closed with more backticks": one(b"```\nls\n````\n```", "in a code block"),
        "block with an indent": one(b"  ```sh", "start or end of a code block"),
        "block in a list": one(b"- ```sh", "start or end of a code block"),
        "long fence": one(b"````", "start or end of a code block"),
        "inline fence": one(b"```ls```", "start or end of a code block"),
        "tilde fence": one(b"~~~", "start or end of a code block"),
        "double backtick": one(b"``a``", "double or an escaped"),
        "escaped backtick": one(b"\\`a` <b>`", "double or an escaped"),
        "open inline code": one(b"`a", "inline code"),
        "open inline code after another": one(b"`a` `b", "inline code"),
        "carriage return": one(b"B\r---\r", "control character"),
        "tab": one(b"-\t## B", "control character"),
        "line separator": one("B\u2028".encode(), "control character"),
        "paragraph separator": one("B\u2029".encode(), "control character"),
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
    joined = f"{page}\n{good_one}\n{good_two}"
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
