"""Backup and restore of a NATS server's JetStream streams.

  python3 nats.py backup DIR
  python3 nats.py restore DIR

Uses the server's own snapshot and restore API, the one `nats stream backup`
speaks: a stream comes with its messages, sequences, configuration and
consumers. Key-value and object buckets are streams. A stream kept in memory
has no snapshot, and core NATS keeps nothing.

Used by the backup CronJob (chart) and the restore Job (server-go); the two
copies of this file must be identical.
"""

import json
import os
import secrets
import socket
import sys

CHUNK = 128 * 1024
WINDOW = 32  # chunks sent to a restore ahead of the server's replies


class Nats:
    def __init__(self):
        self.sock = socket.create_connection((os.environ["NATS_HOST"], int(os.environ.get("NATS_PORT") or 4222)), timeout=120)
        self.r = self.sock.makefile("rb", 1 << 20)
        self.info = json.loads(self.r.readline().split(b" ", 1)[1])
        self.sock.sendall(b"CONNECT " + json.dumps({
            "auth_token": os.environ["NATS_TOKEN"], "verbose": False, "pedantic": False, "headers": True,
            "no_responders": True, "lang": "python", "version": "kuso", "protocol": 1}).encode() + b"\r\nPING\r\n")
        self.sid = 0
        self.early = []  # messages that overtook the reply api() waited for
        while True:
            line = self.r.readline()
            if line.startswith(b"-ERR") or not line:
                raise RuntimeError(f"{os.environ['NATS_HOST']} refused the connection: {line.decode().strip()}")
            if line.startswith(b"PONG"):
                return

    def subscribe(self):
        self.sid += 1
        inbox = "_INBOX." + secrets.token_hex(12)
        self.sock.sendall(f"SUB {inbox} {self.sid}\r\n".encode())
        return inbox

    def publish(self, subject, data=b"", reply=""):
        self.sock.sendall(f"PUB {subject} {reply + ' ' if reply else ''}{len(data)}\r\n".encode() + data + b"\r\n")

    def next(self):
        """The next message: (reply subject, headers, body)."""
        return (self.early.pop(0) if self.early else self.read())[1:]

    def read(self):
        """The next message off the wire: (subscription, reply subject, headers, body)."""
        while True:
            line = self.r.readline()
            if not line:
                raise RuntimeError("the server closed the connection")
            op, *args = line.split()
            if op == b"PING":
                self.sock.sendall(b"PONG\r\n")
            elif op == b"-ERR":
                raise RuntimeError(line.decode().strip())
            elif op in (b"MSG", b"HMSG"):
                total = int(args[-1])
                head = int(args[-2]) if op == b"HMSG" else 0
                reply = args[2].decode() if len(args) == (5 if op == b"HMSG" else 4) else ""
                data = self.r.read(total + 2)[:-2]
                if len(data) != total:
                    raise RuntimeError("the server closed the connection")
                return int(args[1]), reply, data[:head].decode(), data[head:]

    def api(self, subject, body=None):
        inbox = self.subscribe()
        self.publish("$JS.API." + subject, json.dumps(body).encode() if body is not None else b"", inbox)
        # A snapshot's first chunks can arrive before the reply to its request.
        while (msg := self.read())[0] != self.sid:
            self.early.append(msg)
        _, _, head, data = msg
        self.sock.sendall(f"UNSUB {self.sid}\r\n".encode())
        if head.startswith("NATS/1.0 503"):
            raise RuntimeError("JetStream does not answer")
        return json.loads(data)


def check(res):
    if res.get("error"):
        raise RuntimeError(res["error"].get("description") or str(res["error"]))
    return res


def streams(nc):
    out = []
    while True:
        page = check(nc.api("STREAM.LIST", {"offset": len(out)}))
        out += page.get("streams") or []
        if not page.get("streams") or len(out) >= page["total"]:
            if page.get("missing"):
                raise RuntimeError(f"no answer for the streams {page['missing']}")
            return out


def snapshot(nc, name, path):
    inbox = nc.subscribe()
    sid = nc.sid
    # jsck: the server checks every message's checksum first.
    meta = check(nc.api(f"STREAM.SNAPSHOT.{name}", {"deliver_subject": inbox, "chunk_size": CHUNK, "jsck": True}))
    with open(path, "wb") as f:
        while True:
            reply, head, data = nc.next()
            if not data:
                # 204 ends a complete snapshot, 408 and 500 a broken one.
                if head and not head.startswith("NATS/1.0 204"):
                    raise RuntimeError(head.split("\r\n")[0])
                break
            f.write(data)
            if reply:
                nc.publish(reply)
    nc.sock.sendall(f"UNSUB {sid}\r\n".encode())
    whole_frames(path)
    return {"config": meta["config"], "state": meta["state"]}


def whole_frames(path):
    """An S2 stream cut short usually ends inside a frame."""
    left = os.path.getsize(path)
    with open(path, "rb") as f:
        while left:
            head = f.read(4)
            size = int.from_bytes(head[1:], "little")
            left -= 4 + size
            if len(head) < 4 or left < 0:
                raise RuntimeError("the snapshot is cut short")
            f.seek(size, 1)


def backup(root):
    os.makedirs(root, exist_ok=True)
    nc = Nats()
    saved = []
    for s in sorted(streams(nc), key=lambda s: s["config"]["name"]):
        name = s["config"]["name"]
        if s["config"].get("storage") == "memory":
            print(f"WARNING: stream {name} is kept in memory, which the server can't snapshot: only its configuration is saved", flush=True)
            saved.append({"config": s["config"]})
            continue
        try:
            entry = snapshot(nc, name, os.path.join(root, f"{len(saved)}.s2"))
        except RuntimeError as e:
            raise RuntimeError(f"stream {name}: {e}")
        entry["file"] = f"{len(saved)}.s2"
        saved.append(entry)
        print(f"==> {name}: {entry['state']['messages']} messages, {entry['state'].get('consumer_count', 0)} consumers", flush=True)
    with open(os.path.join(root, "streams.json"), "w") as f:
        json.dump(saved, f)
    print(f"==> backed up {len(saved)} streams", flush=True)


def send(nc, entry, path):
    """Restores one stream and returns the server's description of it."""
    name = entry["config"]["name"]
    subject = check(nc.api(f"STREAM.RESTORE.{name}", {"config": entry["config"], "state": entry["state"]}))["deliver_subject"]
    inbox = nc.subscribe()
    waiting = 0

    def answer():
        _, _, data = nc.next()
        if data.startswith(b"-ERR"):
            raise RuntimeError(data.decode())
        if data:
            check(json.loads(data))
        return data

    with open(path, "rb") as f:
        while chunk := f.read(CHUNK):
            nc.publish(subject, chunk, inbox)
            waiting += 1
            while waiting >= WINDOW:
                answer()
                waiting -= 1
    while waiting:
        answer()
        waiting -= 1
    nc.publish(subject, b"", inbox)
    return check(json.loads(answer()))


def restore(root):
    with open(os.path.join(root, "streams.json")) as f:
        saved = json.load(f)
    nc = Nats()
    have = {s["config"]["name"] for s in streams(nc)}
    for i, entry in enumerate(saved):
        name = entry["config"]["name"]
        try:
            if "file" not in entry:
                if name not in have:
                    check(nc.api(f"STREAM.CREATE.{name}", entry["config"]))
                    print(f"==> {name}: made again, empty (it is kept in memory)", flush=True)
                continue
            if name in have:
                check(nc.api(f"STREAM.DELETE.{name}"))
            got = send(nc, entry, os.path.join(root, entry["file"]))["state"]
        except RuntimeError as e:
            raise RuntimeError(f"stream {name}: {e}\n==> {i} of {len(saved)} streams are restored; run the restore again")
        # Limits by age may already have dropped old messages.
        print(f"==> {name}: {got['messages']} messages (the backup has {entry['state']['messages']})", flush=True)
        if got["last_seq"] != entry["state"]["last_seq"]:
            raise RuntimeError(f"stream {name} ends at message {got['last_seq']}, the backup at {entry['state']['last_seq']}; run the restore again")
    print(f"==> restored {len(saved)} streams", flush=True)


if __name__ == "__main__":
    try:
        {"backup": backup, "restore": restore}[sys.argv[1]](sys.argv[2])
    except (RuntimeError, OSError) as e:
        sys.exit(f"ERROR: {e}")
