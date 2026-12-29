import base64, json, sys, time
sys.path.insert(0, "/engine")
import nats

nc = nats.Nats()
api = lambda s, b=None: nats.check(nc.api(s, b))


def publish(subject, data):
    inbox = nc.subscribe()
    nc.publish(subject, data, inbox)
    nats.check(json.loads(nc.next()[2]))


def show():
    out = {}
    for name in ("KV_cfg", "jobs") + (() if "durable" in sys.argv else ("MEM",)):
        info = api(f"STREAM.INFO.{name}")
        st = info["state"]
        out[name] = [st["messages"], st["first_seq"], st["last_seq"], info["config"]["subjects"]]
    # Not every message: the first, the last and one large one.
    for seq in (1, 2, 3000):
        m = api("STREAM.MSG.GET.jobs", {"seq": seq})["message"]
        out[f"jobs/{seq}"] = [m["subject"], len(base64.b64decode(m.get("data", ""))), m.get("data", "")[:40], m["time"]]
    out["kv"] = api("STREAM.MSG.GET.KV_cfg", {"last_by_subj": "$KV.cfg.color"})["message"]["data"]
    c = api("CONSUMER.INFO.jobs.worker")
    out["worker"] = [c["ack_floor"]["stream_seq"], c["num_pending"], c["num_ack_pending"]]
    print(json.dumps(out))


if sys.argv[1] == "seed":
    api("STREAM.CREATE.jobs", {"name": "jobs", "subjects": ["jobs.>"], "retention": "limits", "storage": "file"})
    api("STREAM.CREATE.MEM", {"name": "MEM", "subjects": ["mem.>"], "storage": "memory"})
    api("STREAM.CREATE.KV_cfg", {"name": "KV_cfg", "subjects": ["$KV.cfg.>"], "storage": "file", "max_msgs_per_subject": 1, "allow_direct": True, "discard": "new"})
    publish("$KV.cfg.color", b"red")
    publish("$KV.cfg.color", b"blue")
    publish("jobs.first", b"\x00binary\r\n\xff")
    publish("jobs.big", b"x" * 900000)
    inbox = nc.subscribe()
    for i in range(3, 3001):
        nc.publish("jobs.n", b"job %d" % i, inbox)
    for i in range(3, 3001):
        nc.next()
    api("CONSUMER.CREATE.jobs.worker", {"stream_name": "jobs", "config": {"durable_name": "worker", "ack_policy": "explicit", "deliver_policy": "all", "ack_wait": 3600 * 10**9}})
    inbox = nc.subscribe()
    nc.publish("$JS.API.CONSUMER.MSG.NEXT.jobs.worker", b"5", inbox)
    for i in range(5):
        reply, _, _ = nc.next()
        nc.publish(reply, b"+ACK")
    nc.api("STREAM.INFO.jobs")
    time.sleep(1)
elif sys.argv[1] == "damage":
    api("STREAM.DELETE.KV_cfg")
    api("STREAM.PURGE.jobs")
    publish("jobs.newer", b"after the backup")
    api("STREAM.CREATE.newer", {"name": "newer", "subjects": ["newer.>"], "storage": "file"})
elif sys.argv[1] == "newer":
    print(api("STREAM.INFO.newer")["config"]["name"])
elif sys.argv[1] == "show":
    show()
