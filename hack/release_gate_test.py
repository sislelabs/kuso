#!/usr/bin/env python3
"""The ship gates of hack/release.sh, run against a throwaway repo and a stub gh."""
import os
import re
import subprocess
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
src = open(os.path.join(HERE, "release.sh")).read()
gates = re.search(r"^# Ship gates\..*?^SOURCE_COMMIT=[^\n]*\n", src, re.S | re.M).group(0)
helpers = "".join(re.search(rf"^{n}\(\) .*\n", src, re.M).group(0) for n in ("log", "warn", "fail"))
SCRIPT = f'set -euo pipefail\n{helpers}{gates}echo "RESULT $BREAKING $CI_STATE [$GATE_FORCED] $CI_URL"\n'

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
    f.write('#!/usr/bin/env bash\n[ "$GH_RUN" = down ] && exit 1\n[ -z "$GH_RUN" ] || echo "$GH_RUN"\n')
os.chmod(os.path.join(bindir, "gh"), 0o755)


def gate(run, force="", breaking="no", dry="0"):
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env.update(PATH=bindir + ":" + env["PATH"], GH_RUN=f"{run} {URL}" if " " in run else run,
               FORCE=force, BREAKING=breaking, DRY_RUN=dry)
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

git("checkout", "-q", "-b", "fix/x", cwd=repo)
refused("FORCE=branch", GREEN)
ships("false green [branch]", GREEN, force="branch")
git("checkout", "-q", "main", cwd=repo)
git("commit", "-q", "--allow-empty", "-m", "two", cwd=origin)
refused("FORCE=behind", GREEN)
ships("false red [behind,red]", RED, force="red,behind")

print("release_gate_test: ok")
