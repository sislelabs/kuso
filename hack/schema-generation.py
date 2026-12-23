#!/usr/bin/env python3
"""Usage: hack/schema-generation.py vX.Y.Z

Adds the control-plane schema that vX.Y.Z ships to the generations
TestControlPlaneRestore_EveryGeneration_Docker restores dumps between, unless
one of them already has it. TestSchemaGenerations_CoverTheNewestRelease fails
on the release's tag otherwise. hack/release.sh runs this in every ship.
"""
import glob
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DB = os.path.join(ROOT, "server-go/internal/db")
TEST = os.path.join(ROOT, "server-go/internal/http/handlers/backup_cp_generations_test.go")
DIR = os.path.join(ROOT, "server-go/internal/http/handlers/testdata/schema_generations")


def read(path):
    with open(path, "rb") as f:
        return f.read()


def main(version):
    schema = read(os.path.join(DB, "schema.sql"))
    migrations = max(int(os.path.basename(p)[:4]) for p in glob.glob(os.path.join(DB, "migrations", "[0-9]*.sql")))
    src = read(TEST).decode()
    # A second try at the same release replaces what the first one added.
    src = re.sub(r'\t\{"%s", "[^"]+", \d+\},\n' % re.escape(version), "", src)
    entries = re.findall(r'^\t\{"(v[^"]+)", "(v[^"]+)", (\d+)\},$', src, re.M)
    if not entries:
        sys.exit(f"schema-generation: no schemaGenerations entries in {TEST}")
    same = [(s, int(n)) for _, s, n in entries if read(os.path.join(DIR, s + ".sql")) == schema]
    if any(n == migrations for _, n in same):
        print(f"schema of {version} is already one of the generations")
        return
    name = same[0][0] if same else version
    if not same:
        with open(os.path.join(DIR, version + ".sql"), "wb") as f:
            f.write(schema)
    first = "\t{\"%s\", " % entries[0][0]
    src = src.replace(first, f'\t{{"{version}", "{name}", {migrations}}},\n{first}', 1)
    with open(TEST, "w") as f:
        f.write(src)
    print(f"added {version} to schemaGenerations (schema {name}.sql, {migrations} migrations)")


if len(sys.argv) != 2 or not re.fullmatch(r"v\d+\.\d+\.\d+(-[A-Za-z0-9.-]+)?", sys.argv[1]):
    sys.exit(__doc__)
main(sys.argv[1])
