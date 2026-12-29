"""Backup and restore of a Redpanda broker's topics.

  python3 redpanda.py backup DIR
  python3 redpanda.py restore DIR

Redpanda's own copies need tiered storage, an enterprise licence and object
storage set up on the broker, so this speaks the Kafka protocol. The backup
reads every partition up to the end it had when the run began and stores the
record batches as they are on the wire, compressed or not: keys, headers and
timestamps stay. Records of aborted transactions are left out. Topic settings,
consumer group positions and the schema registry come along.

A restored partition starts at offset 0, so a partition whose first records had
already expired has other offsets than before. Consumer groups are moved to
the same record.

Used by the backup CronJob (chart) and the restore Job (server-go); the two
copies of this file must be identical.
"""

import http.client
import json
import os
import socket
import struct
import sys
import time
import urllib.parse

BROKER = os.environ["KAFKA_HOST"]
SCHEMA_REGISTRY = os.environ.get("REDPANDA_SCHEMA_REGISTRY_URL") or f"http://{BROKER}:8081"
PRODUCE, FETCH, LIST_OFFSETS, METADATA, OFFSET_COMMIT, OFFSET_FETCH, FIND_COORDINATOR = 0, 1, 2, 3, 8, 9, 10
LIST_GROUPS, CREATE_TOPICS, DELETE_TOPICS, DESCRIBE_CONFIGS, ALTER_CONFIGS = 16, 19, 20, 32, 44
NONE, UNKNOWN_TOPIC, TOPIC_EXISTS = 0, 3, 36
LOADING = (5, 6, 14, 15, 16)  # leader or coordinator not ready yet
IN_FLIGHT = 64
BATCH_HEADER = 61
# With LogAppendTime the broker would stamp restored records with today.
STAMPS = "message.timestamp.type"


class Broker:
    """A connection to the one broker an addon has."""

    def __init__(self):
        self.sock = socket.create_connection((BROKER, int(os.environ.get("KAFKA_PORT") or 9092)), timeout=120)
        self.sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        self.r = self.sock.makefile("rb", 1 << 20)

    def send(self, api, version, body):
        head = struct.pack(">hhih", api, version, 0, 4) + b"kuso"
        self.sock.sendall(struct.pack(">i", len(head) + len(body)) + head + body)

    def receive(self):
        size = self.r.read(4)
        data = self.r.read(struct.unpack(">i", size)[0]) if len(size) == 4 else b""
        if len(data) < 4:
            raise RuntimeError("the broker closed the connection")
        return Reader(data, 4)

    def call(self, api, version, body):
        self.send(api, version, body)
        return self.receive()


class Reader:
    def __init__(self, data, pos=0):
        self.data, self.pos = data, pos

    def num(self, fmt):
        v = struct.unpack_from(">" + fmt, self.data, self.pos)[0]
        self.pos += struct.calcsize(fmt)
        return v

    def raw(self, n):
        self.pos += n
        return self.data[self.pos - n:self.pos]

    def str(self):
        n = self.num("h")
        return None if n < 0 else self.raw(n).decode()

    def bytes(self):
        n = self.num("i")
        return b"" if n < 0 else self.raw(n)

    def list(self, item):
        return [item() for _ in range(max(self.num("i"), 0))]


def st(s):
    if s is None:
        return struct.pack(">h", -1)
    b = s.encode()
    return struct.pack(">h", len(b)) + b


def arr(items):
    items = list(items)
    return struct.pack(">i", len(items)) + b"".join(items)


def i32(n):
    return struct.pack(">i", n)


def i64(n):
    return struct.pack(">q", n)


def metadata(b):
    """{topic: [partition ids]}; internal topics are left out."""
    r = b.call(METADATA, 1, i32(-1))
    r.list(lambda: (r.num("i"), r.str(), r.num("i"), r.str()))
    r.num("i")
    topics = r.list(lambda: (r.num("h"), r.str(), r.num("b"), r.list(
        lambda: (r.num("h"), r.num("i"), r.num("i"), r.list(lambda: r.num("i")), r.list(lambda: r.num("i"))))))
    return {name: sorted(p[1] for p in parts) for err, name, internal, parts in topics if err == NONE and not internal}


def own_topics(b):
    # Topics the broker keeps for itself.
    return {t: p for t, p in metadata(b).items() if not t.startswith(("__", "_redpanda")) and t not in ("_schemas", "wasm_binaries")}


def offsets(b, topics, when):
    """{(topic, partition): offset}; when is -2 for the start, -1 for the end."""
    out = {}
    want = set((t, p) for t, parts in topics.items() for p in parts)
    for attempt in range(60):
        ask = {}
        for t, p in sorted(want - out.keys()):
            ask.setdefault(t, []).append(p)
        if not ask:
            return out
        # Isolation level 1: the end is that of the last finished transaction.
        r = b.call(LIST_OFFSETS, 2, struct.pack(">ib", -1, 1) + arr(st(t) + arr(i32(p) + i64(when) for p in ps) for t, ps in ask.items()))
        r.num("i")
        for t, parts in r.list(lambda: (r.str(), r.list(lambda: (r.num("i"), r.num("h"), r.num("q"), r.num("q"))))):
            for p, err, _, offset in parts:
                if err == NONE:
                    out[t, p] = offset
                elif err not in LOADING + (UNKNOWN_TOPIC,):
                    raise RuntimeError(f"offsets of {t}/{p}: Kafka error {err}")
        if len(out) < len(want):
            time.sleep(1)
    raise RuntimeError(f"no leader for {sorted(want - out.keys())[:5]}")


def topic_configs(b, topics):
    """The settings made on each topic, without the defaults."""
    if not topics:
        return {}
    r = b.call(DESCRIBE_CONFIGS, 1, arr(struct.pack(">b", 2) + st(t) + i32(-1) for t in topics) + b"\0")
    r.num("i")
    out = {}
    for err, msg, _, name, entries in r.list(lambda: (r.num("h"), r.str(), r.num("b"), r.str(), r.list(
            lambda: (r.str(), r.str(), r.num("b"), r.num("b"), r.num("b"), r.list(lambda: (r.str(), r.str(), r.num("b"))))))):
        if err:
            raise RuntimeError(f"settings of {name}: {msg or err}")
        out[name] = {k: v for k, v, read_only, source, _, _ in entries if source == 1 and not read_only and v is not None}
    return out


def group_offsets(b):
    """{group: {(topic, partition): offset}}."""
    r = b.call(LIST_GROUPS, 0, b"")
    if err := r.num("h"):
        raise RuntimeError(f"list consumer groups: Kafka error {err}")
    out = {}
    for group, _ in r.list(lambda: (r.str(), r.str())):
        for attempt in range(60):
            r = b.call(OFFSET_FETCH, 2, st(group) + i32(-1))
            topics = r.list(lambda: (r.str(), r.list(lambda: (r.num("i"), r.num("q"), r.str(), r.num("h")))))
            err = r.num("h")
            if err not in LOADING:
                break
            time.sleep(1)
        if err:
            raise RuntimeError(f"offsets of group {group}: Kafka error {err}")
        got = {(t, p): offset for t, parts in topics for p, offset, _, e in parts if e == NONE and offset >= 0}
        if got:
            out[group] = got
    return out


# CRC-32C, enough of it to correct a checksum after changing a few bytes.
POLY = 0x82F63B78


def crc_byte(crc):
    for _ in range(8):
        crc = crc >> 1 ^ (POLY if crc & 1 else 0)
    return crc


TABLE = [crc_byte(n) for n in range(256)]


def mul(a, b):
    """a * b modulo the polynomial, bits reflected."""
    out = 0
    while a:
        if a & 0x80000000:
            out ^= b
        b = b >> 1 ^ (POLY if b & 1 else 0)
        a = a << 1 & 0xFFFFFFFF
    return out


POWERS = [0x00800000]  # x^8, then its squares
for _ in range(31):
    POWERS.append(mul(POWERS[-1], POWERS[-1]))


def crc_of_change(old, new, after):
    """What changing old to new does to a CRC when `after` bytes follow."""
    crc = 0
    for x, y in zip(old, new):
        crc = crc >> 8 ^ TABLE[(crc ^ x ^ y) & 0xFF]
    i = 0
    while after:
        if after & 1:
            crc = mul(crc, POWERS[i])
        after >>= 1
        i += 1
    return crc


def plain_batch(batch):
    """The batch without its producer and transaction, which are gone."""
    batch = bytearray(batch)
    old = bytes(batch[21:57])
    struct.pack_into(">h", batch, 21, struct.unpack_from(">h", batch, 21)[0] & ~0x10)
    struct.pack_into(">qhi", batch, 43, -1, -1, -1)
    crc = struct.unpack_from(">I", batch, 17)[0] ^ crc_of_change(old, batch[21:57], len(batch) - 57)
    struct.pack_into(">I", batch, 17, crc)
    struct.pack_into(">qii", batch, 0, 0, len(batch) - 12, -1)
    return bytes(batch)


def varint(data, pos):
    shift = out = 0
    while True:
        byte = data[pos]
        pos += 1
        out |= (byte & 0x7F) << shift
        shift += 7
        if byte < 0x80:
            return out >> 1 ^ -(out & 1), pos


def is_abort(batch):
    """Whether a control batch ends a transaction by aborting it."""
    _, pos = varint(batch, BATCH_HEADER)
    _, pos = varint(batch, pos + 1)
    _, pos = varint(batch, pos)
    _, pos = varint(batch, pos)
    return struct.unpack_from(">h", batch, pos + 2)[0] == 0


def read_partition(b, topic, part, start, end, out, marks):
    """Writes the partition's batches to out. Returns the number of offsets
    they take and where each offset in marks ends up."""
    at, size, moved, budget = start, 0, {}, 8 << 20
    marks = sorted(marks)
    while at < end:
        r = b.call(FETCH, 4, struct.pack(">iiiib", -1, 1000, 1, budget, 1) + arr([st(topic) + arr([i32(part) + i64(at) + i32(budget)])]))
        r.num("i")
        _, parts = r.list(lambda: (r.str(), r.list(lambda: (
            r.num("i"), r.num("h"), r.num("q"), r.num("q"), r.list(lambda: (r.num("q"), r.num("q"))), r.bytes()))))[0]
        _, err, _, _, aborted, data = parts[0]
        if err in LOADING:
            time.sleep(1)
            continue
        if err:
            raise RuntimeError(f"read {topic}/{part} at {at}: Kafka error {err}" + (
                "; retention dropped records while the backup ran, run it again" if err == 1 else ""))
        before, pos, dropping = at, 0, set()
        aborted = sorted(aborted, key=lambda a: a[1])
        while pos + BATCH_HEADER <= len(data):
            base, length = struct.unpack_from(">qi", data, pos)
            batch = data[pos:pos + 12 + length]
            if len(batch) < 12 + length:
                break
            pos += len(batch)
            if batch[16] != 2:
                raise RuntimeError(f"{topic}/{part} holds records in message format {batch[16]}")
            attrs, last = struct.unpack_from(">hi", batch, 21)
            producer = struct.unpack_from(">q", batch, 43)[0]
            if base + last < at:
                continue
            if base >= end:
                at = end
                break
            at = base + last + 1
            while aborted and aborted[0][1] <= base:
                dropping.add(aborted.pop(0)[0])
            if attrs & 0x20:
                if is_abort(batch):
                    dropping.discard(producer)
                continue
            if attrs & 0x10 and producer in dropping:
                continue
            while marks and marks[0] <= base + last:
                mark = marks.pop(0)
                moved[mark] = size + max(mark - base, 0)
            out.write(plain_batch(batch))
            size += last + 1
        if at == before:
            if pos or not data:
                # Nothing but dropped offsets up to the end.
                if not data:
                    at = end
                continue
            budget *= 4  # a batch larger than the last answer could hold
            if budget > 1 << 30:
                raise RuntimeError(f"{topic}/{part} has a record batch of over 1 GiB at offset {at}")
    for mark in marks:
        moved[mark] = size
    return size, moved


def backup(root):
    os.makedirs(root, exist_ok=True)
    b = Broker()
    groups = group_offsets(b)  # before the ends, so none points past one
    topics = own_topics(b)
    starts, ends = offsets(b, topics, -2), offsets(b, topics, -1)
    configs = topic_configs(b, topics)
    saved, moved = [], {}
    for n, (topic, parts) in enumerate(sorted(topics.items())):
        entry = {"name": topic, "configs": configs.get(topic, {}), "partitions": []}
        for p in parts:
            if p != len(entry["partitions"]):
                raise RuntimeError(f"{topic} is missing partition {len(entry['partitions'])}")
            marks = {o[topic, p] for o in groups.values() if (topic, p) in o}
            name = f"{n}-{p}.batches"
            with open(os.path.join(root, name), "wb") as f:
                size, where = read_partition(b, topic, p, starts[topic, p], ends[topic, p], f, marks)
            entry["partitions"].append({"file": name, "offsets": size})
            for group, o in groups.items():
                if (topic, p) in o:
                    moved.setdefault(group, []).append([topic, p, where[o[topic, p]]])
        saved.append(entry)
        print(f"==> {topic}: {len(parts)} partitions, {sum(p['offsets'] for p in entry['partitions'])} offsets", flush=True)
    schemas = read_schemas()
    with open(os.path.join(root, "topics.json"), "w") as f:
        json.dump({"topics": saved, "groups": moved, "schemas": schemas}, f)
    print(f"==> backed up {len(saved)} topics, {len(moved)} consumer groups, {len(schemas['versions'])} schemas", flush=True)


def registry(method, path, body=None):
    url = urllib.parse.urlsplit(SCHEMA_REGISTRY)
    conn = http.client.HTTPConnection(url.hostname, url.port or 8081, timeout=60)
    try:
        conn.request(method, path, json.dumps(body) if body is not None else None, {"Content-Type": "application/vnd.schemaregistry.v1+json"})
        res = conn.getresponse()
        data = res.read()
    finally:
        conn.close()
    if res.status >= 300:
        raise RuntimeError(f"schema registry {method} {path}: HTTP {res.status}: {data.decode(errors='replace')[:500]}")
    return json.loads(data) if data else None


def subject_path(subject):
    return "/subjects/" + urllib.parse.quote(subject, safe="")


def read_schemas():
    out = {"compatibility": registry("GET", "/config").get("compatibilityLevel"), "subjects": {}, "versions": []}
    for subject in registry("GET", "/subjects"):
        for version in registry("GET", subject_path(subject) + "/versions"):
            out["versions"].append(registry("GET", f"{subject_path(subject)}/versions/{version}"))
        try:
            out["subjects"][subject] = registry("GET", "/config/" + urllib.parse.quote(subject, safe="")).get("compatibilityLevel")
        except RuntimeError:
            pass  # the subject has no level of its own
    out["versions"].sort(key=lambda s: (s["id"], s["subject"], s["version"]))
    return out


def recreate(b, topic):
    """An empty topic with the backup's partitions and settings."""
    for attempt in range(30):
        if topic["name"] in metadata(b):
            r = b.call(DELETE_TOPICS, 1, arr([st(topic["name"])]) + i32(60000))
            r.num("i")
            r.list(lambda: (r.str(), r.num("h")))
            for _ in range(60):
                if topic["name"] not in metadata(b):
                    break
                time.sleep(0.5)
        r = b.call(CREATE_TOPICS, 1, arr([st(topic["name"]) + struct.pack(">ih", len(topic["partitions"]), 1) + arr([])
                                          + arr(st(k) + st(v) for k, v in sorted(topic["configs"].items()) if k != STAMPS)]) + i32(60000) + b"\0")
        _, err, message = r.list(lambda: (r.str(), r.num("h"), r.str()))[0]
        if err == NONE:
            return
        if err != TOPIC_EXISTS and err not in LOADING:
            raise RuntimeError(f"could not create it: {message or f'Kafka error {err}'}")
        time.sleep(1)
    raise RuntimeError("it keeps coming back while it is replaced; stop the apps that write to it")


def set_config(b, topic, key, value):
    r = b.call(ALTER_CONFIGS, 0, arr([struct.pack(">b", 2) + st(topic) + arr([st(key) + b"\0" + st(value)])]) + b"\0")
    r.num("i")
    for err, message, _, _ in r.list(lambda: (r.num("h"), r.str(), r.num("b"), r.str())):
        if err:
            raise RuntimeError(f"setting {key}: {message or f'Kafka error {err}'}")


def batches(path):
    with open(path, "rb") as f:
        while head := f.read(12):
            size = struct.unpack(">i", head[8:])[0]
            body = f.read(size)
            if len(body) != size:
                raise RuntimeError("the backup is cut short")
            yield head + body


def write_partition(b, topic, part, path, want):
    at, waiting = 0, []

    def answer():
        r = b.receive()
        _, parts = r.list(lambda: (r.str(), r.list(lambda: (r.num("i"), r.num("h"), r.num("q"), r.num("q")))))[0]
        _, err, base, _ = parts[0]
        first, last, count = waiting.pop(0)
        # For a batch compaction took records from, some versions answer with
        # its last offset less the number of records.
        if err or base not in (first, last - count + 1):
            raise RuntimeError(f"partition {part}: " + (f"Kafka error {err}" if err else
                               f"a record went to offset {base} instead of {first}; stop the apps that write to it"))

    for batch in batches(path):
        # One batch per request is all the protocol takes.
        b.send(PRODUCE, 3, st(None) + struct.pack(">hi", -1, 60000) + arr([st(topic) + arr([i32(part) + struct.pack(">i", len(batch)) + batch])]))
        last = at + struct.unpack_from(">i", batch, 23)[0]
        waiting.append((at, last, struct.unpack_from(">i", batch, 57)[0]))
        at = last + 1
        if len(waiting) >= IN_FLIGHT:
            answer()
    while waiting:
        answer()
    if at != want:
        raise RuntimeError(f"partition {part}: the backup holds {at} offsets, not {want}")
    if at and (end := offsets(b, {topic: [part]}, -1)[topic, part]) != at:
        raise RuntimeError(f"partition {part} ends at offset {end} instead of {at}; stop the apps that write to it")


def commit(b, group, positions):
    by_topic = {}
    for topic, part, offset in positions:
        by_topic.setdefault(topic, []).append((part, offset))
    err = 0
    for attempt in range(60):
        r = b.call(FIND_COORDINATOR, 0, st(group))
        if r.num("h") == NONE:
            r = b.call(OFFSET_COMMIT, 2, st(group) + i32(-1) + st("") + i64(-1)
                       + arr(st(t) + arr(i32(p) + i64(o) + st("") for p, o in ps) for t, ps in by_topic.items()))
            errs = {e for _, ps in r.list(lambda: (r.str(), r.list(lambda: (r.num("i"), r.num("h"))))) for _, e in ps} - {NONE}
            if not errs:
                return
            err = errs.pop()
            if err not in LOADING + (UNKNOWN_TOPIC,):
                break
        time.sleep(1)
    raise RuntimeError(f"the position of consumer group {group} could not be set (Kafka error {err}); stop its consumers and run the restore again")


def restore_schemas(saved):
    if not saved["versions"]:
        return
    have = {(s["subject"], s["version"]): s for s in read_schemas()["versions"]}
    missing = [s for s in saved["versions"] if (s["subject"], s["version"]) not in have]
    for s in saved["versions"]:
        now = have.get((s["subject"], s["version"]))
        if now and (now["id"], now["schema"]) != (s["id"], s["schema"]):
            raise RuntimeError(f"schema registry: {s['subject']} version {s['version']} is another schema here; delete the subject and run the restore again")
    if missing:
        import_schemas(missing)
    if saved.get("compatibility"):
        registry("PUT", "/config", {"compatibility": saved["compatibility"]})
    for subject, level in saved["subjects"].items():
        registry("PUT", "/config/" + urllib.parse.quote(subject, safe=""), {"compatibility": level})
    print(f"==> restored {len(missing)} schemas", flush=True)


def import_schemas(missing):
    # Records carry a schema's id, so each has to get its old one back.
    try:
        mode = registry("GET", "/mode").get("mode")
        registry("PUT", "/mode?force=true", {"mode": "IMPORT"})
    except RuntimeError:
        mode = None  # older brokers take an id without it
    registry("PUT", "/config", {"compatibility": "NONE"})
    try:
        for s in missing:
            body = {k: s[k] for k in ("schema", "schemaType", "references", "id", "version") if s.get(k) is not None}
            path = subject_path(s["subject"]) + "/versions"
            try:
                got = registry("POST", path, body)
            except RuntimeError:
                # Some versions refuse the id of a schema they still know from
                # a deleted subject, and find it by its text.
                got = registry("POST", path, {k: v for k, v in body.items() if k not in ("id", "version")})
            if got["id"] != s["id"]:
                raise RuntimeError(f"schema registry: {s['subject']} version {s['version']} got id {got['id']} instead of {s['id']}")
    finally:
        if mode:
            registry("PUT", "/mode?force=true", {"mode": mode})


def restore(root):
    with open(os.path.join(root, "topics.json")) as f:
        saved = json.load(f)
    b = Broker()
    try:
        restore_schemas(saved["schemas"])
        for n, topic in enumerate(saved["topics"]):
            try:
                recreate(b, topic)
                start = offsets(b, {topic["name"]: range(len(topic["partitions"]))}, -1)
                if any(start.values()):
                    raise RuntimeError("something wrote to it while it was replaced; stop the apps that write to it")
                for p, part in enumerate(topic["partitions"]):
                    write_partition(b, topic["name"], p, os.path.join(root, part["file"]), part["offsets"])
                if STAMPS in topic["configs"]:
                    set_config(b, topic["name"], STAMPS, topic["configs"][STAMPS])
            except RuntimeError as e:
                raise RuntimeError(f"topic {topic['name']}: {e}\n==> {n} of {len(saved['topics'])} topics are restored")
            print(f"==> {topic['name']}: {sum(p['offsets'] for p in topic['partitions'])} offsets", flush=True)
        for group, positions in sorted(saved["groups"].items()):
            commit(b, group, positions)
    except RuntimeError as e:
        raise RuntimeError(f"{e}\n==> the restore stopped partway; run it again")
    print(f"==> restored {len(saved['topics'])} topics, {len(saved['groups'])} consumer groups", flush=True)


if __name__ == "__main__":
    try:
        {"backup": backup, "restore": restore}[sys.argv[1]](sys.argv[2])
    except (RuntimeError, OSError) as e:
        sys.exit(f"ERROR: {e}")
