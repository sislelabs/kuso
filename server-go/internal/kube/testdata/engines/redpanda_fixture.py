import json, struct, sys, time
sys.path.insert(0, "/engine")
import redpanda as k
from redpanda import arr, i32, i64, st

b = k.Broker()
OLD = 1500000000000  # records from 2017: their timestamps must survive


def zigzag(n):
    n = n << 1 ^ n >> 63
    out = bytearray()
    while n > 0x7F:
        out.append(n & 0x7F | 0x80)
        n >>= 7
    out.append(n)
    return bytes(out)


def crc32c(data):
    crc = 0xFFFFFFFF
    for x in data:
        crc = crc >> 8 ^ k.TABLE[(crc ^ x) & 0xFF]
    return crc ^ 0xFFFFFFFF


def record(delta, key, value):
    key, value = key.encode(), value.encode()
    body = b"\0" + zigzag(delta) + zigzag(delta) + zigzag(len(key)) + key + zigzag(len(value)) + value + zigzag(1) + zigzag(2) + b"h1" + zigzag(2) + b"v1"
    return zigzag(len(body)) + body


def batch(records, pid=-1, epoch=-1, seq=-1, attrs=0):
    """records: [(offset delta, key, value)]"""
    last = records[-1][0]
    rest = struct.pack(">hiqqqhii", attrs, last, OLD, OLD + last, pid, epoch, seq, len(records)) + b"".join(record(*r) for r in records)
    return struct.pack(">qiibI", 0, len(rest) + 9, -1, 2, crc32c(rest)) + rest


def produce(topic, part, data, tx=None):
    r = b.call(k.PRODUCE, 3, st(tx) + struct.pack(">hi", -1, 30000) + arr([st(topic) + arr([i32(part) + struct.pack(">i", len(data)) + data])]))
    _, parts = r.list(lambda: (r.str(), r.list(lambda: (r.num("i"), r.num("h"), r.num("q"), r.num("q")))))[0]
    assert parts[0][1] == 0, parts
    return parts[0][2]


def create(topic, parts, **configs):
    k.recreate(b, {"name": topic, "partitions": [None] * parts, "configs": {a.replace("_", "."): v for a, v in configs.items()}})
    k.offsets(b, {topic: range(parts)}, -1)


def transaction(tx, topic, records, commit):
    for _ in range(60):
        b.call(k.FIND_COORDINATOR, 1, st(tx) + b"\1")  # makes the transaction topic
        r = b.call(22, 0, st(tx) + i32(60000))
        r.num("i")
        err, pid, epoch = r.num("h"), r.num("q"), r.num("h")
        if err == 0:
            break
        time.sleep(1)
    assert err == 0, err
    for _ in range(60):
        r = b.call(24, 0, st(tx) + struct.pack(">qh", pid, epoch) + arr([st(topic) + arr([i32(0)])]))
        r.num("i")
        if r.list(lambda: (r.str(), r.list(lambda: (r.num("i"), r.num("h")))))[0][1][0][1] == 0:
            break
        time.sleep(1)
    produce(topic, 0, batch(records, pid, epoch, 0, 0x10), tx)
    r = b.call(26, 0, st(tx) + struct.pack(">qhb", pid, epoch, commit))
    r.num("i")
    assert r.num("h") == 0


def read(topic, part):
    """[(offset, timestamp, key and value bytes)] of uncompressed records."""
    span = [k.offsets(b, {topic: [part]}, when)[topic, part] for when in (-2, -1)]
    path = "/tmp/read"
    with open(path, "wb") as f:
        k.read_partition(b, topic, part, *span, f, set())
    out, at = [], 0
    for data in k.batches(path):
        first, = struct.unpack_from(">q", data, 27)
        stamped, = struct.unpack_from(">q", data, 35)
        attrs, count = struct.unpack_from(">h", data, 21)[0], struct.unpack_from(">i", data, 57)[0]
        if attrs & 7:
            out.append((at, first, attrs & 7, count, data[61:].hex()[-40:]))
        else:
            pos = 61
            for _ in range(count):
                size, pos = k.varint(data, pos)
                end = pos + size
                ts, p = k.varint(data, pos + 1)
                delta, p = k.varint(data, p)
                out.append((at + delta, stamped if attrs & 8 else first + ts, data[p:end].hex()))
                pos = end
        at += struct.unpack_from(">i", data, 23)[0] + 1
    return out


TOPICS = {"orders": 2, "compacted": 1, "empty": 3, "stamped": 1, "tx": 1, "trimmed": 1}
if sys.argv[1] == "seed":
    create("orders", 2, retention_ms="-1")
    create("compacted", 1, cleanup_policy="compact")
    create("empty", 3)
    create("stamped", 1, message_timestamp_type="LogAppendTime")
    create("tx", 1)
    create("trimmed", 1)
    for i in range(300):
        produce("orders", i % 2, batch([(0, f"k{i}", "v" * i), (1, "", "second")]))
    # What compaction leaves of a batch: offsets missing in the middle.
    produce("compacted", 0, batch([(0, "a", "1"), (9, "b", "2")]))
    produce("compacted", 0, batch([(0, "c", "3")]))
    produce("stamped", 0, batch([(0, "s", "stamped by the broker")]))
    produce("tx", 0, batch([(0, "plain", "1")]))
    transaction("t1", "tx", [(0, "committed", "2"), (1, "committed", "3")], True)
    transaction("t2", "tx", [(0, "aborted", "4")], False)
    transaction("t2", "tx", [(0, "committed", "5")], True)
    for i in range(10):
        produce("trimmed", 0, batch([(0, str(i), "x")]))
    r = b.call(21, 0, arr([st("trimmed") + arr([i32(0) + i64(4)])]) + i32(30000))
    r.num("i")
    k.commit(b, "billing", [["orders", 0, 120], ["trimmed", 0, 6], ["tx", 0, 7]])
    for n in (1, 2, 3):
        k.registry("POST", f"/subjects/s{n}-value/versions", {"schema": json.dumps({"type": "record", "name": f"r{n}", "fields": [{"name": "a", "type": "int"}]})})
    k.registry("DELETE", "/subjects/s2-value")
    k.registry("DELETE", "/subjects/s2-value?permanent=true")
    k.registry("PUT", "/config/s3-value", {"compatibility": "FULL"})
elif sys.argv[1] == "damage":
    b.call(k.DELETE_TOPICS, 1, arr([st("orders"), st("empty")]) + i32(30000))
    produce("compacted", 0, batch([(0, "after", "the backup")]))
    create("newer", 1)
    k.registry("DELETE", "/subjects/s1-value")
    k.registry("DELETE", "/subjects/s1-value?permanent=true")
elif sys.argv[1] == "newer":
    print("newer" if "newer" in k.metadata(b) else "")
elif sys.argv[1] == "show":
    # Offsets of a trimmed or transactional topic move, so those compare by
    # what is read, and the group by the record it would read next.
    have = k.own_topics(b)
    out = {"partitions": {t: len(have[t]) for t in TOPICS}, "configs": {t: c for t, c in k.topic_configs(b, sorted(TOPICS)).items()}}
    for t, parts in TOPICS.items():
        for p in range(parts):
            got = read(t, p)
            out[f"{t}/{p}"] = [r[1:] for r in got] if t in ("tx", "trimmed") else got
    committed = k.group_offsets(b)["billing"]
    out["billing"] = committed["orders", 0]
    start = k.offsets(b, {"trimmed": [0]}, -2)["trimmed", 0]
    out["billing trimmed"] = committed["trimmed", 0] - start
    out["schemas"] = k.read_schemas()
    print(json.dumps(out, sort_keys=True))
