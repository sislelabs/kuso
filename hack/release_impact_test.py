#!/usr/bin/env python3
"""Fixtures for the manifest diff in hack/release-impact.py."""
import importlib.util
import os

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("release_impact", os.path.join(HERE, "release-impact.py"))
ri = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ri)


def deployment(image, replicas=1):
    return {"kind": "Deployment", "spec": {"replicas": replicas, "containers": [{"image": image}]}}


F = "deploy/x.yaml"
old = {
    ("Deployment", "own-image-bump", F): deployment("ghcr.io/sislelabs/kuso-server-go:v0.1.0"),
    ("Deployment", "changed", F): deployment("prom/prometheus:v2"),
    ("Deployment", "buildkitd", F): deployment("moby/buildkit:v1"),
    ("ClusterRole", "bundled", F): {"kind": "ClusterRole", "rules": []},
}
new = {
    ("Deployment", "own-image-bump", F): deployment("ghcr.io/sislelabs/kuso-server-go:v0.2.0"),
    ("Deployment", "changed", F): deployment("prom/prometheus:v3"),
    ("DaemonSet", "buildkitd", F): {"kind": "DaemonSet"},
    ("ClusterRole", "bundled", F): {"kind": "ClusterRole", "rules": [1]},
    ("ValidatingAdmissionPolicy", "fence", F): {"kind": "ValidatingAdmissionPolicy"},
}
got = ri.manifest_changes(old, new)
want = [
    ("DaemonSet", "buildkitd", F, "added"),
    ("Deployment", "buildkitd", F, "removed"),
    ("Deployment", "changed", F, "changed"),
    ("ValidatingAdmissionPolicy", "fence", F, "added"),
]
assert got == want, got

VAP = ("ValidatingAdmissionPolicy", "fence", F)
PROBED = ("Deployment", "changed", F)
v = lambda n: {"kind": VAP[0], "spec": n}
docs = lambda n: {VAP: v(n), PROBED: deployment("a")}
now = {VAP: v(2), PROBED: deployment("b"), ("Service", "new", F): {"kind": "Service"}}
got = ri.header_lines(now, [("v0.55.0", docs(2)), ("v0.54.0", docs(2)), ("v0.53.1", docs(1))])
assert got == [
    f"# kuso-manual-apply: Service/new ({F}) after v0.55.0\n",
    f"# kuso-manual-apply: ValidatingAdmissionPolicy/fence ({F}) after v0.53.1\n",
], got

# supply-5: bundled kinds the bundle won't deliver are reported: a removed
# one, a changed excluded binding, and one in a namespace the bundle drops.
NP = lambda ns, sel: {"kind": "NetworkPolicy", "metadata": {"namespace": ns}, "spec": {"podSelector": sel}}
old = {
    ("NetworkPolicy", "gone", F): NP("kuso", {}),
    ("NetworkPolicy", "moved", F): NP("kuso", {}),
    ("NetworkPolicy", "same", F): NP("kuso", {}),
    ("NetworkPolicy", "delivered", F): NP("kuso", {}),
    ("ClusterRoleBinding", "kuso-operator", F): {"kind": "ClusterRoleBinding", "subjects": []},
    ("ClusterRole", "kuso-operator", F): {"kind": "ClusterRole", "rules": []},
}
new = {
    ("NetworkPolicy", "moved", "deploy/y.yaml"): NP("kuso", {}),
    ("NetworkPolicy", "same", F): NP("kuso", {}),
    ("NetworkPolicy", "delivered", F): NP("kuso", {"a": "b"}),
    ("NetworkPolicy", "elsewhere", F): NP("kube-system", {}),
    ("ClusterRoleBinding", "kuso-operator", F): {"kind": "ClusterRoleBinding", "subjects": [1]},
    ("ClusterRole", "kuso-operator", F): {"kind": "ClusterRole", "rules": [1]},
}
got = ri.bundle_misses(old, new)
assert got == [
    ("ClusterRoleBinding", "kuso-operator", F, "changed; it is excluded from the upgrade bundle"),
    ("NetworkPolicy", "elsewhere", F, "added in namespace kube-system, which the upgrade bundle drops"),
    ("NetworkPolicy", "gone", F, "removed; the updater doesn't delete it"),
], got
got = ri.header_lines(new, [("v0.55.0", old)])
assert got == [
    f"# kuso-manual-apply: ClusterRoleBinding/kuso-operator ({F}) after v0.55.0\n",
    f"# kuso-manual-apply: NetworkPolicy/elsewhere ({F}) after v0.55.0\n",
], got

# OPS-L2: every addon shape that renders its own pods is diffed, and a CNPG
# Cluster or Pooler counts as a pod template.
shapes = {(c, r) for c, r, _ in ri.POD_FIXTURES}
for release in ("p-postgres-ha", "p-redis-ha", "p-nats-ha", "p-postgres-pooler", "p-postgres-ha-pooler",
                "p-postgres-pgvector", "p-postgres-postgis"):
    assert ("kusoaddon", release) in shapes, f"no pod fixture {release}"
cnpg = "---\napiVersion: postgresql.cnpg.io/v1\nkind: Cluster\nmetadata: {name: db}\nspec: {instances: 3}\n" \
       "---\napiVersion: postgresql.cnpg.io/v1\nkind: Pooler\nmetadata: {name: db-pooler}\nspec: {template: {spec: {}}}\n"
got = sorted(ri.pod_templates(cnpg))
assert got == ["Cluster/db", "Pooler/db-pooler"], got

src = open(os.path.join(HERE, "release.sh")).read()
safe = src.split("SAFE_KINDS = {", 1)[1].split("}", 1)[0]
kinds = {k.strip().strip('"') for k in safe.split(",") if k.strip()}
assert kinds == ri.BUNDLED_KINDS, f"release.sh SAFE_KINDS {kinds} != BUNDLED_KINDS"
known = src.split("KNOWN_NS = {", 1)[1].split("}", 1)[0]
assert {n.strip().strip('"') for n in known.split(",") if n.strip()} == ri.BUNDLE_NAMESPACES, known
print("release-impact fixtures ok")
