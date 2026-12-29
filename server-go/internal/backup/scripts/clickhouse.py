"""Backup and restore of a ClickHouse server with its own BACKUP / RESTORE.

  python3 clickhouse.py backup DIR
  python3 clickhouse.py restore DIR

ClickHouse writes a backup itself, to its own disk or to S3. This serves DIR
as an S3 bucket for the length of the statement, so nothing is staged on the
addon's volume and the server never sees the real storage or its key.

Used by the backup CronJob (chart) and the restore Job (server-go); the two
copies of this file must be identical.
"""

import hashlib
import hmac
import http.client
import os
import re
import secrets
import shutil
import socket
import sys
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from xml.sax.saxutils import escape

HOST = os.environ["CLICKHOUSE_HOST"]
PORT = int(os.environ.get("CLICKHOUSE_HTTP_PORT") or 8123)
KEY_ID, SECRET = secrets.token_hex(16), secrets.token_hex(32)
SKIP_DBS = {"system", "INFORMATION_SCHEMA", "information_schema"}
# Users, roles, quotas and policies made with SQL are system tables to BACKUP.
# So are the functions.
ACCESS = ("users", "roles", "settings_profiles", "row_policies", "quotas", "functions")


class Bucket(BaseHTTPRequestHandler):
    """The part of S3 that ClickHouse uses for a backup."""

    protocol_version = "HTTP/1.1"
    root = ""
    read_only = False

    def log_message(self, *args):
        pass

    def reply(self, code, body=b"", **headers):
        self.send_response(code)
        for k, v in headers.items():
            self.send_header(k.replace("_", "-"), v)
        if "Content_Length" not in headers:
            self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def error(self, code, name):
        self.close_connection = True
        self.reply(code, f"<Error><Code>{name}</Code></Error>".encode())

    def signed(self):
        """Checks the Signature Version 4: the server writes the key id, but
        not the secret, to its query log."""
        m = re.fullmatch(r"AWS4-HMAC-SHA256 Credential=([^/]+)/(\d{8})/([^/]+)/s3/aws4_request, ?SignedHeaders=([^,]+), ?Signature=([0-9a-f]{64})",
                         self.headers.get("Authorization", ""))
        date = self.headers.get("x-amz-date", "")
        if not m or m[1] != KEY_ID or "host" not in m[4].split(";") or not date.startswith(m[2]):
            return False
        path, _, query = self.path.partition("?")
        pairs = sorted((k, v) for k, _, v in (p.partition("=") for p in query.split("&") if p))
        canonical = "\n".join([self.command, path, "&".join(f"{k}={v}" for k, v in pairs),
                               *(f"{h}:{' '.join(self.headers.get(h, '').split())}" for h in m[4].split(";")), "",
                               m[4], self.headers.get("x-amz-content-sha256", "")])
        key = ("AWS4" + SECRET).encode()
        for part in (m[2], m[3], "s3", "aws4_request"):
            key = hmac.new(key, part.encode(), hashlib.sha256).digest()
        text = f"AWS4-HMAC-SHA256\n{date}\n{m[2]}/{m[3]}/s3/aws4_request\n{hashlib.sha256(canonical.encode()).hexdigest()}"
        return hmac.compare_digest(hmac.new(key, text.encode(), hashlib.sha256).hexdigest(), m[5])

    def target(self):
        """(local path, query) of the request, or None after refusing it."""
        if not self.signed() or self.read_only and self.command not in ("GET", "HEAD"):
            return self.error(403, "AccessDenied")
        url = urllib.parse.urlsplit(self.path)
        parts = urllib.parse.unquote(url.path).split("/")[2:]
        if any(p in ("..", ".") for p in parts):
            return self.error(400, "InvalidRequest")
        return os.path.join(self.root, *parts), dict(urllib.parse.parse_qsl(url.query, keep_blank_values=True))

    def receive(self, path):
        left = int(self.headers["Content-Length"])
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "wb") as f:
            while left:
                chunk = self.rfile.read(min(left, 1 << 20))
                if not chunk:
                    raise ConnectionError("upload cut off")
                f.write(chunk)
                left -= len(chunk)

    def do_PUT(self):
        t = self.target()
        if not t:
            return
        path, q = t
        if self.headers.get("x-amz-copy-source") or "aws-chunked" in self.headers.get("Content-Encoding", ""):
            return self.error(501, "NotImplemented")
        if "uploadId" in q:
            path = os.path.join(self.root, ".uploads", os.path.basename(q["uploadId"]), "%05d" % int(q["partNumber"]))
        self.receive(path)
        self.reply(200, ETag='"%s"' % hashlib.md5(path.encode()).hexdigest())

    def do_POST(self):
        t = self.target()
        if not t:
            return
        path, q = t
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        if "uploads" in q:
            upload = secrets.token_hex(8)
            os.makedirs(os.path.join(self.root, ".uploads", upload))
            return self.reply(200, f"<InitiateMultipartUploadResult><UploadId>{upload}</UploadId></InitiateMultipartUploadResult>".encode())
        if "uploadId" in q:
            parts = os.path.join(self.root, ".uploads", os.path.basename(q["uploadId"]))
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, "wb") as out:
                for n in sorted(int(n) for n in re.findall(rb"<PartNumber>(\d+)</PartNumber>", body)):
                    part = os.path.join(parts, "%05d" % n)
                    with open(part, "rb") as f:
                        shutil.copyfileobj(f, out, 1 << 20)
                    os.unlink(part)
            shutil.rmtree(parts)
            return self.reply(200, b'<CompleteMultipartUploadResult><ETag>"0"</ETag></CompleteMultipartUploadResult>')
        if "delete" in q:
            for key in re.findall(rb"<Key>(.*?)</Key>", body):
                name = os.path.normpath("/" + key.decode()).lstrip("/")
                if os.path.isfile(os.path.join(self.root, name)):
                    os.unlink(os.path.join(self.root, name))
            return self.reply(200, b"<DeleteResult></DeleteResult>")
        self.error(501, "NotImplemented")

    def do_DELETE(self):
        t = self.target()
        if not t:
            return
        if os.path.isfile(t[0]):
            os.unlink(t[0])
        self.reply(204)

    def do_HEAD(self):
        self.do_GET()

    def do_GET(self):
        t = self.target()
        if not t:
            return
        path, q = t
        if os.path.normpath(path) == os.path.normpath(self.root):
            return self.list(q.get("prefix", ""))
        if not os.path.isfile(path):
            return self.error(404, "NoSuchKey")
        size, start, code = os.path.getsize(path), 0, 200
        end = size
        m = re.fullmatch(r"bytes=(\d+)-(\d*)", self.headers.get("Range", ""))
        if m:
            start, code = int(m[1]), 206
            end = min(size, int(m[2]) + 1) if m[2] else size
            if start >= size:
                return self.error(416, "InvalidRange")
        self.send_response(code)
        self.send_header("Content-Length", str(end - start))
        self.send_header("ETag", '"0"')
        self.send_header("Last-Modified", self.date_time_string(os.path.getmtime(path)))
        if code == 206:
            self.send_header("Content-Range", f"bytes {start}-{end - 1}/{size}")
        self.end_headers()
        if self.command == "HEAD":
            return
        with open(path, "rb") as f:
            f.seek(start)
            left = end - start
            while left:
                chunk = f.read(min(left, 1 << 20))
                self.wfile.write(chunk)
                left -= len(chunk)

    def list(self, prefix):
        out = []
        for base, dirs, files in os.walk(self.root):
            dirs[:] = [d for d in dirs if d != ".uploads"]
            for name in files:
                path = os.path.join(base, name)
                key = os.path.relpath(path, self.root)
                if key.startswith(prefix):
                    out.append(f"<Contents><Key>{escape(key)}</Key><Size>{os.path.getsize(path)}</Size><LastModified>2000-01-01T00:00:00.000Z</LastModified></Contents>")
        self.reply(200, ("<ListBucketResult><IsTruncated>false</IsTruncated>" + "".join(out) + "</ListBucketResult>").encode())


def query(sql, **settings):
    conn = http.client.HTTPConnection(HOST, PORT, timeout=300)
    try:
        conn.request("POST", "/?" + urllib.parse.urlencode(settings), sql.encode("utf-8", "surrogateescape"), {
            "X-ClickHouse-User": os.environ["CLICKHOUSE_USER"], "X-ClickHouse-Key": os.environ["CLICKHOUSE_PASSWORD"]})
        res = conn.getresponse()
        body = res.read().decode("utf-8", "surrogateescape")
    finally:
        conn.close()
    if res.status != 200:
        raise RuntimeError(body.strip()[:2000])
    return body


def ident(name):
    return "`" + name.replace("\\", "\\\\").replace("`", "\\`") + "`"


def text(value):
    return "'" + value.replace("\\", "\\\\").replace("'", "\\'") + "'"


def serve(root):
    Bucket.root = root
    server = ThreadingHTTPServer(("", 0), Bucket)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()
    with socket.create_connection((HOST, PORT), timeout=30) as s:
        me = s.getsockname()[0]
    return f"S3('http://{me}:{server.server_port}/kuso/', '{KEY_ID}', '{SECRET}')"


def reachable(root, source):
    """Waits until the server can fetch from here. A NetworkPolicy takes a
    moment to know a fresh pod, and a restore drops tables first."""
    probe = source.replace("/kuso/'", "/kuso/.backup'")
    if not os.path.isfile(os.path.join(root, ".backup")):
        raise RuntimeError("this is not a ClickHouse backup; nothing was touched")
    for attempt in range(30):
        try:
            query(f"SELECT count() FROM {probe.replace('S3(', 's3(')[:-1]}, 'LineAsString', 'l String')", s3_retry_attempts=1, s3_request_timeout_ms=5000)
            return
        except RuntimeError as e:
            err = e
            time.sleep(2)
    raise RuntimeError(f"the server can't fetch the backup from this pod; nothing was touched: {err}")


def run(statement):
    """Runs a BACKUP or RESTORE and waits for it."""
    job = secrets.token_hex(8)
    query(f"{statement} SETTINGS id = '{job}' ASYNC" if " SETTINGS " not in statement else f"{statement}, id = '{job}' ASYNC")
    while True:
        rows = query(f"SELECT status, error FROM system.backups WHERE id = '{job}' FORMAT TSVRaw")
        status, _, err = rows.partition("\t")
        if status in ("BACKUP_CREATED", "RESTORED"):
            return
        if status not in ("CREATING_BACKUP", "RESTORING"):
            raise RuntimeError(err.split(", Stack trace")[0].strip()[:2000] or f"the server forgot the statement (status {status!r}); did it restart?")
        time.sleep(1)


def unescape(name):
    """Undoes the server's file name escaping."""
    return urllib.parse.unquote(name, errors="surrogateescape")


def contents(root):
    """What a backup holds: {database: [tables]} and the access entity tables."""
    dbs, access = {}, []
    meta = os.path.join(root, "metadata")
    for entry in sorted(os.listdir(meta)):
        path = os.path.join(meta, entry)
        if entry.endswith(".sql"):
            dbs.setdefault(unescape(entry[:-4]), [])
        elif os.path.isdir(path):
            tables = [unescape(t[:-4]) for t in sorted(os.listdir(path)) if t.endswith(".sql")]
            if unescape(entry) == "system":
                access = [t for t in tables if t in ACCESS]
            else:
                dbs.setdefault(unescape(entry), []).extend(tables)
    return dbs, access


def backup(root):
    os.makedirs(root, exist_ok=True)
    dest = serve(root)
    # Not ALL, which takes every system table along.
    names = [d for d in query("SELECT name FROM system.databases FORMAT TSVRaw").split("\n") if d and d not in SKIP_DBS]
    run(f"BACKUP {', '.join([f'DATABASE {ident(d)}' for d in names] + [f'TABLE system.{t}' for t in ACCESS])} TO {dest}")
    dbs, _ = contents(root)
    for table in query("SELECT database || '.' || name FROM system.tables WHERE engine IN ('Set', 'Join') FORMAT TSVRaw").split():
        print(f"WARNING: {table} is a Set or Join table: ClickHouse backs up its definition, not its rows", flush=True)
    if not os.path.isfile(os.path.join(root, ".backup")):
        raise RuntimeError("the server reported success but wrote no backup")
    print(f"==> backed up {sum(map(len, dbs.values()))} tables in {len(dbs)} databases", flush=True)


def restore(root):
    Bucket.read_only = True
    source = serve(root)
    dbs, access = contents(root)
    if not dbs:
        raise RuntimeError("the backup holds no database; nothing was touched")
    reachable(root, source)
    rename = {}
    src, dst = os.environ.get("SOURCE_DATABASE", ""), os.environ["CLICKHOUSE_DATABASE"]
    if src and src != dst and src in dbs:
        if dst in dbs:
            raise RuntimeError(f"the backup's database {src} would go into {dst}, but the backup holds a {dst} of its own; nothing was touched")
        rename[src] = dst
    for db, tables in dbs.items():
        to = rename.get(db, db)
        # Views and dictionaries first, so none is left pointing at a table
        # that is gone.
        have = query(f"SELECT engine = 'Dictionary', name FROM system.tables WHERE database = {text(to)} ORDER BY engine = 'Dictionary' OR engine LIKE '%View' DESC FORMAT TSVRaw")
        for is_dict, _, table in (line.partition("\t") for line in have.split("\n")):
            if table not in tables:
                continue
            query(f"DROP {'DICTIONARY' if is_dict == '1' else 'TABLE'} IF EXISTS {ident(to)}.{ident(table)} SYNC",
                  check_table_dependencies=0, check_referential_table_dependencies=0, max_table_size_to_drop=0)
    what = [f"DATABASE {ident(db)}" + (f" AS {ident(rename[db])}" if db in rename else "") for db in dbs]
    if os.environ.get("RESTORE_STRIP_OWNERSHIP") == "1":
        if access:
            print("==> restoring into another addon: the source's users, roles and policies stay behind", flush=True)
    else:
        what += [f"TABLE system.{t}" for t in access]
    print(f"==> restoring {sum(map(len, dbs.values()))} tables in {len(dbs)} databases", flush=True)
    try:
        run(f"RESTORE {', '.join(what)} FROM {source}")
    except RuntimeError as e:
        raise RuntimeError(f"{e}\n==> the restore stopped partway, so the server holds only part of the backup; run the restore again")
    print("==> restored", flush=True)


if __name__ == "__main__":
    try:
        {"backup": backup, "restore": restore}[sys.argv[1]](sys.argv[2])
    except (RuntimeError, OSError) as e:
        sys.exit(f"ERROR: {e}")
