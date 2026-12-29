"""Random histories of an s3 addon: objects come, go and change, runs die
halfway, addons are re-created and adopted, retention passes. After every run,
each snapshot that is still offered must give back exactly the bucket as it was
when it was taken, and nothing may be stored that no snapshot needs. In
between the operator may be back at v0.62.0 for some days, which takes full
copies and runs its own prune, the real script."""

import importlib.util
import os
import random
import re
import shutil
import subprocess
import sys
import tempfile
import time

path, seeds = sys.argv[1], range(int(sys.argv[2]), int(sys.argv[3]))
os.environ.update(BUCKET="b", PROJECT="p", ADDON="a", RETENTION_DAYS="5", SRC_BUCKET="files", S3_ENDPOINT="http://x",
                  AWS_ACCESS_KEY_ID="k", AWS_SECRET_ACCESS_KEY="s", SRC_ENDPOINT="http://y", SRC_ACCESS_KEY="k", SRC_SECRET_KEY="s")
DAY = 86400


class Fake:
    """An S3 with contents {bucket: {key: (body, etag, modified)}}."""

    def __init__(self):
        self.contents, self.clock, self.on_put = {}, 0, None

    def put(self, bucket, key, body):
        self.clock += 1
        self.contents.setdefault(bucket, {})[key] = (body, f"e{hash(body)}", f"t{self.clock}")

    def request(self, method, bucket, key="", query=None, body=b""):
        objs = self.contents.setdefault(bucket, {})
        if method == "PUT":
            if self.on_put:
                self.on_put(key)
            self.put(bucket, key, body)
        elif method == "DELETE":
            objs.pop(key, None)
        return 200, b""

    def ok(self, method, bucket, key="", query=None, body=b""):
        return self.request(method, bucket, key, query, body)[1]

    def buckets(self):
        return list(self.contents)

    def get(self, bucket, key):
        got = self.contents.get(bucket, {}).get(key)
        return got and got[0]

    def objects(self, bucket, prefix=""):
        for k, (body, etag, modified) in sorted(self.contents.get(bucket, {}).items()):
            if k.startswith(prefix):
                yield k[len(prefix):], len(body), etag, modified

    def folders(self, bucket, prefix):
        return sorted({k[len(prefix):].split("/")[0] for k in self.contents.get(bucket, {}) if "/" in k[len(prefix):]})


class Died(BaseException):
    pass


def load():
    spec = importlib.util.spec_from_file_location("snap", path)
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    m.log = lambda s: logs.append(s)
    m.time = type("T", (), {"time": staticmethod(lambda: now), "sleep": staticmethod(lambda s: None)})
    return m


OLD_PRUNE = os.path.join(os.path.dirname(os.path.abspath(__file__)), "s3_prune_v0.62.0.sh")
box = tempfile.mkdtemp()
for name, body in {
    "aws": """case "$2" in
  ls) cat "$BOX/listing" ;;
  cp) cat "$BOX/owner" ;;
  rm) for a; do case "$a" in s3://b/*) printf '%s\\n' "${a#s3://b/}" >> "$BOX/removed" ;; esac; done ;;
esac""",
    "date": 'case "$*" in "+%s") echo "$NOW" ;; *) echo "$CUTOFF_AT" ;; esac',
}.items():
    with open(f"{box}/{name}", "w") as f:
        f.write("#!/bin/sh\n" + body + "\n")
    os.chmod(f"{box}/{name}", 0o755)


def old_prune(data):
    with open(f"{box}/listing", "w") as f:
        f.writelines(f"                           PRE {n}/\n" for n in data.folders("b", "p/a/"))
    with open(f"{box}/owner", "wb") as f:
        f.write(data.get("b", "p/a/.kuso-owner.json") or b"")
    open(f"{box}/removed", "w").close()
    out = subprocess.run(["bash", OLD_PRUNE], capture_output=True, text=True, env={
        **os.environ, "PATH": f"{box}:{os.environ['PATH']}", "BOX": box, "PREFIX": "p/a/", "NOW": str(int(now)),
        "CUTOFF_AT": time.strftime("%Y%m%d%H%M%S", time.gmtime(now - 5 * DAY))})
    assert out.returncode == 0 and "==> pruning" in out.stdout and "listing failed" not in out.stdout, out
    for prefix in open(f"{box}/removed").read().splitlines():
        for k in [k for k in data.contents["b"] if k.startswith(prefix)]:
            del data.contents["b"][k]


def broken_predecessor():
    """A damaged snapshot of a deleted addon of the same name, which nobody
    would ever clear away, holds up nothing."""
    global now
    data, app = Fake(), Fake()
    app.put("files", "k", b"v")
    data.put("b", "p/a/.snap-20200101T000000Z/.kuso-snapshot.manifest.json", b"{")
    os.environ.update(OWNER_SINCE="20200601000000", OWNER_UID="u")
    m = load()
    m.store, m.S3 = lambda: data, lambda *a, **k: app

    def copy(src, dst, names, left):
        for k in names:
            data.put("b", f"p/a/{dst[5:]}/{k}", app.get(src[4:], k))
        return left(names)

    m.copy = copy
    for day in range(10):
        now += DAY
        m.backup(time.strftime("%Y%m%dT%H%M%SZ", time.gmtime(now)))
    kept = [k for k in data.contents["b"] if k.endswith(m.MANIFEST)]
    assert len(kept) == 1 + 6, ("retention stopped", kept)


def failing_bucket():
    """One bucket that can't be copied costs the others nothing, a retry
    copies nothing twice, and what it left goes with a later run."""
    global now
    data, app, copies = Fake(), Fake(), []
    for b in ("files", "broken", "zeta"):
        app.put(b, "k", b"v")
    os.environ.update(OWNER_SINCE="", OWNER_UID="")
    m = load()
    m.store, m.S3 = lambda: data, lambda *a, **k: app

    def copy(src, dst, names, left):
        copies.append(src)
        if src != "app:broken":
            for k in names:
                data.put("b", f"p/a/{dst[5:]}/{k}", app.get(src[4:], k))
        return left(names)

    def rclone(args, **kw):
        for n in open(args[3]).read().split():
            data.contents["b"].pop(args[1][6:] + "/" + n)

    m.copy, m.rclone = copy, rclone
    for attempt in range(3):
        try:
            m.backup("20231114T221320Z")
        except RuntimeError as e:
            assert "bucket backup failed for: broken" in str(e), e
        else:
            raise AssertionError("the run passed for a good one")
    assert copies.count("app:files") == copies.count("app:zeta") == 1, copies
    done = [k for k in data.contents["b"] if k.endswith(m.MANIFEST)]
    assert len(done) == 2, done
    now += DAY
    app.contents.pop("broken")
    m.backup("20231115T221320Z")
    assert not [k for k in data.contents["b"] if "broken" in k], "the unfinished snapshot stays"
    assert copies.count("app:files") == 1, "an unchanged object was copied again"

    # A run that can't see every bucket must not pass for one that did.
    def refuse(*a, **k):
        raise RuntimeError("no")

    app.buckets = refuse
    try:
        m.backup("20231115T231320Z")
    except RuntimeError as e:
        assert "(bucket listing)" in str(e), e
    else:
        raise AssertionError("a failed bucket listing left the run successful")


now, logs = 1_700_000_000.0, []
failing_bucket()
broken_predecessor()
rollbacks = 0
for seed in seeds:
    rnd = random.Random(seed)
    now, logs = 1_700_000_000.0, []
    data, app = Fake(), Fake()
    app.contents = {"files": {}, "extra": {}}
    truth = {}  # snapshot -> bucket contents
    taken_ever = set()
    owner_since, incarnation = 0.0, 0
    keys = [f"dir{i % 3}/k{i}" for i in range(12)]
    os.environ.update(OWNER_SINCE="", OWNER_UID="u0")
    shared = 0
    for step in range(rnd.randint(8, 30)):
        now += rnd.choice([0.01, 0.3, 1, 1, 1, 2, 6]) * DAY
        for bucket in app.contents:
            for k in rnd.sample(keys, rnd.randint(0, 4)):
                if rnd.random() < 0.3:
                    app.contents[bucket].pop(k, None)
                else:
                    app.put(bucket, k, b"v%d" % rnd.randint(0, 10**6))
        if rnd.random() < 0.06:  # deleted and made again under the same name
            incarnation += 1
            os.environ.update(OWNER_SINCE=time.strftime("%Y%m%d%H%M%S", time.gmtime(now)), OWNER_UID=f"u{incarnation}")
            now += 60
            owner_since = now - 60
        if rnd.random() < 0.05:  # adopted
            data.put("b", "p/a/.kuso-owner.json", f'{{"addonUID":"u{incarnation}"}}'.encode())
        if rnd.random() < 0.05:  # somebody loses a stored object
            stored = [k for k in data.contents.get("b", {}) if "/k" in k]
            if stored:
                victim = rnd.choice(stored)
                del data.contents["b"][victim]
                for name in [n for n in truth if any(e == victim for e in truth[n][1])]:
                    del truth[name]
        m = load()
        if rnd.random() < 0.02:  # the operator is rolled back for some days
            m.ROOT = "p/a/"
            ours = [n for n in truth if data.get("b", f"p/a/{n}/{m.MANIFEST}") is not None and data.get("b", f"p/a/{n}/{m.INDEX}") is not None]
            for _ in range(rnd.randint(1, 8)):
                now += DAY
                stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime(now))
                for bucket, name in (("files", stamp), ("extra", stamp + ".bucket-extra")):
                    copied = {k: v[0] for k, v in app.contents[bucket].items()}
                    for k, body in copied.items():
                        data.put("b", f"p/a/{name}/{k}", body)
                    data.put("b", f"p/a/{name}/{m.MANIFEST}", b'{"payloadKind":"s3-snapshot"}')
                    taken_ever.add(name)
                    truth[name] = (copied, {f"p/a/{name}/{k}" for k in copied})
            old_prune(data)
            for name in ours:
                # What v0.62.0 lists and restores.
                assert not re.match(r"\d{8}T\d{6}Z", name), (name, "is taken for a full copy")
                got = {e[0]: data.get("b", f"p/a/{e[4]}/{e[0]}") for e in m.load_index(data, name, m.manifest(data, name))}
                assert got == truth[name][0], (seed, step, name, "lost objects to the old prune")
            rollbacks += bool(ours)
            now += DAY / 2
        m.store = lambda: data
        m.S3 = lambda *a, **k: app
        dies = rnd.random() < 0.15
        budget = rnd.randint(1, 25)

        def tick():
            global budget
            budget -= 1
            if dies and budget <= 0:
                raise Died

        def copy(src, dst, names, left):
            bucket, folder = src.split(":")[1], dst.split(":")[1]
            for k in names:
                tick()
                if k in app.contents[bucket]:
                    data.put("b", f"p/a/{folder}/{k}", app.contents[bucket][k][0])
            return left(names)

        def rclone(args, **kw):
            root = args[1].removeprefix("dst:b/") + "/"
            if args[0] == "purge":
                names = [k for k in data.contents["b"] if k.startswith(root)]
            else:
                names = [root + n for n in open(args[args.index("--files-from-raw") + 1]).read().split("\n") if n]
            for k in names:
                tick()
                data.contents["b"].pop(k, None)

        m.copy, m.rclone = copy, rclone
        data.on_put = lambda key: tick()
        stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime(now))
        frozen = {b: {k: v[0] for k, v in objs.items()} for b, objs in app.contents.items()}
        for attempt in range(2):
            try:
                m.backup(stamp)
                break
            except Died:
                if rnd.random() < 0.5:
                    break
                dies = False
        data.on_put = None

        # What is offered: folders with a manifest.
        offered = [n for n in data.folders("b", "p/a/") if data.get("b", f"p/a/{n}/{m.MANIFEST}") is not None]
        needed = set()
        for name in offered:
            man = m.manifest(data, name)
            if "index" not in man:  # a full copy of the old chart
                if name in truth:
                    assert {k: data.get("b", f"p/a/{name}/{k}") for k in truth[name][0]} == truth[name][0], (seed, step, name)
                needed |= {k for k in data.contents["b"] if k.startswith(f"p/a/{name}/")}
                continue
            entries = m.load_index(data, name, man)
            places = {f"p/a/{e[4]}/{e[0]}" for e in entries}
            needed |= places
            if m.stamp(name) == stamp:
                taken_ever.add(name)
                truth[name] = ({e[0]: frozen["extra" if ".bucket" in name else "files"][e[0]] for e in entries}, places)
                assert truth[name][0] == frozen["extra" if ".bucket" in name else "files"], (seed, name, "is not the bucket")
                shared += sum(e[4] != name for e in entries)
            if name in truth:
                got = {e[0]: data.get("b", f"p/a/{e[4]}/{e[0]}") for e in entries}
                assert got == truth[name][0], (seed, step, name, "no longer restores")
        # The newest three of each bucket always stay, and all within retention.
        for series in ("", ".bucket-extra"):
            taken = sorted((n for n in taken_ever if m.series(n) == series and m.stamp_time(n) >= owner_since), key=m.stamp)
            assert set(taken[-3:]) <= set(offered), (seed, step, "a recent snapshot is gone")
            fresh = {n for n in taken if m.stamp_time(n) > now - 5 * DAY}
            assert fresh <= set(offered), (seed, step, "a snapshot went before its retention ended", fresh - set(offered))
            if not dies:
                old = [n for n in taken[:-3] if m.stamp_time(n) < now - 5 * DAY]
                assert not set(old) & set(offered), (seed, step, "expired snapshots stay", old)
        if not dies and not any("WARNING" in line for line in logs[-1:]):
            # Nothing is left behind but unfinished runs too young to judge
            # and what a predecessor stored.
            for k in data.contents["b"]:
                folder, _, rest = k[4:].partition("/")
                if rest.startswith(m.MARK) or not rest or k in needed or not m.owned(data)(folder):
                    continue
                young = now - m.stamp_time(folder) <= m.DEAD_AFTER
                assert young, (seed, step, "stored for nothing", k)
    assert seed % 10 or shared, (seed, "nothing was ever shared")
assert rollbacks, "no history had a rollback"
shutil.rmtree(box)
print("ok", len(seeds), "rollbacks", rollbacks)
