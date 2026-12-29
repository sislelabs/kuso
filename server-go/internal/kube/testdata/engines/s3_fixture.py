import hashlib, http.client, importlib.util, json, os, subprocess, sys

spec = importlib.util.spec_from_file_location("snap", "/engine/s3-snapshot.py")
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
app = m.S3(os.environ["SRC_ENDPOINT"], os.environ["SRC_ACCESS_KEY"], os.environ["SRC_SECRET_KEY"])
store = m.store()
cmd, *args = sys.argv[1:]
answers = []
getresponse = http.client.HTTPConnection.getresponse


def remember(conn):
    answers.append(getresponse(conn))
    return answers[-1]


http.client.HTTPConnection.getresponse = remember


def aws(*a, data):
    env = {**os.environ, "AWS_ACCESS_KEY_ID": os.environ["SRC_ACCESS_KEY"], "AWS_SECRET_ACCESS_KEY": os.environ["SRC_SECRET_KEY"], "AWS_DEFAULT_REGION": "us-east-1"}
    subprocess.run(["aws", "s3", "cp", "--endpoint-url", os.environ["SRC_ENDPOINT"], "--only-show-errors", "-", *a], input=data, env=env, check=True)


if cmd == "seed":
    for b in ("files", "extra"):
        app.ok("PUT", b)
    store.ok("PUT", "backups")
    app.ok("PUT", "files", "docs/invoice.pdf", body=b"TOP-SECRET-INVOICE")
    app.ok("PUT", "extra", "e.txt", body=b"extra")
    for key in ("odd\u201bname.txt", "a b+c%20d.txt", "line\nbreak", " leading and trailing ", "\u0436" * 125, "q?x=1&y#z", "empty", "same/name", "same/name.bin"):
        app.ok("PUT", "files", key, body=b"" if key == "empty" else key.encode())
    for i in range(1100):
        app.ok("PUT", "files", f"many/{i}", body=b"%d" % i)
    aws("s3://files/noext", "--content-type", "image/png", "--cache-control", "max-age=60", "--content-disposition", "inline", "--content-language", "bg", "--metadata", "owner=bob", data=b"PNG")
    aws("s3://files/a.css", "--content-type", "text/css", "--content-encoding", "gzip", data=b"\x1f\x8b\x08\0gzipped")
    aws("s3://files/large", data=os.urandom(1 << 20) * 12)  # a multipart upload
elif cmd == "put":
    app.ok("PUT", args[0], args[1], body=args[2].encode())
elif cmd == "delete":
    app.ok("DELETE", args[0], args[1])
elif cmd == "show":  # what an app sees of a bucket
    out = []
    for key, size, etag, modified in app.objects(args[0]):
        if key.startswith("many/") and not key.endswith("77"):
            out.append((key, size))
            continue
        status, body = app.request("GET", args[0], key)
        h = {k.lower(): v for k, v in answers[-1].getheaders()}
        out.append((key, size, hashlib.sha256(body).hexdigest(), {k: v for k, v in sorted(h.items()) if k.startswith("x-amz-meta-") and k not in ("x-amz-meta-mtime", "x-amz-meta-btime")},
                    [h.get(k) for k in ("content-type", "cache-control", "content-disposition", "content-language", "content-encoding")]))
    print(json.dumps(out))
elif cmd == "stored":  # names in the backup bucket
    print(json.dumps([k for k, _, _, _ in store.objects("backups", args[0])]))
elif cmd == "lose":
    store.ok("DELETE", "backups", args[0])
elif cmd == "cat":
    sys.stdout.buffer.write(store.get("backups", args[0]))
elif cmd == "clear":
    for key, *_ in app.objects(args[0]):
        app.ok("DELETE", args[0], key)
