"""Incremental snapshots of an s3 addon's buckets.

  python3 s3-snapshot.py backup STAMP
  python3 s3-snapshot.py restore PROJECT/ADDON/SNAPSHOT

In the backup bucket, under <project>/<addon>/:

  .snap-<stamp>/              snapshot of S3_BUCKET
  .snap-<stamp>.bucket-<name>/  the same run's snapshot of another bucket
    <key>[.bin]               objects this run copied (.bin: rclone crypt)
    .kuso-snapshot.index      every object of the snapshot and the folder
                              that holds it; encrypted like a dump
    .kuso-snapshot.manifest.json  written last: without it, no snapshot
    .kuso-snapshot.partial    a run that has not finished
    .kuso-snapshot.expired    past retention; what is left here belongs to
                              newer snapshots

An object whose size, ETag and modification time are those in the last
snapshot is not copied again; the index points at the folder that has it.
Retention removes a stored object only when no snapshot that stays lists it.
A snapshot from before the index is a folder <stamp>/ with all its objects.
Kuso up to v0.62.0 lists, restores and prunes only those, each folder on its
own: after a rollback it must not take these for them.

Used by the backup CronJob (chart) and the restore Job (server-go); the two
copies of this file must be identical.
"""

import datetime
import gzip
import hashlib
import hmac
import http.client
import json
import os
import re
import subprocess
import sys
import tempfile
import time
import urllib.parse
import xml.etree.ElementTree as ET

MARK = ".kuso-snapshot."
MANIFEST, INDEX, PARTIAL, EXPIRED = (MARK + n for n in ("manifest.json", "index", "partial", "expired"))
FOLDER = ".snap-"
NAME = re.compile(r"(?:\.snap-)?(\d{8}T\d{6}Z)(\.bucket-.+)?")
KEEP_MIN = 3
# The backup Job's deadline is six hours, so an older unfinished run is dead.
DEAD_AFTER = 7 * 3600
BUCKET = os.environ["BUCKET"]
KEY = os.environ.get("BACKUP_ENCRYPTION_KEY", "")
KEY_ID = hashlib.sha256(f"kuso-backup-key:{KEY}".encode()).hexdigest()[:16] if KEY else ""


CLEANUP_ERRORS = (RuntimeError, OSError, ValueError, subprocess.SubprocessError)


def log(message):
    print(message, flush=True)


class S3:
    """The few S3 calls needed, signed (Signature Version 4), path-style."""

    def __init__(self, endpoint, key, secret, token="", region=""):
        url = urllib.parse.urlsplit(endpoint)
        self.tls, self.host, self.base = url.scheme != "http", url.netloc, url.path.rstrip("/")
        self.key, self.secret, self.token, self.region = key, secret, token, region or "us-east-1"

    def request(self, method, bucket, key="", query=None, body=b""):
        """(status, body); a refusal or an error answer that may pass is retried."""
        for attempt in range(30):
            try:
                status, data = self.once(method, bucket, key, query or {}, body)
                if status < 500 and status != 429:
                    return status, data
                problem = f"HTTP {status}"
            except (OSError, http.client.HTTPException) as e:
                problem = str(e) or type(e).__name__
            time.sleep(2)
        raise RuntimeError(f"{self.host} does not answer: {problem}")

    def once(self, method, bucket, key, query, body):
        path = self.base + "/" + urllib.parse.quote(f"{bucket}/{key}" if key else bucket, safe="/-_.~")
        qs = "&".join(f"{urllib.parse.quote(k, safe='-_.~')}={urllib.parse.quote(v, safe='-_.~')}" for k, v in sorted(query.items()))
        now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
        digest = hashlib.sha256(body).hexdigest()
        headers = {"host": self.host, "x-amz-content-sha256": digest, "x-amz-date": now}
        if self.token:
            headers["x-amz-security-token"] = self.token
        names = ";".join(sorted(headers))
        canonical = "\n".join([method, path, qs, *(f"{k}:{headers[k]}" for k in sorted(headers)), "", names, digest])
        scope = f"{now[:8]}/{self.region}/s3/aws4_request"
        sign = ("AWS4" + self.secret).encode()
        for part in (now[:8], self.region, "s3", "aws4_request"):
            sign = hmac.new(sign, part.encode(), hashlib.sha256).digest()
        text = "\n".join(["AWS4-HMAC-SHA256", now, scope, hashlib.sha256(canonical.encode()).hexdigest()])
        headers["Authorization"] = (f"AWS4-HMAC-SHA256 Credential={self.key}/{scope}, SignedHeaders={names}, "
                                    f"Signature={hmac.new(sign, text.encode(), hashlib.sha256).hexdigest()}")
        conn = (http.client.HTTPSConnection if self.tls else http.client.HTTPConnection)(self.host, timeout=300)
        try:
            conn.request(method, path + ("?" + qs if qs else ""), body or None, headers)
            res = conn.getresponse()
            return res.status, res.read()
        finally:
            conn.close()

    def ok(self, method, bucket, key="", query=None, body=b""):
        status, data = self.request(method, bucket, key, query, body)
        if status >= 300:
            raise RuntimeError(f"{method} {bucket}/{key}: HTTP {status}: {data.decode(errors='replace')[:300]}")
        return data

    def get(self, bucket, key):
        """The object, or None when there is none."""
        status, data = self.request("GET", bucket, key)
        if status == 404:
            return None
        if status >= 300:
            raise RuntimeError(f"GET {bucket}/{key}: HTTP {status}: {data.decode(errors='replace')[:300]}")
        return data

    def pages(self, bucket, **query):
        token = {}
        while True:
            root = ET.fromstring(self.ok("GET", bucket, query={"list-type": "2", "encoding-type": "url", **query, **token}))
            for el in root.iter():
                el.tag = el.tag.rpartition("}")[2]
            yield root
            if root.findtext("IsTruncated") != "true":
                return
            token = {"continuation-token": root.findtext("NextContinuationToken")}

    def buckets(self):
        return [name.text for name in ET.fromstring(self.ok("GET", "")).iterfind(".//{*}Bucket/{*}Name")]

    def objects(self, bucket, prefix=""):
        """(key without the prefix, size, ETag, last modified) of each object."""
        for page in self.pages(bucket, prefix=prefix):
            for c in page.iter("Contents"):
                yield (urllib.parse.unquote_plus(c.findtext("Key"))[len(prefix):], int(c.findtext("Size")),
                       (c.findtext("ETag") or "").strip('"'), c.findtext("LastModified"))

    def folders(self, bucket, prefix):
        return [urllib.parse.unquote_plus(c.findtext("Prefix"))[len(prefix):-1]
                for page in self.pages(bucket, prefix=prefix, delimiter="/") for c in page.iter("CommonPrefixes")]


def store():
    e = os.environ
    return S3(e["S3_ENDPOINT"], e["AWS_ACCESS_KEY_ID"], e["AWS_SECRET_ACCESS_KEY"], e.get("AWS_SESSION_TOKEN", ""), e.get("AWS_DEFAULT_REGION", ""))


def rclone(args, **kw):
    """rclone with the remotes app: (the addon's MinIO) and data: (the
    snapshots' objects, decrypted)."""
    e = dict(os.environ)
    side = "SRC" if "SRC_ENDPOINT" in e else "TGT"
    remote = {
        "APP": {"TYPE": "s3", "PROVIDER": "Other", "ENDPOINT": e[side + "_ENDPOINT"], "ENCODING": "Raw",
                "ACCESS_KEY_ID": e[side + "_ACCESS_KEY"], "SECRET_ACCESS_KEY": e[side + "_SECRET_KEY"]},
        # Raw: keys byte for byte. rclone's own encoding reads a key with
        # U+201B, its escape character, as another name.
        "DST": {"TYPE": "s3", "PROVIDER": "Other", "ENDPOINT": e["S3_ENDPOINT"], "ENCODING": "Raw",
                "ACCESS_KEY_ID": e["AWS_ACCESS_KEY_ID"], "SECRET_ACCESS_KEY": e["AWS_SECRET_ACCESS_KEY"],
                "SESSION_TOKEN": e.get("AWS_SESSION_TOKEN", ""), "REGION": e.get("AWS_DEFAULT_REGION") or "us-east-1"},
    }
    if KEY:
        password = subprocess.run(["rclone", "obscure", "-"], input=KEY, capture_output=True, text=True, check=True).stdout.strip()
        remote["DATA"] = {"TYPE": "crypt", "REMOTE": f"dst:{BUCKET}/{ROOT[:-1]}", "PASSWORD": password,
                          "FILENAME_ENCRYPTION": "off", "DIRECTORY_NAME_ENCRYPTION": "false"}
    else:
        remote["DATA"] = {"TYPE": "alias", "REMOTE": f"dst:{BUCKET}/{ROOT[:-1]}"}
    for name, conf in remote.items():
        for k, v in conf.items():
            e[f"RCLONE_CONFIG_{name}_{k}"] = v
    return subprocess.run(["rclone", *args, "--config", "", "--s3-no-check-bucket"], env=e, **kw)


def name_file(names):
    f = tempfile.NamedTemporaryFile("w", encoding="utf-8", newline="\n", delete=False)
    with f:
        f.writelines(n + "\n" for n in names)
    return f.name


# A list holds one name a line, and rclone loses a listed name with U+201B.
UNLISTABLE = re.compile(r"[\r\n\u201b]")


def copy(src, dst, keys, left):
    """Copies the keys and returns those that left(keys) says did not make it,
    after trying them again, at last one by one."""
    for one_by_one in (False, False, True):
        if one_by_one and len(keys) > 1000:
            break
        listed = [] if one_by_one else [k for k in keys if not UNLISTABLE.search(k)]
        if listed:
            path = name_file(listed)
            # --metadata: headers and x-amz-meta values come along.
            rclone(["copy", src, dst, "--files-from-raw", path, "--metadata", "--transfers", "16", "--checkers", "16",
                    "--retries", "3", "--stats-one-line", "--stats", "30s"])
            os.unlink(path)
        for k in keys if one_by_one else [k for k in keys if UNLISTABLE.search(k)]:
            rclone(["copyto", f"{src}/{k}", f"{dst}/{k}", "--metadata", "--retries", "3"])
        keys = left(keys)
        if not keys:
            break
    return keys


ROOT = ""  # "<project>/<addon>/"
SUFFIX = ".bin" if KEY else ""


def stored_size(size):
    """The size of an object of this size once rclone crypt has written it."""
    return 32 + size + 16 * ((size + 65535) // 65536) if KEY else size


def plain_size(stored):
    if not KEY:
        return stored
    return stored - 32 - 16 * ((stored - 32 + 65551) // 65552)


def openssl(*args, data):
    return subprocess.run(["openssl", "enc", *args, "-aes-256-cbc", "-pbkdf2", "-iter", "100000", "-md", "sha256", "-pass", "env:BACKUP_ENCRYPTION_KEY"],
                          input=data, capture_output=True, check=True).stdout


def sign(name, digest):
    return hmac.new(KEY.encode(), f"kuso-snapshot-mac:{name}:{digest}".encode(), hashlib.sha256).hexdigest()


class Unreadable(Exception):
    pass


def manifest(s3, name):
    raw = s3.get(BUCKET, f"{ROOT}{name}/{MANIFEST}")
    if raw is None:
        return None
    try:
        return json.loads(raw)
    except ValueError:
        raise Unreadable(f"{name}: damaged manifest")


def load_index(s3, name, man):
    """[key, size, ETag, last modified, folder] of each object of a snapshot."""
    if man.get("keyId", "") != KEY_ID:
        raise Unreadable(f"{name}: written with another backup key ({man.get('keyId') or 'none'})")
    raw = s3.get(BUCKET, f"{ROOT}{name}/{INDEX}")
    if raw is None:
        raise Unreadable(f"{name}: its index is gone")
    try:
        if KEY:
            raw = openssl("-d", data=raw)
        digest = hashlib.sha256(raw).hexdigest()
        if digest != man["index"]["sha256"] or KEY and not hmac.compare_digest(sign(name, digest), man["index"]["mac"]):
            raise Unreadable(f"{name}: its index is not the one it was signed with")
        return [json.loads(line) for line in gzip.decompress(raw).splitlines()]
    except (subprocess.CalledProcessError, OSError, ValueError, KeyError) as e:
        raise Unreadable(f"{name}: damaged index ({type(e).__name__})")


def held(s3, folders):
    """{folder: {stored name: stored size}}"""
    return {f: {k: size for k, size, _, _ in s3.objects(BUCKET, f"{ROOT}{f}/")} for f in folders}


def missing(s3, entries):
    have = held(s3, {e[4] for e in entries})
    return [e[0] for e in entries if have[e[4]].get(e[0] + SUFFIX) != stored_size(e[1])]


def stamp(name):
    return NAME.fullmatch(name)[1]


def series(name):
    """What the snapshot is of: "" for S3_BUCKET, or .bucket-<name>."""
    return NAME.fullmatch(name)[2] or ""


def stamp_time(name):
    return datetime.datetime.strptime(stamp(name), "%Y%m%dT%H%M%SZ").replace(tzinfo=datetime.timezone.utc).timestamp()


def owned(s3):
    """Tells this addon's snapshots from those a deleted addon of the same
    name left, unless an admin adopted them."""
    since, uid = os.environ.get("OWNER_SINCE", ""), os.environ.get("OWNER_UID", "")
    if not since or f'"addonUID":"{uid}"'.encode() in (s3.get(BUCKET, ROOT + ".kuso-owner.json") or b""):
        return lambda name: True
    return lambda name: re.sub("[TZ]", "", stamp(name)) >= since


def snapshot(s3, app, name, bucket, mine):
    """Takes the snapshot `name` of a bucket."""
    if manifest(s3, name) is not None:
        log(f"==> {name} is there from an earlier attempt of this run")
        return
    last = {}
    for other in sorted((n for n in s3.folders(BUCKET, ROOT) if n.startswith(FOLDER) and NAME.fullmatch(n)
                         and series(n) == series(name) and n < name and mine(n)), reverse=True):
        try:
            man = manifest(s3, other)
            if man and "index" in man:
                last = {e[0]: e for e in load_index(s3, other, man)}
                log(f"==> {bucket}: comparing with {other}")
                break
        except Unreadable as e:
            log(f"WARNING: not building on {e}")
    have = held(s3, {e[4] for e in last.values()})

    entries, todo = [], {}
    for key, size, etag, modified in app.objects(bucket):
        if key.endswith("/"):
            continue  # a folder marker of some S3 browser
        if key.startswith(MARK):
            log(f"WARNING: {key} is not backed up: names starting with {MARK} are kuso's")
            continue
        e = last.get(key)
        if e and e[1:4] == [size, etag, modified] and have[e[4]].get(key + SUFFIX) == stored_size(size):
            entries.append(e)
        else:
            todo[key] = [key, size, etag, modified, name]
    del last, have

    s3.ok("PUT", BUCKET, f"{ROOT}{name}/{PARTIAL}")
    got, now = {}, {}

    def left(keys):
        nonlocal got, now
        got = held(s3, [name])[name]
        now = {k: [k, size, etag, modified, name] for k, size, etag, modified in app.objects(bucket) if k in todo}
        return [k for k in keys if k + SUFFIX not in got and k in now]

    if failed := copy(f"app:{bucket}", f"data:{name}", list(todo), left) if todo else []:
        raise RuntimeError(f"{len(failed)} of {len(todo)} objects of bucket {bucket} could not be copied, the first: {failed[0]}")
    fresh = 0
    for key, e in todo.items():
        size = got.get(key + SUFFIX)
        if size is None:
            continue  # deleted while the run was on
        fresh += plain_size(size)
        if now.get(key) != e or size != stored_size(e[1]):
            # Written again while it was copied: the copy is one of the
            # versions, and the next run copies it anew.
            e = [key, plain_size(size), "", "", name]
        entries.append(e)
    entries.sort()
    # Another run's retention may have worked meanwhile.
    if gone := missing(s3, [e for e in entries if e[4] != name]):
        raise RuntimeError(f"{len(gone)} stored objects disappeared while the snapshot was taken, the first: {gone[0]}")

    raw = gzip.compress(b"".join(json.dumps(e, ensure_ascii=True).encode() + b"\n" for e in entries), 6)
    digest = hashlib.sha256(raw).hexdigest()
    index = {"sha256": digest, "objects": len(entries)}
    # bytes: the size of the whole snapshot, which kuso-server compares from
    # one to the next, not of what this run copied.
    man = {"payloadKind": "s3-snapshot", "layout": "incremental", "bytes": sum(e[1] for e in entries), "index": index}
    if KEY:
        index["mac"] = sign(name, digest)
        man.update(cipher="rclone-crypt", keyId=KEY_ID)
    s3.ok("PUT", BUCKET, f"{ROOT}{name}/{INDEX}", body=openssl("-salt", data=raw) if KEY else raw)
    s3.ok("PUT", BUCKET, f"{ROOT}{name}/{MANIFEST}", body=json.dumps(man).encode())
    s3.request("DELETE", BUCKET, f"{ROOT}{name}/{PARTIAL}")
    log(f"==> {bucket}: {len(entries)} objects, {man['bytes'] >> 20} MiB; copied {sum(e[4] == name for e in entries)} of them, {fresh >> 20} MiB")


def retire(s3, name, keep=()):
    """Takes away a snapshot, or what is left of one, but for the stored names
    in keep. Can die anywhere: first it stops being a snapshot, and the mark
    that the rest may go is what goes last."""
    if s3.get(BUCKET, f"{ROOT}{name}/{EXPIRED}") is None:
        s3.ok("PUT", BUCKET, f"{ROOT}{name}/{EXPIRED}")
    for own in (MANIFEST, INDEX, PARTIAL):
        s3.ok("DELETE", BUCKET, f"{ROOT}{name}/{own}")
    drop = [k for k, _, _, _ in s3.objects(BUCKET, f"{ROOT}{name}/") if k not in keep and k != EXPIRED]
    for k in [k for k in drop if UNLISTABLE.search(k)]:
        s3.ok("DELETE", BUCKET, f"{ROOT}{name}/{k}")
    if listed := [k for k in drop if not UNLISTABLE.search(k)]:
        path = name_file(listed)
        rclone(["delete", f"dst:{BUCKET}/{ROOT}{name}", "--files-from-raw", path], check=True)
        os.unlink(path)
    if not keep:
        s3.ok("DELETE", BUCKET, f"{ROOT}{name}/{EXPIRED}")


def drop_dead_runs(s3, mine):
    for name in s3.folders(BUCKET, ROOT):
        if NAME.fullmatch(name) and mine(name) and time.time() - stamp_time(name) > DEAD_AFTER \
                and s3.get(BUCKET, f"{ROOT}{name}/{PARTIAL}") is not None and manifest(s3, name) is None:
            log(f"==> removing the unfinished snapshot {name}")
            retire(s3, name)


def prune(s3, mine):
    days = int(os.environ.get("RETENTION_DAYS") or 0)
    if days <= 0:
        return
    cutoff = time.time() - days * 86400
    log(f"==> pruning snapshots older than {days}d, keeping the newest {KEEP_MIN} of each bucket")
    snaps, leftovers, lines, broken = {}, [], {}, []
    for name in sorted((n for n in s3.folders(BUCKET, ROOT) if NAME.fullmatch(n)), key=stamp, reverse=True):
        try:
            man = manifest(s3, name)
            if man is None:
                if s3.get(BUCKET, f"{ROOT}{name}/{EXPIRED}") is not None:
                    leftovers.append(name)
                    continue
                if s3.get(BUCKET, f"{ROOT}{name}/{PARTIAL}") is not None:
                    continue
                man = {}  # from before manifests
            snaps[name] = man
            if "index" in man and man.get("keyId", "") == KEY_ID:
                load_index(s3, name, man)
            good = True
        except Unreadable as e:
            log(f"WARNING: {e}; it can't be restored")
            snaps[name], good = {"broken": True}, False
        if not good and not mine(name):
            # A deleted addon's: this one's snapshots never build on it, and
            # nobody would ever clear it away.
            del snaps[name]
        elif mine(name):
            lines.setdefault(series(name), []).append(name) if good else broken.append(name)
    expired = [n for n in [n for names in lines.values() for n in names[KEEP_MIN:]] + broken if stamp_time(n) < cutoff]

    # What the snapshots that stay need from each folder. A folder lends only
    # to snapshots of its own key, so one whose index can't be read holds up
    # the others of its key, and a broken one everything, until it expires.
    needed, locked = {}, set()
    for name in snaps.keys() - set(expired):
        man = snaps[name]
        if man.get("broken"):
            log(f"WARNING: nothing is pruned while {name} is kept")
            return
        if "index" not in man:
            continue
        if man.get("keyId", "") != KEY_ID:
            locked.add(man.get("keyId", ""))
            continue
        for e in load_index(s3, name, man):
            needed.setdefault(e[4], set()).add(e[0] + SUFFIX)

    for name in expired + [n for n in leftovers if mine(n)]:
        man = snaps.get(name, {})
        if locked and (name in leftovers or "index" in man and man.get("keyId", "") in locked):
            continue
        keep = needed.get(name, set())
        if name in expired:
            log(f"    {name}: expired" + (f", {len(keep)} of its objects stay for newer snapshots" if keep else ""))
        retire(s3, name, keep)


def backup(taken):
    global ROOT
    e = os.environ
    ROOT = f"{e['PROJECT']}/{e['ADDON']}/"
    s3, app = store(), S3(e["SRC_ENDPOINT"], e["SRC_ACCESS_KEY"], e["SRC_SECRET_KEY"])
    main = e["SRC_BUCKET"]
    mine = owned(s3)
    try:
        drop_dead_runs(s3, mine)
    except CLEANUP_ERRORS as err:
        log(f"WARNING: an unfinished snapshot could not be removed: {err}")
    snapshot(s3, app, FOLDER + taken, main, mine)
    failed = []
    # Buckets an app made besides S3_BUCKET.
    try:
        others = [n for n in app.buckets() if n != main]
    except RuntimeError as err:
        log(f"ERROR: could not list the addon's buckets, only {main} was backed up: {err}")
        others, failed = [], ["(bucket listing)"]
    for bucket in others:
        if not re.fullmatch(r"[a-z0-9][a-z0-9.-]{1,62}", bucket):
            continue
        # One bucket that fails must not cost the others their copy.
        try:
            snapshot(s3, app, f"{FOLDER}{taken}.bucket-{bucket}", bucket, mine)
        except RuntimeError as err:
            log(f"ERROR: backup of bucket {bucket} failed: {err}")
            failed.append(bucket)
    try:
        prune(s3, mine)
    except CLEANUP_ERRORS as err:
        # The snapshots are stored; only old ones stay longer.
        log(f"WARNING: pruning failed: {err}")
    if failed:
        raise RuntimeError(f"bucket backup failed for: {' '.join(failed)}")


def restore(path):
    global ROOT
    ROOT, _, name = path.rpartition("/")
    ROOT += "/"
    e = os.environ
    s3, app = store(), S3(e["TGT_ENDPOINT"], e["TGT_ACCESS_KEY"], e["TGT_SECRET_KEY"])
    bucket = series(name).removeprefix(".bucket-") or e["TGT_BUCKET"]
    try:
        man = manifest(s3, name)
        if not KEY and man.get("cipher"):
            raise RuntimeError("the snapshot is encrypted but the addon's backup key is missing; nothing was touched")
        if KEY and not man.get("cipher"):
            raise RuntimeError("the snapshot is not encrypted, but this addon encrypts its backups; nothing was touched")
        entries = load_index(s3, name, man)
    except Unreadable as err:
        raise RuntimeError(f"{err}; nothing was touched")
    if gone := missing(s3, entries):
        raise RuntimeError(f"{len(gone)} of the snapshot's {len(entries)} objects are missing from the backup bucket or damaged, "
                           f"the first: {gone[0]}. Something other than kuso removed them (a lifecycle rule?). Nothing was touched; try another snapshot")
    status, data = app.request("PUT", bucket)
    if status >= 300 and status != 409:
        raise RuntimeError(f"bucket {bucket}: HTTP {status}: {data.decode(errors='replace')[:300]}")
    log(f"==> copying {len(entries)} objects of {name} into bucket {bucket} (existing objects of the same name are overwritten; others are kept)")
    folders = {}
    for entry in entries:
        folders.setdefault(entry[4], []).append(entry[0])
    want = {entry[0]: entry[1] for entry in entries}
    left = []

    def lacking(keys):
        have = {k: size for k, size, _, _ in app.objects(bucket) if k in want}
        return [k for k in keys if have.get(k) != want[k]]

    for folder, keys in sorted(folders.items()):
        left += copy(f"data:{folder}", f"app:{bucket}", keys, lacking)
    if left:
        raise RuntimeError(f"{len(left)} of {len(entries)} objects were not restored (or an app wrote them meanwhile), the first: {left[0]}; run the restore again")
    log("==> done")


if __name__ == "__main__":
    try:
        {"backup": backup, "restore": restore}[sys.argv[1]](sys.argv[2])
    except (RuntimeError, OSError) as err:
        sys.exit(f"ERROR: {err}")
