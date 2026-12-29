"""Backup and restore of a RabbitMQ broker's definitions.

  python3 rabbitmq.py backup FILE
  python3 rabbitmq.py restore FILE

Definitions are the virtual hosts, users, permissions, policies, queues,
exchanges and bindings. The messages in the queues are NOT in them: a running
broker can only hand messages out by delivering them, which reorders them and
marks them redelivered, and copying its files needs it stopped.

Used by the backup CronJob (chart) and the restore Job (server-go); the two
copies of this file must be identical.
"""

import base64
import http.client
import json
import os
import sys

HOST = os.environ["RABBITMQ_HOST"]
PORT = int(os.environ.get("RABBITMQ_MANAGEMENT_PORT") or 15672)
USER = os.environ["RABBITMQ_USER"]
# A broker's own identity, not something to give to another one.
OWN = {"internal_cluster_id", "cluster_name"}


def request(method, path, body=None):
    conn = http.client.HTTPConnection(HOST, PORT, timeout=600)
    try:
        login = base64.b64encode(f"{USER}:{os.environ['RABBITMQ_PASSWORD']}".encode()).decode()
        conn.request(method, path, json.dumps(body) if body is not None else None,
                     {"Authorization": "Basic " + login, "Content-Type": "application/json"})
        res = conn.getresponse()
        out = res.read()
    finally:
        conn.close()
    if res.status >= 300:
        raise RuntimeError(f"{method} {path}: HTTP {res.status}: {out.decode(errors='replace')[:1000]}")
    return json.loads(out) if out else None


def backup(path):
    defs = request("GET", "/api/definitions")
    with open(path, "w") as f:
        json.dump(defs, f)
    print(f"==> saved the definitions of {len(defs['queues'])} queues, {len(defs['exchanges'])} exchanges, {len(defs['users'])} users", flush=True)
    waiting = request("GET", "/api/overview").get("queue_totals", {}).get("messages", 0)
    if waiting:
        print(f"WARNING: about {waiting} messages are in the queues; a RabbitMQ backup does not hold messages", flush=True)


def index(defs):
    out = {}
    for kind, keys in (("queues", ("vhost", "name")), ("exchanges", ("vhost", "name")), ("bindings", ("vhost", "source", "destination_type", "destination", "routing_key"))):
        for d in defs.get(kind, []):
            out[(kind[:-1], *(d[k] for k in keys), json.dumps(d["arguments"], sort_keys=True) if kind == "bindings" else "")] = d
    return out


def restore(path):
    with open(path) as f:
        defs = json.load(f)
    # The addon's own login stays as it is: its password may have been
    # rotated since the backup.
    defs["users"] = [u for u in defs["users"] if u["name"] != USER]
    defs["global_parameters"] = [p for p in defs.get("global_parameters", []) if p["name"] not in OWN]
    if os.environ.get("RESTORE_STRIP_OWNERSHIP") == "1":
        print("==> restoring into another addon: the source's users and permissions stay behind", flush=True)
        defs["users"] = []
        for kind in ("permissions", "topic_permissions"):
            defs[kind] = [p for p in defs.get(kind, []) if p["user"] == USER]
    # An import leaves a queue or exchange that is already there as it is,
    # even one with other properties. Say so before changing anything.
    want = index(defs)
    have = index(request("GET", "/api/definitions"))
    clash = [f"{k[0]} {k[2]!r} in vhost {k[1]!r}" for k, d in want.items() if k in have and k[0] != "binding" and have[k] != d]
    if clash:
        raise RuntimeError(f"already there with other properties: {', '.join(clash[:20])}. Delete them (with the messages in them), or restore into an empty addon with --into. Nothing was touched")
    request("POST", "/api/definitions", defs)
    missing = want.keys() - index(request("GET", "/api/definitions")).keys()
    if missing:
        raise RuntimeError(f"not there after the import: {', '.join(' '.join(map(str, k[:3])) for k in sorted(missing)[:20])}")
    print(f"==> restored {len(defs['queues'])} queues, {len(defs['exchanges'])} exchanges, {len(defs['bindings'])} bindings, {len(defs['users'])} users; no messages", flush=True)


if __name__ == "__main__":
    try:
        {"backup": backup, "restore": restore}[sys.argv[1]](sys.argv[2])
    except (RuntimeError, OSError) as e:
        sys.exit(f"ERROR: {e}")
