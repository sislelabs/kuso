"""Hostile-value check behind `hack/chart-check.py inject`.

Every string leaf (and map key) of each CRD's spec is replaced, one at a time,
by values carrying quotes, newlines, flow braces and a second YAML document,
and each watched chart is rendered. The render must either be refused by the
chart (fail/required) or produce the same objects as a harmless value does:
same documents, keys, types and list lengths, same security fields. No value
may come back inside a multi-line string (a config file, a script) outside
MULTILINE_OK: quoting the string does not protect what parses it.

The leaves come from the CRD schemas, so a new field is covered the day it is
added. CRD enums and patterns are deliberately not relied on: a stored CR can
predate them, so the charts must hold on their own.
"""
import concurrent.futures
import copy
import json
import os
import re
import subprocess
import tempfile

import yaml

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), ".."))
CHARTS = os.path.join(ROOT, "operator", "helm-charts")
CRDS = os.path.join(ROOT, "operator", "config", "crd", "bases")
Loader = getattr(yaml, "CSafeLoader", yaml.SafeLoader)

BENIGN = "kusobenignvalue"
MARK = "kusohostilevalue"
PAYLOADS = {
    "document": MARK + '"\n---\napiVersion: v1\nkind: Pod\nmetadata:\n  name: injected\n'
                       "  namespace: kube-system\nspec:\n  hostPID: true\n",
    "quote": MARK + "\" 'x: {y: [z]} # ",
}

SENSITIVE = {"hostPID", "hostIPC", "hostNetwork", "hostPath", "privileged", "allowPrivilegeEscalation",
             "runAsUser", "runAsNonRoot", "capabilities", "automountServiceAccountToken", "hostUsers",
             "seccompProfile", "procMount", "apiVersion", "kind"}

# (chart, "Kind.field.path") where a value may come back inside a multi-line
# string: text only its own owner reads, never a config file or script.
MULTILINE_OK = set()

# Fields whose invalid values the chart drops instead of failing the release.
# The dropped value must be gone from the render and add nothing to it.
DROPS = {("kusoenvironment", "domainRoutes"), ("kusoenvironment", "volumes"), ("kusoenvironment", "files")}

PARSE_ERROR = ("YAML parse error", "error converting YAML")


def schema_of(kind):
    for name in os.listdir(CRDS):
        with open(os.path.join(CRDS, name)) as fh:
            doc = yaml.load(fh, Loader)
        if doc["spec"]["names"]["kind"] == kind and doc["spec"]["group"] == "application.kuso.sislelabs.com":
            return doc["spec"]["versions"][0]["schema"]["openAPIV3Schema"]["properties"]["spec"]
    raise SystemExit(f"no CRD for {kind}")


def sample(schema):
    """A value with every field of the schema set."""
    if schema.get("enum"):
        return next((v for v in schema["enum"] if v != ""), "")
    t = schema.get("type")
    if t == "object":
        out = {k: sample(v) for k, v in (schema.get("properties") or {}).items()}
        if isinstance(schema.get("additionalProperties"), dict):
            out["key"] = sample(schema["additionalProperties"])
        return out
    if t == "array":
        return [sample(schema.get("items") or {})]
    if t == "boolean":
        return True
    if t in ("integer", "number"):
        return schema.get("default") or schema.get("minimum") or 1
    return BENIGN


def leaves(schema, path=()):
    """Paths of every string: values, list items, map keys."""
    t = schema.get("type")
    if t == "object" or schema.get("properties"):
        for k, v in (schema.get("properties") or {}).items():
            yield from leaves(v, path + (k,))
        ap = schema.get("additionalProperties")
        if isinstance(ap, dict):
            yield path + ("{key}",)
            yield from leaves(ap, path + ("{val}",))
        elif schema.get("x-kubernetes-preserve-unknown-fields") and not schema.get("properties"):
            yield path + ("{key}",)
            yield path + ("{val}",)
    elif t == "array":
        yield from leaves(schema.get("items") or {}, path + ("[]",))
    elif t == "string" or t is None or schema.get("x-kubernetes-int-or-string"):
        yield path


def put(values, path, v):
    """A copy of values with v at path, creating containers on the way."""
    if not path:
        return v
    p, rest = path[0], path[1:]
    if p == "[]":
        items = list(values) if isinstance(values, list) else []
        head = items[0] if items else None
        return [put(head, rest, v)] + items[1:]
    out = dict(values) if isinstance(values, dict) else {}
    if p == "{key}":
        old = next(iter(out.values()), BENIGN)
        out.pop("key", None)
        out[v] = old
        return out
    if p == "{val}":
        p = next(iter(out), "key")
    out[p] = put(out.get(p), rest, v)
    return out


def merge(base, over):
    out = copy.deepcopy(base)
    for k, v in over.items():
        if v is None:
            out.pop(k, None)
        elif isinstance(v, dict) and isinstance(out.get(k), dict):
            out[k] = merge(out[k], v)
        else:
            out[k] = copy.deepcopy(v)
    return out


# (chart, values) -> render. Most fields of the sample hold the harmless value
# already, so their first render is the variant's own.
renders = {}


def helm(chart, values):
    key = (chart, json.dumps(values, sort_keys=True))
    if key not in renders:
        renders[key] = render(chart, values)
    return renders[key]


def render(chart, values):
    with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as fh:
        json.dump(values, fh)
    try:
        res = subprocess.run(["helm", "template", "alpha-web-production", os.path.join(CHARTS, chart),
                              "--namespace", "kuso", "--kube-version", "1.33.0",
                              "--api-versions", "traefik.io/v1alpha1/Middleware", "-f", fh.name],
                             capture_output=True, text=True)
    finally:
        os.unlink(fh.name)
    return res.returncode, res.stdout, res.stderr


def tagged(s):
    return BENIGN in s.lower() or MARK in s.lower()


def objects(out):
    docs = [d for d in yaml.load_all(out, Loader) if d is not None]

    def order(d):
        if not isinstance(d, dict):
            return ("", "")
        name = str((d.get("metadata") or {}).get("name"))
        return (str(d.get("kind")), "~" if tagged(name) else name)
    return sorted(docs, key=order)


def skeleton(node):
    """Structure with every scalar reduced to its type."""
    if isinstance(node, dict):
        return {"~" if tagged(str(k)) else str(k): skeleton(v) for k, v in node.items()}
    if isinstance(node, list):
        return [skeleton(v) for v in node]
    return type(node).__name__


def sensitive(node, path=()):
    """Values of the fields that decide what a rendered object may do."""
    if isinstance(node, dict):
        for k, v in node.items():
            if k in SENSITIVE and not tagged(json.dumps(v)):
                yield path + (k,), json.dumps(v, sort_keys=True)
            else:
                yield from sensitive(v, path + (str(k),))
    elif isinstance(node, list):
        for i, v in enumerate(node):
            yield from sensitive(v, path + (str(i),))


def strings(node, path=()):
    if isinstance(node, dict):
        for k, v in node.items():
            yield path, str(k)
            yield from strings(v, path + (str(k),))
    elif isinstance(node, list):
        for v in node:
            yield from strings(v, path + ("[]",))
    elif isinstance(node, str):
        yield path, node


def ident(d):
    name = str(d["metadata"].get("name"))
    return (d.get("apiVersion"), d.get("kind"), "~" if tagged(name) else name)


def compare(chart, path, want, out, *payloads):
    try:
        got = objects(out)
    except yaml.YAMLError as e:
        return f"not YAML: {str(e).splitlines()[0]}"
    if (chart, path[0]) in DROPS and MARK not in out:
        extra = {ident(g) for g in got} - {ident(w) for w in want}
        return f"new objects: {extra}" if extra else None
    if len(got) != len(want):
        return f"{len(want)} objects became {len(got)}"
    for w, g in zip(want, got):
        if skeleton(w) != skeleton(g):
            return f"{w.get('kind')}/{w['metadata'].get('name')}: structure changed"
        if dict(sensitive(w)) != dict(sensitive(g)):
            return f"{w.get('kind')}/{w['metadata'].get('name')}: security-relevant field changed"
    for g in got:
        for where, s in strings(g):
            if MARK not in s:
                continue
            rest = s
            for payload in payloads:
                rest = rest.replace(payload, "").replace(payload.strip(), "")
            if "\n" in rest.strip():
                field = ".".join((g.get("kind"),) + where)
                if (chart, field) not in MULTILINE_OK:
                    return f"{field}: value carried into a multi-line string"
    return None


def one(chart, base, path):
    rc, out, err = helm(chart, put(base, path, BENIGN))
    if rc:
        if any(e in err for e in PARSE_ERROR):
            return [("benign", err.strip().splitlines()[0])]
        return []
    want = objects(out)
    bad = []
    for what, payload in PAYLOADS.items():
        if what != "document" and BENIGN not in out.lower():
            continue
        rc, out, err = helm(chart, put(base, path, payload))
        if rc:
            # fail/required is a refusal; a parse error means the value
            # reached the manifest raw.
            if any(e in err for e in PARSE_ERROR):
                bad.append((what, "reached the manifest unquoted (YAML parse error)"))
            continue
        msg = compare(chart, path, want, out, payload)
        if msg:
            bad.append((what, msg))
    return bad


def get(values, path):
    """The value put() would replace, or None."""
    for p in path:
        if isinstance(values, list):
            values = values[0] if values else None
        elif isinstance(values, dict):
            if p == "{key}":
                return next(iter(values), None) if "key" not in values else BENIGN
            values = values.get(next(iter(values), "key") if p == "{val}" else p)
        else:
            return None
    return values


def takes_text(chart, base, path):
    """Whether the harmless value at path leaves the variant's objects as they are."""
    rc, out, _ = helm(chart, put(base, path, BENIGN))
    if rc:
        return False
    was, now = objects(helm(chart, base)[1]), objects(out)
    return skeleton(was) == skeleton(now) and [dict(sensitive(d)) for d in was] == [dict(sensitive(d)) for d in now]


def together(chart, base, left):
    """The paths of left, which all take the harmless value, that one() still
    has to try.

    All of them are replaced in one render, each by a payload with its own
    marker. A field is proven when the render passes
    compare() and carries its marker as often as the harmless render carried
    the field's harmless one: nothing refused it, dropped it or switched it
    off. A chart that refuses a value usually quotes it, which names the field
    to leave out of the next try."""
    # A map's key last: the paths through its value name it by position.
    left = sorted(left, key=lambda p: p[-1] == "{key}")

    def fill(fields, value):
        out = base
        for i, p in fields.items():
            out = put(out, p, value(i))
        return out

    fields = dict(enumerate(left))
    for payload in PAYLOADS.values():
        hostile = {i: payload.replace(MARK, f"{MARK}{i:04d}") for i in fields}
        while fields:
            rc, plain, _ = helm(chart, fill(fields, lambda i: f"{BENIGN}{i:04d}"))
            if rc:
                return left
            rc, out, err = helm(chart, fill(fields, hostile.get))
            if not rc:
                if compare(chart, ("",), objects(plain), out, *(hostile[i] for i in fields)):
                    return left
                fields = {i: p for i, p in fields.items() if out.count(f"{MARK}{i:04d}") == plain.count(f"{BENIGN}{i:04d}")}
                break
            named = {int(n) for n in re.findall(MARK + r"(\d{4})", err)} & set(fields)
            if not named:
                return left
            fields = {i: p for i, p in fields.items() if i not in named}
    proven = set(fields.values())
    return [p for p in left if p not in proven]


def variants():
    """(chart, CRD kind, label, overrides on the full sample CR).

    The full sample switches everything on; each variant undoes what hides
    another branch."""
    img = {"repository": "r.local/x/web", "tag": "t1", "pullPolicy": "Always", "pullSecret": "creds",
           "digest": "sha256:" + "0" * 64, "digestRef": "r.local/x/web:t1"}
    placement = {"labels": {"key": "v"}, "nodes": ["n1"]}
    env = {"image": img, "host": "web.example.com", "additionalHosts": ["shop.example.com"],
           "tlsHosts": ["web.example.com"], "stopped": False, "internal": False, "runtime": "dockerfile",
           "ipAllowList": {"ranges": ["203.0.113.0/24"]},
           "basicAuthSecret": "auth", "ingressClassName": "traefik", "ingressLimitsEnabled": True,
           "volumes": [{"name": "data", "mountPath": "/data", "sizeGi": 1}], "placement": placement,
           "wildcardDomains": [{"host": "*.example.com", "tlsSecret": "wild"}],
           "files": [{"path": "/etc/app/app.conf", "content": "x"}],
           "domainRoutes": [{"host": "shop.example.com", "path": "/a", "stripPath": True,
                             "redirectTo": "www.example.com", "headers": {"X-A": "b"}}]}
    yield "kusoproject", "KusoProject", "full", {"networkPolicy": {
        "extraBlockCIDRs": ["10.1.0.0/16"], "nodeBlockCIDRs": ["10.2.0.0/16"],
        "knownEnvScopes": ["qa"], "addonScopes": {"key": "staging"}}}
    yield "kusoservice", "KusoService", "full", {}
    yield "kusoenvironment", "KusoEnvironment", "web", env
    yield "kusoenvironment", "KusoEnvironment", "worker", {**env, "runtime": "worker", "volumes": [],
        "files": [{"path": "/etc/app/tls.key", "secret": "app-secrets", "secretKey": "TLS_KEY", "mode": 288}]}
    yield "kusoenvironment", "KusoEnvironment", "scaled", {**env, "replicaCount": 2, "volumes": [],
                                                           "autoscaling": {"minReplicas": 2, "maxReplicas": 4}}
    yield "kusocron", "KusoCron", "service", {"kind": "service", "image": img, "placement": placement}
    yield "kusocron", "KusoCron", "http", {"kind": "http", "url": "https://example.com"}
    yield "kusorun", "KusoRun", "full", {"done": False, "image": img, "placement": placement}

    native = {"external": None, "useInstanceAddon": "", "restoreFrom": None, "ha": False, "version": "",
              "variant": "", "storageSize": "1Gi", "passwordSecret": None, "appRole": False, "tls": "require",
              "backup": {"schedule": "0 2 * * *", "bucket": "bucket", "image": "", "pitr": {"enabled": False}},
              "pooler": {"externalBackend": False, "instancePooler": False},
              "imagePin": None, "publicTCP": {"port": 30001, "sourceRanges": ["203.0.113.0/24"]}}
    for kind in ("postgres", "redis", "valkey", "mongodb", "mysql", "rabbitmq", "s3", "mailpit",
                 "nats", "meilisearch", "clickhouse", "redpanda", "kafka"):
        yield "kusoaddon", "KusoAddon", kind, {**native, "kind": kind}
        if kind in ("postgres", "redis", "nats"):
            yield "kusoaddon", "KusoAddon", kind + "-ha", {**native, "kind": kind, "ha": True}
    pg = {**native, "kind": "postgres"}
    yield "kusoaddon", "KusoAddon", "postgres-pitr", {
        **pg, "version": "16", "imagePin": {"image": "postgres:16", "digest": "sha256:" + "0" * 64},
        "backup": {"schedule": "0 2 * * *", "bucket": "bucket", "image": "r.local/backup:1", "pitr": {"enabled": True}}}
    yield "kusoaddon", "KusoAddon", "postgres-restore", {**pg, "version": "16", "restoreFrom": {"finished": False}}
    yield "kusoaddon", "KusoAddon", "postgres-approle", {**pg, "appRole": True, "variant": "pgvector"}
    yield "kusoaddon", "KusoAddon", "postgres-external", {
        **pg, "external": {"secretName": "ext", "secretKeys": ["DATABASE_URL"]},
        "pooler": {"externalBackend": True, "instancePooler": False, "host": "db.example.com", "authMode": "userlist"}}
    yield "kusoaddon", "KusoAddon", "postgres-instance", {**pg, "useInstanceAddon": "pg"}
    yield "kusoaddon", "KusoAddon", "postgres-instance-pooler", {
        **pg, "pooler": {"externalBackend": False, "instancePooler": True, "authMode": "query"}}


def read_by(chart, field):
    """Whether any template of the chart mentions the top-level field."""
    tdir = os.path.join(CHARTS, chart, "templates")
    for name in os.listdir(tdir):
        with open(os.path.join(tdir, name)) as fh:
            if re.search(r"\b" + re.escape(field) + r"\b", fh.read()):
                return True
    return False


def check(variants, log=lambda s: None):
    """variants: (chart, CRD kind, label, overrides on the full sample)."""
    jobs, groups, checked, problems, rendered = [], [], 0, [], set()
    with concurrent.futures.ThreadPoolExecutor(max_workers=os.cpu_count() or 4) as pool:
        for chart, kind, label, over in variants:
            schema = schema_of(kind)
            base = merge(sample(schema), over)
            rc, out, err = helm(chart, base)
            if rc:
                problems.append(f"{chart} ({label}): base render failed: {err.strip()}")
                continue
            for d in objects(out):
                rendered.add((chart, d["kind"]))
            paths = [p for p in leaves(schema) if read_by(chart, p[0])]
            checked += len(paths)
            free = [p for p in paths if get(base, p) == BENIGN]
            probes = {p: pool.submit(takes_text, chart, base, p) for p in paths if p not in free}
            groups.append((chart, label, base, pool.submit(together, chart, base, free), probes))
        for i, (chart, label, base, group, probes) in enumerate(groups):
            text = [p for p, probe in probes.items() if probe.result()]
            groups[i] = (chart, label, base, [group, pool.submit(together, chart, base, text)], set(probes) - set(text))
        for chart, label, base, found, alone in groups:
            for path in [*alone, *(p for group in found for p in group.result())]:
                jobs.append((chart, label, path, pool.submit(one, chart, base, path)))
        for chart, label, path, job in jobs:
            for what, msg in job.result():
                problems.append(f"{chart} ({label}) spec.{'.'.join(path)} [{what}]: {msg}")
                log(problems[-1])
    return problems, checked, rendered
