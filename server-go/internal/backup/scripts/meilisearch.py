"""Backup and restore of a Meilisearch server.

  python3 meilisearch.py backup FILE    (needs the addon's volume at DATA_DIR)
  python3 meilisearch.py restore FILE

A backup is Meilisearch's own dump, which holds every index as of one point in
its task queue. The server writes it to its volume and offers no download, so
the backup pod mounts that volume, takes the file and removes it.

A dump can only be loaded by a server that starts empty. The restore reads it
instead and goes through the API: each index is built under another name and
swapped in once it is complete, so searches never see half of one.

Used by the backup CronJob (chart) and the restore Job (server-go); the two
copies of this file must be identical.
"""

import http.client
import json
import os
import re
import secrets
import shutil
import sys
import tarfile
import time

HOST = os.environ["MEILI_HOST"]
PORT = int(os.environ.get("MEILI_PORT") or 7700)
BATCH = 32 << 20  # bytes of documents per request; the server's limit is 100 MB
DUMP_NAME = r"\d{8}-\d{9}"


def request(method, path, body=None, kind="application/json"):
    conn = http.client.HTTPConnection(HOST, PORT, timeout=600)
    try:
        data = body if body is None or isinstance(body, bytes) else json.dumps(body).encode()
        conn.request(method, path, data, {"Authorization": "Bearer " + os.environ["MEILI_MASTER_KEY"], "Content-Type": kind})
        res = conn.getresponse()
        out = res.read()
    finally:
        conn.close()
    if res.status >= 300:
        try:
            message = json.loads(out)["message"]
        except (ValueError, KeyError, TypeError):
            message = out.decode(errors="replace")[:500]
        raise RuntimeError(f"{method} {path}: HTTP {res.status}: {message}")
    return json.loads(out) if out else None


def done(uid):
    """Waits for a task and returns it."""
    pause = 0.1
    while True:
        task = request("GET", f"/tasks/{uid}")
        if task["status"] == "succeeded":
            return task
        if task["status"] in ("failed", "canceled"):
            raise RuntimeError((task.get("error") or {}).get("message") or f"task {uid} was {task['status']}")
        time.sleep(pause)
        pause = min(pause * 1.5, 5)


def drop_leftovers(dumps):
    """Removes dumps an earlier, killed attempt asked for."""
    for name in os.listdir(dumps):
        m = re.fullmatch(r"\.kuso-backup-(\d+)", name)
        if not m:
            continue
        try:
            dump = (request("GET", f"/tasks/{m[1]}").get("details") or {}).get("dumpUid") or ""
        except RuntimeError:
            dump = ""
        if re.fullmatch(DUMP_NAME, dump):
            remove(os.path.join(dumps, dump + ".dump"))
        remove(os.path.join(dumps, name))


def remove(path):
    if os.path.lexists(path):
        os.unlink(path)


def backup(out):
    dumps = os.path.join(os.environ.get("DATA_DIR") or "/data", "dumps")
    os.makedirs(dumps, exist_ok=True)
    drop_leftovers(dumps)
    size = request("GET", "/stats")["databaseSize"]
    free = shutil.disk_usage(dumps).free
    if free < size:
        # A volume the dump fills up takes the index down with it.
        raise RuntimeError(f"the addon's volume has {free >> 20} MiB free and its indexes take {size >> 20} MiB; "
                           "the dump is written there first, so give the addon more storage")
    task = request("POST", "/dumps")["taskUid"]
    mark = os.path.join(dumps, f".kuso-backup-{task}")
    open(mark, "w").close()
    name = done(task)["details"]["dumpUid"]
    if not re.fullmatch(DUMP_NAME, name):
        raise RuntimeError(f"unexpected dump name {name!r}")
    path = os.path.join(dumps, name + ".dump")
    try:
        shutil.copyfile(path, out)
    finally:
        remove(path)
        remove(mark)
    print(f"==> dumped {len(request('GET', '/stats')['indexes'])} indexes", flush=True)


def lines(tar, name):
    try:
        f = tar.extractfile(name)
    except KeyError:
        return
    for line in f:
        if line.strip():
            yield line


def load_index(tar, folder, meta, temp):
    done(request("POST", "/indexes", {"uid": temp, "primaryKey": meta["primaryKey"]})["taskUid"])
    settings = json.load(tar.extractfile(folder + "/settings.json"))
    # What a setting's own experimental feature must be on for; the empty
    # value is the default either way.
    settings = {k: v for k, v in settings.items() if v not in (None, [], {}) and (k != "chat" or chat_enabled())}
    done(request("PATCH", f"/indexes/{temp}/settings", settings)["taskUid"])
    total, batch, size, tasks = 0, [], 0, []

    def flush():
        nonlocal batch, size
        if batch:
            tasks.append(request("POST", f"/indexes/{temp}/documents", b"".join(batch), "application/x-ndjson")["taskUid"])
            batch, size = [], 0

    for line in lines(tar, folder + "/documents.jsonl"):
        if size and size + len(line) > BATCH:
            flush()
        batch.append(line if line.endswith(b"\n") else line + b"\n")
        size += len(line)
        total += 1
    flush()
    for task in tasks:
        done(task)
    got = request("GET", f"/indexes/{temp}/stats")["numberOfDocuments"]
    if got != total:
        raise RuntimeError(f"{got} of {total} documents were indexed")
    return total


def chat_enabled():
    return bool(request("GET", "/experimental-features").get("chatCompletions"))


def swap_in(uid, temp):
    try:
        request("GET", f"/indexes/{uid}")
    except RuntimeError:
        done(request("POST", "/indexes", {"uid": uid})["taskUid"])
    done(request("POST", "/swap-indexes", [{"indexes": [uid, temp]}])["taskUid"])


def restore_keys(tar):
    have = {k["uid"]: k for k in request("GET", "/keys?limit=1000")["results"]}
    # Every server makes the "Default ..." keys itself, each under its own uid.
    defaults = {k["name"]: uid for uid, k in have.items() if (k["name"] or "").startswith("Default ")}
    count = 0
    for line in lines(tar, "keys.jsonl"):
        key = json.loads(line)
        if key["uid"] in have:
            continue
        # The backup's default keys come back too: apps hold their values.
        request("POST", "/keys", {
            "uid": key["uid"], "name": key.get("name"), "description": key.get("description"),
            "actions": key["actions"], "indexes": key["indexes"], "expiresAt": key.get("expires_at")})
        count += 1
        if key.get("name") in defaults:
            print(f"==> {key['name']}: the backup's is back next to this server's own", flush=True)
    print(f"==> restored {count} API keys", flush=True)


def restore(path):
    # tarfile's names come with or without a leading "./".
    with tarfile.open(path, "r:gz") as packed, tarfile.open(path + ".plain", "w") as plain:
        for m in packed:
            m.name = m.name.removeprefix("./")
            plain.addfile(m, packed.extractfile(m) if m.isfile() else None)
    os.unlink(path)
    with tarfile.open(path + ".plain", "r:") as tar:
        names = tar.getnames()
        version = json.load(tar.extractfile("metadata.json"))
        if version.get("dumpVersion") != "V6":
            raise RuntimeError(f"a {version.get('dumpVersion')} dump; this restore reads V6, which Meilisearch writes since 1.0. Nothing was touched")
        folders = sorted(n.rsplit("/", 1)[0] for n in names if re.fullmatch(r"indexes/[^/]+/metadata\.json", n))
        try:
            features = json.load(tar.extractfile("experimental-features.json"))
        except KeyError:
            features = {}
        known = request("GET", "/experimental-features")
        wanted = {k: True for k, v in features.items() if v is True and known.get(k) is False}
        if wanted:
            request("PATCH", "/experimental-features", wanted)
        for folder in folders:
            meta = json.load(tar.extractfile(folder + "/metadata.json"))
            temp = "kuso-restore-" + secrets.token_hex(6)
            try:
                total = load_index(tar, folder, meta, temp)
                swap_in(meta["uid"], temp)
            except RuntimeError as e:
                raise RuntimeError(f"index {meta['uid']}: {e}. It was left as it was; indexes named before it are restored")
            finally:
                try:
                    done(request("DELETE", f"/indexes/{temp}")["taskUid"])
                except RuntimeError:
                    pass
            print(f"==> {meta['uid']}: {total} documents", flush=True)
        if os.environ.get("RESTORE_STRIP_OWNERSHIP") == "1":
            print("==> restoring into another addon: the source's API keys stay behind", flush=True)
        else:
            restore_keys(tar)
    print(f"==> restored {len(folders)} indexes", flush=True)


if __name__ == "__main__":
    try:
        {"backup": backup, "restore": restore}[sys.argv[1]](sys.argv[2])
    except (RuntimeError, OSError, tarfile.TarError) as e:
        sys.exit(f"ERROR: {e}")
