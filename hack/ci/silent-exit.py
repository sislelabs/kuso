#!/usr/bin/env python3
"""Usage: hack/ci/silent-exit.py FILE...   (or --self-test)

Under `set -e`, `x=$(cmd)` with no `||` ends the script when cmd fails. When
cmd prints nothing on failure (grep without a match, getent, curl -s, anything
with 2>/dev/null) the user sees the script stop with no message, and the check
written on the next line never runs. Reports every such assignment.
"""
import re
import sys

ASSIGN = re.compile(r"^[ \t]*(?:\[\[.*?\]\][ \t]*(?:&&|\|\|)[ \t]*)?[A-Za-z_][A-Za-z0-9_]*=(\"?)\$\(", re.M)
SILENT = re.compile(
    r"2>\s*/dev/null|&>\s*/dev/null|\bgetent\b|\bgrep\b|\bcurl\s+(?:-[A-Za-z]+\s+)*-(?=[a-zA-Z]*s)(?![a-zA-Z]*S)[a-zA-Z]+"
)
ERREXIT = re.compile(r"^[ \t]*set -[a-zA-Z]*e", re.M)


def close_paren(s, i):
    """Index of the ) matching the ( at s[i], skipping quotes."""
    depth, q = 0, ""
    while i < len(s):
        c = s[i]
        if c == "\\" and q != "'":
            i += 1
        elif q:
            if c == q:
                q = ""
            elif q == '"' and s.startswith("$(", i):
                i = close_paren(s, i + 1)
        elif c in "'\"":
            q = c
        elif c == "(":
            depth += 1
        elif c == ")":
            depth -= 1
            if depth == 0:
                return i
        i += 1
    return len(s) - 1


def check(text):
    if not ERREXIT.search(text):
        return []
    out = []
    for m in ASSIGN.finditer(text):
        if text[text.rfind("\n", 0, m.start() + 1) + 1:m.end()].lstrip().startswith("#"):
            continue
        start = m.end() - 1
        end = close_paren(text, start)
        body = text[start + 1:end]
        tail = text[end + 1:].lstrip('"')
        tail = re.split(r"(?<!\\)\n", tail, maxsplit=1)[0].replace("\\\n", " ").strip()
        body = re.sub(r"\{[^{}]*\|\| true; \}", "", body)
        if tail.startswith("||") or re.search(r"\|\|[^|]*$", body):
            continue
        if SILENT.search(body):
            out.append(text.count("\n", 0, m.end()) + 1)
    return out


def self_test():
    head = "set -euo pipefail\n"
    for bad in (
        "x=$(getent hosts a | awk '{print $1}' | head -1)",
        'x="$(curl -fsL https://a | tr -d x)"',
        '  x=$(kubectl get svc a \\\n    -o name 2>/dev/null | tr a b)',
        "x=$(git tag | grep -v a | head -1)",
        '[[ -n "$x" ]] || x="$(git ls-remote a 2>/dev/null)"',
    ):
        assert check(head + bad + "\n"), bad
        assert not check(bad + "\n"), "no set -e: " + bad
    for ok in (
        "x=$(getent hosts a | head -1 || true)",
        "x=$(echo a | { grep b || true; } | tr a b)",
        'x="$(curl -fsL https://a)" || die "no"',
        'x="$(fetch a \\\n  b 2>/dev/null)" \\\n  || die "no"',
        "x=$(curl -fsSL https://a | tr a b)",
        "if x=$(getent hosts a); then :; fi",
        "local x=$(getent hosts a)",
        "# x=$(getent hosts a)",
        "x=$(mktemp)",
    ):
        assert not check(head + ok + "\n"), ok


def main(argv):
    self_test()
    if argv == ["--self-test"]:
        return 0
    bad = 0
    for f in argv:
        with open(f) as fh:
            for n in check(fh.read()):
                print(f"{f}:{n}: assignment can end the script without a message; add || true (or || die ...)")
                bad = 1
    return bad


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
