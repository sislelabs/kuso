#!/usr/bin/env python3
"""Write the licence texts of everything compiled into kuso's own binaries and
web UI: hack/third-party-notices.py OUT

Run by `make ship`. The result goes into the kuso-server image and onto the
GitHub release, next to the CLI binaries. The operator image writes its own
(operator/Dockerfile). Fails on a dependency that names no licence, so a new
one can't slip through. Needs go, pnpm and web/node_modules (installed when
missing).
"""
import json
import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
# What is shipped, and for which systems.
BINARIES = [
    ("server-go", "./cmd/...", ["linux"]),
    ("cli", "./cmd", ["linux", "darwin", "windows"]),
    ("mcp", ".", ["linux", "darwin", "windows"]),
]
LICENCE_FILE = re.compile(r"^(licen[cs]e|copying|notice|unlicense)", re.I)
MODULE = "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}"


def run(cmd, cwd, **env):
    return subprocess.run(cmd, cwd=os.path.join(ROOT, cwd), env={**os.environ, **env}, check=True, stdout=subprocess.PIPE, text=True).stdout


def texts(directory):
    """The licence files of a package, longest names last so LICENSE leads."""
    out = []
    for name in sorted(os.listdir(directory), key=lambda n: (len(n), n)):
        path = os.path.join(directory, name)
        if LICENCE_FILE.match(name) and not name.endswith(".go") and os.path.isfile(path):
            with open(path, encoding="utf-8", errors="replace") as fh:
                out.append(fh.read().strip())
    return out


def go_modules():
    found = {("The Go standard library", run(["go", "env", "GOVERSION"], ".").strip()): texts(run(["go", "env", "GOROOT"], ".").strip())}
    for directory, package, systems in BINARIES:
        for goos in systems:
            for line in set(run(["go", "list", "-deps", "-f", MODULE, package], directory, GOOS=goos, CGO_ENABLED="0").split("\n")):
                if line.strip():
                    path, version, module = line.split("\t")
                    found[(path, version)] = texts(module)
    return found


def npm_packages():
    if not os.path.isdir(os.path.join(ROOT, "web/node_modules")):
        subprocess.run(["pnpm", "install", "--frozen-lockfile"], cwd=os.path.join(ROOT, "web"), check=True, stdout=sys.stderr)
    found = {}
    for licence, packages in json.loads(run(["pnpm", "licenses", "list", "--prod", "--json"], "web")).items():
        for p in packages:
            for version, path in zip(p["versions"], p["paths"]):
                # Some packages name their licence but don't ship its text.
                found[(p["name"], version)] = texts(path) or [f"Licence: {licence}. Author: {p.get('author') or 'not named'}. The package carries no licence text."] if licence != "Unknown" else texts(path)
    return found


def main(argv):
    if len(argv) != 1:
        raise SystemExit(__doc__)
    sections = [("Go modules (kuso-server, kuso, kuso-mcp)", go_modules()), ("npm packages (web UI)", npm_packages())]
    missing = [f"{name} {version}" for _, found in sections for (name, version), t in found.items() if not t]
    if missing:
        raise SystemExit("no licence found for: " + ", ".join(sorted(missing)))
    with open(argv[0], "w", encoding="utf-8") as out:
        out.write("kuso contains the software below, each under its own licence.\nkuso itself: see LICENSE and NOTICE.\n")
        for title, found in sections:
            out.write(f"\n\n{'=' * 78}\n{title}\n{'=' * 78}\n")
            for (name, version), t in sorted(found.items()):
                out.write(f"\n\n{'-' * 78}\n{name} {version}\n{'-' * 78}\n\n" + "\n\n".join(t) + "\n")
    print(f"{argv[0]}: " + ", ".join(f"{len(found)} {title.split(' (')[0]}" for title, found in sections))


if __name__ == "__main__":
    main(sys.argv[1:])
