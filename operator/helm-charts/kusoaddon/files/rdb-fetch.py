# Streams a snapshot of REDIS_HOST to the file named in argv, as a replica
# would. redis-cli --rdb does not state its version, so Valkey 9 writes it the
# old RDB format, which fails on a hash field with its own expiry.
# Runs as python3 -c, inside single quotes: use none here.
import os
import re
import socket
import sys

host = os.environ["REDIS_HOST"]
sock = socket.create_connection((host, 6379), timeout=30)
# While it prepares the snapshot the server sends a newline every few seconds.
sock.settimeout(600)
conn = sock.makefile("rb", 1 << 20)


def send(*args):
    parts = [a.encode() for a in args]
    sock.sendall(b"*%d\r\n" % len(parts) + b"".join(b"$%d\r\n%s\r\n" % (len(p), p) for p in parts))


def line():
    got = conn.readline()
    if not got.endswith(b"\n"):
        sys.exit(f"ERROR: {host} closed the connection")
    return got.strip()


def expect(kind, what):
    got = line()
    while not got:
        got = line()
    if not got.startswith(kind):
        sys.exit(f"ERROR: {what}: {host} answered {got!r}")
    return got[1:]


send("AUTH", os.environ["REDIS_PASSWORD"])
expect(b"+", "sign in")
send("INFO", "server")
info = conn.read(int(expect(b"$", "read the version")) + 2)
version = re.search(rb"^valkey_version:(\S+)", info, re.M)
options = [("capa", "eof"), ("rdb-only", "1")]
if version:
    options.append(("version", version[1].decode()))
for option in options:
    send("REPLCONF", *option)
    line()  # an older server refuses the ones it does not know

send("SYNC")
size = expect(b"$", "start the snapshot")
total = 0
with open(sys.argv[1], "wb") as out:
    if size.startswith(b"EOF:"):
        mark, tail = size[4:], b""
        while mark not in tail:
            chunk = conn.read1(1 << 20)
            if not chunk:
                sys.exit(f"ERROR: the snapshot broke off after {total} bytes; the log of {host} says why")
            total += out.write(tail[: -len(mark)])
            tail = tail[-len(mark) :] + chunk
        total += out.write(tail[: tail.index(mark)])
    else:
        while total < int(size):
            chunk = conn.read1(min(1 << 20, int(size) - total))
            if not chunk:
                sys.exit(f"ERROR: the snapshot broke off after {total} of {int(size)} bytes")
            total += out.write(chunk)
with open(sys.argv[1], "rb") as out:
    if not out.read(6).startswith((b"REDIS", b"VALKEY")):
        sys.exit(f"ERROR: what {host} sent is not a snapshot")
print(f"==> snapshot received: {total} bytes")
