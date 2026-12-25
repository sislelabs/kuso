#!/usr/bin/env python3
"""The ship gates of hack/release.sh and its check of the release commit's tree,
run against a throwaway repo and a stub gh."""
import json
import os
import re
import shutil
import subprocess
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
src = open(os.path.join(HERE, "release.sh")).read()
gates = re.search(r"^# Ship gates\..*?^SOURCE_COMMIT=[^\n]*\n", src, re.S | re.M).group(0)
helpers = "".join(re.search(rf"^{n}\(\) .*\n", src, re.M).group(0) for n in ("log", "warn", "fail"))
SCRIPT = f'set -euo pipefail\n{helpers}{gates}echo "RESULT $BREAKING $CI_STATE [$GATE_FORCED] $CI_URL"\necho "MIN $MIN_SERVER"\necho "LATEST $RELEASE_LATEST"\n'

GREEN, RED = "completed success", "completed failure"
URL = "https://github.com/acme/kuso/actions/runs/1"

tmp = tempfile.TemporaryDirectory()
root = tmp.name


def git(*args, cwd):
    subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@t", *args], cwd=cwd, check=True, capture_output=True,
                   env={k: v for k, v in os.environ.items() if not k.startswith("GIT_")})


origin, repo, bindir = (os.path.join(root, d) for d in ("origin", "repo", "bin"))
os.mkdir(bindir)
git("init", "-q", "-b", "main", origin, cwd=root)
git("commit", "-q", "--allow-empty", "-m", "one", cwd=origin)
git("clone", "-q", origin, repo, cwd=root)
with open(os.path.join(bindir, "gh"), "w") as f:
    f.write('''#!/usr/bin/env bash
case "$1 $2" in
  "release list") [ -z "$GH_LIST_DOWN" ] || exit 1; cd "$GH_RELEASES" && ls ;;
  "release download") cat "$GH_RELEASES/$3" ;;
  *) [ "$GH_RUN" = down ] && exit 1; [ -z "$GH_RUN" ] || echo "$GH_RUN" ;;
esac
''')
os.chmod(os.path.join(bindir, "gh"), 0o755)


releases = os.path.join(root, "releases")
os.mkdir(releases)


def publish(tag, breaking, min_server, **manifest):
    m = {"version": tag, "crds": {"minServer": min_server}, "breaking": breaking, **manifest}
    with open(os.path.join(releases, tag), "w") as f:
        json.dump(m, f)


publish("v0.57.2", False, "v0.4.0")
publish("v0.58.0", True, "v0.4.0")


def gate(run, force="", breaking="no", dry="0", version="v0.62.0", **extra):
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env.update(PATH=bindir + ":" + env["PATH"], GH_RUN=f"{run} {URL}" if " " in run else run,
               FORCE=force, BREAKING=breaking, DRY_RUN=dry, VERSION=version, GH_RELEASES=releases, **extra)
    p = subprocess.run(["bash", "-c", SCRIPT], cwd=repo, env=env, capture_output=True, text=True)
    return p.returncode, p.stdout + p.stderr


def ships(want, *args, **kw):
    rc, out = gate(*args, **kw)
    assert rc == 0 and f"RESULT {want}" in out, (args, kw, out)


def refused(name, *args, **kw):
    rc, out = gate(*args, **kw)
    assert rc != 0 and name in out, (args, kw, out)


ships(f"false green [] {URL}", GREEN)
ships("true green []", GREEN, breaking="yes")
refused("FORCE=red", RED)
refused("FORCE=running", "in_progress ")
refused("FORCE=unknown", "completed cancelled")
refused("FORCE=unknown", "")
refused("FORCE=unknown", "down")
ships(f"false red [red] {URL}", RED, force="red")
ships("false running [running]", "in_progress ", force="running")
# An override covers only what it names, and has to name something.
refused("FORCE=running", "in_progress ", force="red")
refused("red, running, unknown, branch, behind", RED, force="1")
refused("BREAKING=yes or BREAKING=no", GREEN, breaking="")
refused("must be yes or no", GREEN, breaking="1")
ships("false red []", RED, breaking="", dry="1")



def min_server(want, version, **kw):
    rc, out = gate(GREEN, version=version, **kw)
    assert rc == 0 and f"\nMIN {want}\n" in out, (version, kw, out)


# A release names the newest breaking one before it, however long ago.
min_server("v0.58.0", "v0.58.1")
publish("v0.58.1", False, "v0.58.0")
min_server("v0.58.0", "v0.58.2")
min_server("v0.58.0", "v0.59.0", breaking="yes")
publish("v0.59.0", True, "v0.58.0")
min_server("v0.59.0", "v0.59.1")
min_server("v0.59.0", "v0.60.0-rc.1")
publish("v0.59.9", False, "v0.59.0")
publish("v0.59.10", False, "v0.59.0")
min_server("v0.59.0", "v0.59.11")
# A fix for an older line looks past what is newer, and doesn't become latest.
min_server("v0.58.0", "v0.58.2")


def latest(want, version, **kw):
    rc, out = gate(GREEN, version=version, **kw)
    assert rc == 0 and f"\nLATEST {want}\n" in out, (version, kw, out)


latest("false", "v0.58.2")
latest("false", "v0.59.5")
latest("true", "v0.59.11")
latest("false", "v0.60.0-rc.1")
# A final carries its candidates: a breaking one makes it breaking, and a
# candidate is never the release before the next one.
publish("v0.60.0-rc.1", True, "v0.59.0")
refused("v0.60.0-rc.1 was shipped as breaking", GREEN, version="v0.60.0")
refused("v0.60.0-rc.1 was shipped as breaking", GREEN, version="v0.60.1")
ships("true green []", GREEN, version="v0.60.0", breaking="yes")
ships("false green []", GREEN, version="v0.60.0-rc.2")
min_server("v0.59.0", "v0.60.0", breaking="yes")
rc, out = gate(GREEN, version="v0.60.0", dry="1")
assert rc == 0 and "v0.60.0-rc.1 was shipped as breaking" in out, out
publish("v0.60.0-rc.1", False, "v0.59.0")
ships("false green []", GREEN, version="v0.60.0")
os.remove(os.path.join(releases, "v0.60.0-rc.1"))
# A published version is never shipped again; a dry run only warns.
refused("v0.59.0 is already published", GREEN, version="v0.59.0")
refused("v0.58.1 is already published", GREEN, version="v0.58.1", breaking="yes")
rc, out = gate(GREEN, version="v0.59.0", dry="1")
assert rc == 0 and "v0.59.0 is already published" in out, out
# Whatever can't be read stops the ship.
refused("can't list the releases", GREEN, GH_LIST_DOWN="1")
refused("no release before v0.1.0", GREEN, version="v0.1.0")
for broken in ({"breaking": None}, {"crds": {}}, {"crds": {"minServer": ""}}, {"version": "v0.1.0"}):
    publish("v0.61.0", **{"breaking": False, "min_server": "v0.59.0"})
    with open(os.path.join(releases, "v0.61.0")) as f:
        m = {**json.load(f), **broken}
    with open(os.path.join(releases, "v0.61.0"), "w") as f:
        json.dump(m, f)
    refused("release.json of v0.61.0", GREEN, version="v0.61.1")
open(os.path.join(releases, "v0.61.0"), "w").close()
refused("release.json of v0.61.0", GREEN, version="v0.61.1")
min_server("unknown", "v0.61.1", dry="1")
os.remove(os.path.join(releases, "v0.61.0"))

# KUSO_RELEASE_ALLOW_DIRTY is recorded, and only when it let something through.
ships("false green []", GREEN, KUSO_RELEASE_ALLOW_DIRTY="1")
os.mkdir(os.path.join(repo, "cli"))
open(os.path.join(repo, "cli", "new.go"), "w").close()
refused("cli/new.go", GREEN)
ships("false green [dirty]", GREEN, KUSO_RELEASE_ALLOW_DIRTY="1")
ships("false red [dirty,red]", RED, force="red", KUSO_RELEASE_ALLOW_DIRTY="1")
shutil.rmtree(os.path.join(repo, "cli"))

git("checkout", "-q", "-b", "fix/x", cwd=repo)
refused("FORCE=branch", GREEN)
ships("false green [branch]", GREEN, force="branch")
git("checkout", "-q", "main", cwd=repo)
git("commit", "-q", "--allow-empty", "-m", "two", cwd=origin)
refused("FORCE=behind", GREEN)
ships("false red [behind,red]", RED, force="red,behind")


# The release commit's tree: a copy of this one's files, rewritten the way a
# ship does and left unformatted.
tree = re.search(r"^COMMIT_FILES=\(.*?^if \[\[", src, re.S | re.M).group(0)[:-len("if [[")]
TREE = f"set -euo pipefail\n{helpers}{tree}finish_release_tree\ncheck_release_tree\necho CHECKED\n"
top = os.path.dirname(HERE)
work = os.path.join(root, "work")
gitenv = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
for f in subprocess.run(["git", "ls-files", "-co", "--exclude-standard", "--", "hack", "deploy", "skills", "cli", "server-go", "operator", "CHANGELOG*"],
                        cwd=top, env=gitenv, check=True, capture_output=True, text=True).stdout.split("\n"):
    if f and os.path.isfile(os.path.join(top, f)):
        os.makedirs(os.path.dirname(os.path.join(work, f)), exist_ok=True)
        shutil.copy(os.path.join(top, f), os.path.join(work, f))
git("init", "-q", "-b", "main", work, cwd=root)
git("add", "-A", cwd=work)
git("commit", "-q", "-m", "one", cwd=work)

PINS = "server-go/internal/buildcontroller/imagepins.go"
SCHEMA = "server-go/internal/db/schema.sql"
GENERATIONS = "server-go/internal/http/handlers/backup_cp_generations_test.go"


def edit(path, change):
    with open(os.path.join(work, path)) as f:
        text = f.read()
    with open(os.path.join(work, path), "w") as f:
        f.write(change(text))


def check_tree(forced=""):
    p = subprocess.run(["bash", "-c", TREE], cwd=work, env={**gitenv, "VERSION": "v9.9.9", "GATE_FORCED": forced},
                       capture_output=True, text=True)
    return p.returncode, p.stdout + p.stderr


edit(PINS, lambda t: re.sub(r'":\s+"sha256', '":          "sha256', t))
assert subprocess.run(["gofmt", "-l", PINS], cwd=work, capture_output=True, text=True).stdout, "the rewrite left it formatted"
edit(SCHEMA, lambda t: t + "\n-- changed\n")
git("commit", "-q", "-m", "schema", SCHEMA, cwd=work)
for _ in range(2):  # a second try changes nothing
    rc, out = check_tree()
    assert rc == 0 and "CHECKED" in out, out
    assert not subprocess.run(["gofmt", "-l", PINS, GENERATIONS], cwd=work, capture_output=True, text=True).stdout
    with open(os.path.join(work, GENERATIONS)) as f:
        assert f.read().count('{"v9.9.9", "v9.9.9", ') == 1
    with open(os.path.join(work, SCHEMA)) as a, open(os.path.join(work, os.path.dirname(GENERATIONS), "testdata/schema_generations/v9.9.9.sql")) as b:
        assert a.read() == b.read()

edit("server-go/internal/db/stats.go", lambda t: t + "\n")
rc, out = check_tree()
assert rc != 0 and "not part of the release commit" in out and "stats.go" in out, out
git("checkout", "-q", "server-go/internal/db/stats.go", cwd=work)
edit("hack/install.sh", lambda t: t + "# drift\n")
rc, out = check_tree(forced="dirty")
assert rc != 0 and "would fail CI's checks" in out, out

print("release_gate_test: ok")
