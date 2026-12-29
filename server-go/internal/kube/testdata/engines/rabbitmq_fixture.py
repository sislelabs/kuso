import json, sys
sys.path.insert(0, "/engine")
import rabbitmq as r

q = r.request
if sys.argv[1] == "seed":
    q("PUT", "/api/vhosts/v2", {})
    q("PUT", "/api/permissions/v2/kuso", {"configure": ".*", "write": ".*", "read": ".*"})
    q("PUT", "/api/users/app", {"password": "app-pw", "tags": "monitoring"})
    q("PUT", "/api/permissions/%2F/app", {"configure": "^a", "write": ".*", "read": ".*"})
    q("PUT", "/api/policies/%2F/ttl", {"pattern": "^a", "definition": {"message-ttl": 60000}, "apply-to": "queues"})
    q("PUT", "/api/queues/%2F/a.jobs", {"durable": True, "arguments": {"x-queue-type": "quorum"}})
    q("PUT", "/api/queues/v2/b", {"durable": True, "arguments": {"x-max-length": 5}})
    q("PUT", "/api/exchanges/%2F/ev", {"type": "topic", "durable": True})
    q("POST", "/api/bindings/%2F/e/ev/q/a.jobs", {"routing_key": "x.#", "arguments": {}})
    q("POST", "/api/exchanges/%2F/ev/publish", {"properties": {}, "routing_key": "x.1", "payload": "hi", "payload_encoding": "string"})
elif sys.argv[1] == "damage":
    q("DELETE", "/api/vhosts/v2")
    q("DELETE", "/api/users/app")
    q("DELETE", "/api/exchanges/%2F/ev")
    q("DELETE", "/api/policies/%2F/ttl")
    q("PUT", "/api/queues/%2F/newer", {"durable": True})
elif sys.argv[1] == "newer":
    print(q("GET", "/api/queues/%2F/newer")["name"])
elif sys.argv[1] == "clash":
    q("DELETE", "/api/queues/v2/b")
    q("PUT", "/api/queues/v2/b", {"durable": True, "arguments": {"x-max-length": 6}})
elif sys.argv[1] == "show":
    d = q("GET", "/api/definitions")
    out = {k: sorted((json.dumps(x, sort_keys=True) for x in d[k] if x.get("name") != "newer")) for k in ("queues", "exchanges", "bindings", "users", "permissions", "policies")}
    out["vhosts"] = sorted(v["name"] for v in d["vhosts"])
    print(json.dumps(out))
