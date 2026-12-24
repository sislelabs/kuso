# Unpacks the users archive on stdin into the dump directory in argv, beside
# the auth version mongorestore wants with it. An archive made of
# admin.system.users alone lacks that, so it is taken for one of MongoDB 2.4
# and refused by a server that states its own version (7 and older).
import os
import struct
import sys

data, users, name = sys.stdin.buffer.read(), b"", b""
at, prelude = 4, True
while at < len(data):
    size = struct.unpack_from("<i", data, at)[0]
    if size == -1:  # ends the prelude, then each run of one collection's documents
        at, name, prelude = at + 4, b"", False
        continue
    doc, at = data[at : at + size], at + size
    if len(doc) != size or size < 5:
        sys.exit("the users archive is damaged")
    if prelude:
        continue
    if not name:
        name = doc
    elif b"\x02collection\x00\x0d\x00\x00\x00system.users\x00" in name:
        users += doc
os.makedirs(sys.argv[1] + "/admin")
version = b"\x02_id\x00\x0b\x00\x00\x00authSchema\x00\x10currentVersion\x00" + struct.pack("<i", 5) + b"\x00"
for collection, content in (("users", users), ("version", struct.pack("<i", len(version) + 4) + version)):
    with open(f"{sys.argv[1]}/admin/system.{collection}.bson", "wb") as f:
        f.write(content)
