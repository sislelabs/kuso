#!/usr/bin/env python3
"""Release-impact report: what a release does to live clusters beyond its images.

Usage: hack/release-impact.py PREV_TAG
       hack/release-impact.py --bundle-header PREV_TAG

Prints a markdown block (nothing when there is nothing to report) covering:

  Manifests  Deployments, DaemonSets, CronJobs, ConfigMaps, admission
             policies and anything else in deploy/*.yaml the upgrade bundle
             doesn't carry.

--bundle-header instead prints one comment line per changed object of a kind
kuso-server can't compare with the live cluster (internal/platformdrift), for
the top of upgrade-manifests.yaml, with the newest release that shipped it
differently. The updater reports the ones newer than the version it upgrades
from in its final status; the ones kuso-server can compare are reported by it.

  RBAC   Roles/ClusterRoles in deploy/*.yaml changed since PREV_TAG that the
         updater cannot apply: it runs as kuso-server, and Kubernetes'
         escalation prevention refuses any role granting a permission
         kuso-server doesn't hold (or one excluded from the bundle outright).
         Those need a manual `kubectl apply` as cluster-admin on every cluster.
  Pods   Charts whose rendered pod template changed since PREV_TAG. The
         operator image embeds the charts, so its roll re-renders every CR
         and restarts every matching env/addon at once.

Needs PyYAML; the pod-template section also needs helm (skipped with a note
when it's missing).
"""
import difflib
import glob
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile

import yaml

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), ".."))

# Keep in step with ESCALATION_EXCLUDED in hack/release.sh (bundle builder).
BUNDLE_EXCLUDED = {
    ("ClusterRole", "kuso-operator"), ("ClusterRoleBinding", "kuso-operator"),
    ("ClusterRole", "kuso-activator"), ("ClusterRoleBinding", "kuso-activator"),
    ("ClusterRole", "kuso-server"), ("ClusterRole", "kuso-server-managed-ns"),
    ("ClusterRole", "kuso-pkg-probe"), ("ClusterRoleBinding", "kuso-pkg-probe"),
    ("ClusterRole", "kuso-incident-agent"), ("ClusterRoleBinding", "kuso-incident-agent"),
    ("Role", "kuso-registry-gc"), ("RoleBinding", "kuso-registry-gc"),
}

POD_FIXTURES = [
    ("kusoenvironment", "p-web-production", {
        "project": "p", "service": "web",
        "image": {"repository": "registry.local/p/web", "tag": "abc"}, "host": "web.example.com"}),
    ("kusoenvironment", "p-web-rwo", {
        "project": "p", "service": "web",
        "image": {"repository": "registry.local/p/web", "tag": "abc"}, "host": "web.example.com",
        "volumes": [{"name": "data", "mountPath": "/data", "size": "1Gi"}]}),
    ("kusoenvironment", "p-worker-production", {
        "project": "p", "service": "worker", "runtime": "worker",
        "image": {"repository": "registry.local/p/worker", "tag": "abc"}}),
] + [("kusoaddon", f"p-{k}", {"project": "p", "kind": k}) for k in (
    "postgres", "redis", "valkey", "mongodb", "mysql", "rabbitmq",
    "s3", "mailpit", "nats", "meilisearch", "clickhouse", "redpanda")] + [
    # Shapes with pods of their own (HA proxies and sentinels, CNPG
    # instances, PgBouncer, extension images).
    ("kusoaddon", f"p-{k}-ha", {"project": "p", "kind": k, "ha": True}) for k in ("postgres", "redis", "nats")
] + [
    ("kusoaddon", "p-postgres-pooler", {"project": "p", "kind": "postgres", "pooler": {"enabled": True}}),
    ("kusoaddon", "p-postgres-ha-pooler", {"project": "p", "kind": "postgres", "ha": True, "pooler": {"enabled": True}}),
] + [("kusoaddon", f"p-postgres-{v}", {"project": "p", "kind": "postgres", "variant": v}) for v in ("pgvector", "postgis")]


def git(*args):
    return subprocess.run(["git", "-C", ROOT, *args], capture_output=True, text=True)


def load_docs(text):
    return [d for d in yaml.safe_load_all(text) if isinstance(d, dict)]


def rbac_docs(ref):
    """{(kind, name, file): doc} for Role/ClusterRole docs in deploy/ at ref (None = worktree)."""
    out = {}
    if ref is None:
        files = sorted(glob.glob(os.path.join(ROOT, "deploy", "*.yaml")))
        sources = [(os.path.relpath(f, ROOT), open(f).read()) for f in files]
    else:
        ls = git("ls-tree", "--name-only", ref, "deploy/")
        sources = []
        for f in ls.stdout.split():
            if f.endswith(".yaml"):
                sources.append((f, git("show", f"{ref}:{f}").stdout))
    for f, text in sources:
        for d in load_docs(text):
            if d.get("kind") in ("Role", "ClusterRole"):
                out[(d["kind"], d["metadata"]["name"], f)] = d
    return out


# Keep in step with SAFE_KINDS in hack/release.sh (bundle builder).
BUNDLED_KINDS = {
    "ServiceAccount", "Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding",
    "PriorityClass", "NetworkPolicy", "PodDisruptionBudget",
}
# Keep in step with KNOWN_NS in hack/release.sh: the bundle drops docs in
# any other namespace.
BUNDLE_NAMESPACES = {"kuso", "kuso-operator-system"}
# Compared with the live cluster by internal/platformdrift.
LIVE_CHECKED_KINDS = {"Deployment", "DaemonSet", "CronJob", "ConfigMap"}
# Delivered by kuso-server after an update when they live in the home
# namespace (internal/platformdrift/deliver.go). It can't create a workload.
SELF_DELIVERED_KINDS = {"Deployment", "CronJob", "ConfigMap"}


def self_delivered(doc, what):
    return (doc.get("kind") in SELF_DELIVERED_KINDS and what == "changed"
            and (doc.get("metadata") or {}).get("namespace") == "kuso")


OWN_IMAGE = re.compile(r"(ghcr\.io/sislelabs/[a-z0-9-]+)[:@][^\s\"]+")


def deploy_docs(ref):
    """{(kind, name, file): doc} for every doc in deploy/ at ref (None = worktree)."""
    out = {}
    if ref is None:
        sources = [(os.path.relpath(f, ROOT), open(f).read())
                   for f in sorted(glob.glob(os.path.join(ROOT, "deploy", "*.yaml")))]
    else:
        ls = git("ls-tree", "--name-only", ref, "deploy/")
        sources = [(f, git("show", f"{ref}:{f}").stdout) for f in ls.stdout.split() if f.endswith(".yaml")]
    for f, text in sources:
        for d in load_docs(text):
            out[(d.get("kind"), (d.get("metadata") or {}).get("name"), f)] = d
    return out


def manifest_changes(old, new):
    """[(kind, name, file, "added"|"changed"|"removed")] for docs the bundle
    doesn't carry. kuso's own image tags move every release and are rolled
    by the updater, so they don't count."""
    def norm(d):
        return OWN_IMAGE.sub(r"\1", json.dumps(d, sort_keys=True, default=str))
    out = []
    for key in sorted(set(old) | set(new), key=str):
        if key[0] in BUNDLED_KINDS:
            continue
        if key not in old:
            out.append((*key, "added"))
        elif key not in new:
            out.append((*key, "removed"))
        elif norm(old[key]) != norm(new[key]):
            out.append((*key, "changed"))
    return out


def bundle_misses(old, new):
    """[(kind, name, file, what)] for docs of a bundled kind that the upgrade
    bundle doesn't deliver: removed ones (the updater never deletes), and
    added or changed ones it excludes or whose namespace it drops. Excluded
    Roles and ClusterRoles are rbac_section's."""
    def norm(d):
        return OWN_IMAGE.sub(r"\1", json.dumps(d, sort_keys=True, default=str))
    out = []
    for key in sorted(set(old) | set(new), key=str):
        kind, name, _ = key
        if kind not in BUNDLED_KINDS:
            continue
        if key not in new:
            if not any(k[:2] == key[:2] for k in new):
                out.append((*key, "removed; the updater doesn't delete it"))
            continue
        if key in old and norm(old[key]) == norm(new[key]):
            continue
        what = "added" if key not in old else "changed"
        ns = (new[key].get("metadata") or {}).get("namespace")
        if (kind, name) in BUNDLE_EXCLUDED:
            if kind not in ("Role", "ClusterRole"):
                out.append((*key, f"{what}; it is excluded from the upgrade bundle"))
        elif ns is not None and ns not in BUNDLE_NAMESPACES:
            out.append((*key, f"{what} in namespace {ns}, which the upgrade bundle drops"))
    return out


def manifests_section(prev):
    old, new = deploy_docs(prev), deploy_docs(None)
    changes = [c for c in manifest_changes(old, new) + bundle_misses(old, new)
               if not self_delivered(new.get(c[:3], {}), c[3])]
    if not changes:
        return ""
    lines = [f"- `{kind}/{name}` ({f}) {what}." for kind, name, f, what in changes]
    if any(f.endswith("buildkitd.yaml") and kind not in BUNDLED_KINDS for kind, _, f, _ in changes):
        lines.append("\nApplying `buildkitd.yaml` restarts the build daemons, which fails the builds running on them: "
                     "apply it when none are.")
    return ("### Platform manifests to apply by hand\n\n"
            "`kuso upgrade` doesn't apply these. On every cluster, check `kubectl diff -f <file>` and then "
            "`kubectl apply -f <file>` as cluster-admin (it resets fields the file sets that you edited). "
            "Skip components you don't run; delete removed ones.\n\n" + "\n".join(lines) + "\n")


# The oldest release bundle_header looks back to.
HEADER_FLOOR = (0, 53, 1)
FINAL_TAG = re.compile(r"v(\d+)\.(\d+)\.(\d+)")


def final_version(tag):
    m = FINAL_TAG.fullmatch(tag)
    return tuple(map(int, m.groups())) if m else None


def header_lines(new, releases):
    """One line per object the live cluster can't be compared for, naming the
    newest release that shipped it differently: an instance on that release or
    an older one still has to apply it, however many updates it skipped.
    releases is [(tag, docs)], newest first."""
    out = []
    for key in sorted(new, key=str):
        kind, name, f = key
        if kind in LIVE_CHECKED_KINDS:
            continue
        for tag, old in releases:
            before = {key: old[key]} if key in old else {}
            if any(c[:3] == key for c in manifest_changes(before, {key: new[key]}) + bundle_misses(before, {key: new[key]})):
                out.append(f"# kuso-manual-apply: {kind}/{name} ({f}) after {tag}\n")
                break
    return out


def bundle_header(prev):
    tags = {prev} | {t for t in git("tag", "--list", "v*", "--merged", "HEAD").stdout.split()
                     if (final_version(t) or ()) >= HEADER_FLOOR}
    tags = sorted(tags, key=lambda t: (t == prev, final_version(t) or ()), reverse=True)
    return "".join(header_lines(deploy_docs(None), [(t, deploy_docs(t)) for t in tags]))


def expand(rules):
    """Rules → set of (group, resource, verb, resourceName-or-None)."""
    out = set()
    for r in rules or []:
        for g in r.get("apiGroups") or [""]:
            for res in r.get("resources") or []:
                for v in r.get("verbs") or []:
                    for n in r.get("resourceNames") or [None]:
                        out.add((g, res, v, n))
    return out


def held(perms, need):
    """A name-scoped grant covers only that name; an unscoped one covers all."""
    g, res, v, n = need
    return any((hg in (g, "*")) and (hr in (res, "*")) and (hv in (v, "*")) and (hn is None or hn == n)
               for hg, hr, hv, hn in perms)


def rbac_section(prev):
    old, new = rbac_docs(prev), rbac_docs(None)
    old_by_id = {(k, n): d for (k, n, _), d in old.items()}
    # What kuso-server holds while the updater runs is the PREVIOUS release's
    # grant: its own ClusterRole cluster-wide, plus kuso-server-managed-ns in
    # namespaced roles' namespaces.
    server_cluster = expand((old_by_id.get(("ClusterRole", "kuso-server")) or {}).get("rules"))
    server_ns = server_cluster | expand((old_by_id.get(("ClusterRole", "kuso-server-managed-ns")) or {}).get("rules"))
    lines = []
    for (kind, name, f), doc in sorted(new.items()):
        before = old_by_id.get((kind, name))
        if before is not None and before.get("rules") == doc.get("rules"):
            continue
        if (kind, name) in BUNDLE_EXCLUDED:
            lines.append(f"- `{kind}/{name}` ({f}) changed; it is excluded from the upgrade bundle.")
            continue
        perms = server_ns if kind == "Role" else server_cluster
        missing = sorted({(g, r, v) for g, r, v, n in expand(doc.get("rules")) if not held(perms, (g, r, v, n))})
        if missing:
            shown = ", ".join(f"{g or 'core'}/{r}:{v}" for g, r, v in missing[:6])
            more = f" (+{len(missing) - 6} more)" if len(missing) > 6 else ""
            lines.append(f"- `{kind}/{name}` ({f}) changed and grants what kuso-server doesn't hold: {shown}{more}.")
    if not lines:
        return ""
    return ("### Manual RBAC apply required\n\n"
            "The self-updater can't apply these; on every cluster run "
            "`kubectl apply -f <file>` as cluster-admin after upgrading:\n\n" + "\n".join(lines) + "\n")


def pod_templates(manifest):
    out = {}
    for d in load_docs(manifest):
        spec = d.get("spec") or {}
        if d.get("kind") in ("Deployment", "StatefulSet"):
            tpl = spec.get("template") or {}
        elif str(d.get("apiVersion", "")).startswith("postgresql.cnpg.io/") and d.get("kind") in ("Cluster", "Pooler"):
            # CNPG rolls its instances or pooler pods on most spec changes.
            tpl = spec
        else:
            continue
        out[f"{d['kind']}/{d['metadata']['name']}"] = tpl
    return out


def _flatten(node, path=()):
    if isinstance(node, dict):
        for k, v in node.items():
            yield from _flatten(v, path + (k,))
    elif isinstance(node, list):
        for i, v in enumerate(node):
            yield from _flatten(v, path + (i,))
    else:
        yield path, node


def unstable(a, b):
    fa, fb = dict(_flatten(a)), dict(_flatten(b))
    return {p for p in set(fa) | set(fb) if fa.get(p) != fb.get(p)}


def masked(node, paths, path=()):
    if path in paths:
        return "<varies per render>"
    if isinstance(node, dict):
        return {k: masked(v, paths, path + (k,)) for k, v in node.items()}
    if isinstance(node, list):
        return [masked(v, paths, path + (i,)) for i, v in enumerate(node)]
    return node


def render(charts_dir, chart, release, values):
    with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as fh:
        json.dump(values, fh)
        vals = fh.name
    try:
        res = subprocess.run(["helm", "template", release, os.path.join(charts_dir, chart),
                              "--namespace", "kuso", "-f", vals], capture_output=True, text=True)
    finally:
        os.unlink(vals)
    return res.stdout if res.returncode == 0 else None


def pods_section(prev):
    if not shutil.which("helm"):
        return "### Pod template diff skipped\n\nhelm is not on PATH; check by hand whether this release restarts every env.\n"
    tmp = tempfile.mkdtemp()
    try:
        archive = subprocess.run(["git", "-C", ROOT, "archive", prev, "operator/helm-charts"],
                                 capture_output=True)
        if archive.returncode != 0:
            return ""
        tar_path = os.path.join(tmp, "charts.tar")
        with open(tar_path, "wb") as fh:
            fh.write(archive.stdout)
        with tarfile.open(tar_path) as tf:
            try:
                tf.extractall(tmp, filter="data")
            except TypeError:  # Python < 3.12 without the filter backport
                tf.extractall(tmp)
        old_dir = os.path.join(tmp, "operator", "helm-charts")
        new_dir = os.path.join(ROOT, "operator", "helm-charts")
        changed = []
        for chart, release, values in POD_FIXTURES:
            renders = [render(d, chart, release, values) for d in (old_dir, old_dir, new_dir, new_dir)]
            if None in renders:
                continue
            o1, o2, n1, n2 = (pod_templates(r) for r in renders)
            for key in sorted(set(n1) - set(o1)):
                changed.append(f"- {chart} `{release}` {key}: new in this release")
            for key in sorted(set(o1) & set(n1)):
                # Values that differ between two renders of the SAME chart
                # (randAlphaNum passwords with no lookup) aren't a change.
                noisy = unstable(o1[key], o2.get(key)) | unstable(n1[key], n2.get(key))
                old_t, new_t = masked(o1[key], noisy), masked(n1[key], noisy)
                if old_t != new_t:
                    diff = difflib.unified_diff(
                        yaml.safe_dump(old_t, sort_keys=True).splitlines(),
                        yaml.safe_dump(new_t, sort_keys=True).splitlines(), lineterm="", n=1)
                    body = [l for l in diff if not l.startswith(("---", "+++"))][:12]
                    changed.append(f"- {chart} `{release}` {key}:\n\n```diff\n" + "\n".join(body) + "\n```")
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    if not changed:
        return ""
    return ("### This release restarts workloads\n\n"
            "The pod template changed for the shapes below. When the operator rolls, every env/addon "
            "of that shape restarts at about the same time (envs with a ReadWriteOnce volume use "
            "Recreate, so they go down for the restart). Upgrade in a quiet window.\n\n"
            + "\n".join(changed) + "\n")


def main(argv):
    header = argv[:1] == ["--bundle-header"]
    if header:
        argv = argv[1:]
    if len(argv) != 1:
        raise SystemExit(__doc__)
    prev = argv[0]
    if git("rev-parse", "--verify", "--quiet", f"{prev}^{{commit}}").returncode != 0:
        raise SystemExit(f"release-impact: unknown ref {prev}")
    if header:
        sys.stdout.write(bundle_header(prev))
        return 0
    sections = [s for s in (rbac_section(prev), manifests_section(prev), pods_section(prev)) if s]
    if sections:
        print("\n".join(sections))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
