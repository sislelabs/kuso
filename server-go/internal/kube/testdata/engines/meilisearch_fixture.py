import json, sys
sys.path.insert(0, "/engine")
import meilisearch as m


def go(method, path, body=None):
    return m.done(m.request(method, path, body)["taskUid"])


if sys.argv[1] == "seed":
    go("POST", "/indexes", {"uid": "movies", "primaryKey": "id"})
    go("PATCH", "/indexes/movies/settings", {
        "filterableAttributes": ["year"], "synonyms": {"film": ["movie"]}, "stopWords": ["the"], "pagination": {"maxTotalHits": 77}})
    go("POST", "/indexes/movies/documents", [{"id": i, "title": f"movie number {i} ж", "year": 1900 + i % 100, "nested": {"a": [1, None, "x"]}} for i in range(3000)])
    go("POST", "/indexes", {"uid": "empty"})
    go("POST", "/indexes/guessed/documents", [{"myid": "a", "t": "x"}])
    m.request("POST", "/keys", {"name": "app", "uid": "6062abda-a5aa-4414-ac91-ecd7944c0f8d", "actions": ["search"], "indexes": ["movies"], "expiresAt": None})
elif sys.argv[1] == "damage":
    go("DELETE", "/indexes/guessed")
    go("POST", "/indexes/movies/documents", [{"id": 1, "title": "overwritten"}, {"id": 5000, "title": "made after the backup"}])
    go("PATCH", "/indexes/movies/settings", {"synonyms": {}})
    m.request("DELETE", "/keys/6062abda-a5aa-4414-ac91-ecd7944c0f8d")
    go("POST", "/indexes/newer/documents", [{"id": 1}])
elif sys.argv[1] == "newer":
    print(m.request("GET", "/indexes/newer")["uid"])
elif sys.argv[1] == "show":
    out = {i["uid"]: i["primaryKey"] for i in m.request("GET", "/indexes?limit=100")["results"] if i["uid"] != "newer"}
    out["settings"] = m.request("GET", "/indexes/movies/settings")
    docs = m.request("GET", "/indexes/movies/documents?limit=10000")
    out["docs"] = [docs["total"], sorted((json.dumps(d, sort_keys=True) for d in docs["results"]))[::500]]
    out["search"] = m.request("POST", "/indexes/movies/search", {"q": "film 2999", "filter": "year = 1999", "limit": 1})["hits"]
    out["key"] = m.request("GET", "/keys/6062abda-a5aa-4414-ac91-ecd7944c0f8d")["key"]
    print(json.dumps(out))
