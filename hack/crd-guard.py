#!/usr/bin/env python3
"""CRD breaking-change guard: diff one CRD file against its previous version.

Usage: hack/crd-guard.py OLD.yaml NEW.yaml   (exit 1 + report on breaking diffs)

Run by hack/release.sh against the previous release tag. The updater applies
the release's crds.yaml blindly and its server-side dry-run validates only the
CRD objects, never the CRs already stored, so anything that can make a stored
CR invalid or silently pruned has to be caught here.
"""
import sys

import yaml

# Bounds whose addition or narrowing rejects values that were valid before.
UPPER_BOUNDS = ("maxLength", "maxItems", "maxProperties", "maximum")
LOWER_BOUNDS = ("minLength", "minItems", "minProperties", "minimum")


def _bounds(o, n, path, problems):
    for key in UPPER_BOUNDS:
        if key in n and (key not in o or n[key] < o[key]):
            problems.append(f"{path}: {key} tightened {o.get(key, 'unset')!r} -> {n[key]!r}")
    for key in LOWER_BOUNDS:
        if key in n and (key not in o or n[key] > o[key]):
            problems.append(f"{path}: {key} tightened {o.get(key, 'unset')!r} -> {n[key]!r}")
    for key in ("exclusiveMaximum", "exclusiveMinimum"):
        if n.get(key) is True and o.get(key) is not True:
            problems.append(f"{path}: {key} added")
    # A changed regex/format can't be proven wider in general, so any
    # change counts — except appending a top-level alternative to the old
    # regex ("OLD|NEW"), which can only accept more.
    for key in ("pattern", "format"):
        if key in n and n.get(key) != o.get(key):
            if key == "pattern" and _pattern_widened(o.get(key), n[key]):
                continue
            problems.append(f"{path}: {key} added/changed {o.get(key)!r} -> {n[key]!r}")
    # A new step is wider only when it divides the old one.
    if "multipleOf" in n and n["multipleOf"] != o.get("multipleOf"):
        om, nm = o.get("multipleOf"), n["multipleOf"]
        if not (isinstance(om, int) and isinstance(nm, int) and nm and om % nm == 0):
            problems.append(f"{path}: multipleOf added/changed {om!r} -> {nm!r}")
    if o.get("nullable") is True and n.get("nullable") is not True:
        problems.append(f"{path}: nullable removed")


def _pattern_widened(old, new):
    """True when new is old plus a top-level alternative: "OLD|...".

    A trailing unescaped backslash in old would escape the "|", so that
    case is not treated as a widening.
    """
    if not isinstance(old, str) or not isinstance(new, str):
        return False
    trailing = len(old) - len(old.rstrip("\\"))
    return trailing % 2 == 0 and new.startswith(old + "|")


def _cel_weakened(old_rules, rule):
    """True when rule is "<expr> || (<an old rule>)" — it admits a superset."""
    if not isinstance(rule, str):
        return False
    return any(isinstance(o, str) and rule.endswith(" || (" + o + ")") for o in old_rules)


def _cel(o, n, path, problems):
    old_rules = {r.get("rule") for r in (o.get("x-kubernetes-validations") or []) if isinstance(r, dict)}
    for r in n.get("x-kubernetes-validations") or []:
        if isinstance(r, dict) and r.get("rule") not in old_rules and not _cel_weakened(old_rules, r.get("rule")):
            problems.append(f"{path}: new x-kubernetes-validations rule {r.get('rule')!r}")


def walk(o, n, path, problems, warnings):
    """Recursively compare two openAPIV3Schema nodes; append breaking diffs
    to problems and suspicious ones to warnings."""
    if not isinstance(o, dict):
        return
    if not isinstance(n, dict):
        problems.append(f"{path}: schema node removed")
        return
    ot, nt = o.get("type"), n.get("type")
    if ot and nt and ot != nt:
        problems.append(f"{path}: type changed {ot} -> {nt}")
    elif nt and not ot and o:
        problems.append(f"{path}: type {nt} added to a previously untyped node")
    if o.get("x-kubernetes-int-or-string") is True and n.get("x-kubernetes-int-or-string") is not True:
        problems.append(f"{path}: x-kubernetes-int-or-string removed")
    # A set/map list rejects duplicates / items missing the keys that an
    # atomic (default) list stored happily.
    olt, nlt = o.get("x-kubernetes-list-type"), n.get("x-kubernetes-list-type")
    if nlt in ("set", "map") and nlt != olt:
        problems.append(f"{path}: x-kubernetes-list-type {olt or 'unset'!r} -> {nlt!r}")
    if n.get("x-kubernetes-list-map-keys") and n.get("x-kubernetes-list-map-keys") != o.get("x-kubernetes-list-map-keys"):
        problems.append(f"{path}: x-kubernetes-list-map-keys added/changed")
    # Combinators can't be proven wider, so any addition or change counts.
    for key in ("oneOf", "anyOf", "allOf", "not"):
        if key in n and n.get(key) != o.get(key):
            problems.append(f"{path}: {key} added/changed")
    oe, ne = o.get("enum"), n.get("enum")
    if isinstance(ne, list):
        if isinstance(oe, list):
            # A string field never held a non-string: an unquoted YAML
            # `off` is a boolean no stored object can have matched.
            removed = [v for v in oe if v not in ne and not (o.get("type") == "string" and not isinstance(v, str))]
            if removed:
                problems.append(f"{path}: enum values removed: {removed}")
        else:
            problems.append(f"{path}: enum added to previously-unrestricted field: {ne}")
    # The apiserver applies a default when it reads a stored CR, so CRs that
    # left the field unset change meaning.
    if "default" in n and "default" not in o:
        problems.append(f"{path}: default {n['default']!r} added to an existing field")
    if "default" in o:
        if "default" not in n:
            problems.append(f"{path}: default removed (was {o['default']!r})")
        elif n["default"] != o["default"]:
            problems.append(f"{path}: default changed {o['default']!r} -> {n['default']!r}")
    newly_required = sorted(set(n.get("required") or []) - set(o.get("required") or []))
    if newly_required:
        problems.append(f"{path}: newly required: {newly_required}")
    # Dropping preserve-unknown-fields makes the apiserver prune every field
    # the schema doesn't name on the next write of each stored CR.
    if o.get("x-kubernetes-preserve-unknown-fields") is True and \
            n.get("x-kubernetes-preserve-unknown-fields") is not True:
        problems.append(f"{path}: x-kubernetes-preserve-unknown-fields removed (stored fields get pruned)")
    _bounds(o, n, path, problems)
    _cel(o, n, path, problems)
    op, np = o.get("properties") or {}, n.get("properties") or {}
    if isinstance(op, dict) and isinstance(np, dict):
        for k, ov in op.items():
            if k not in np:
                problems.append(f"{path}.{k}: field removed")
            else:
                walk(ov, np[k], f"{path}.{k}", problems, warnings)

        # A free-form field that gets a schema may hold other values in a
        # stored CR. Most new fields land here too, so it only warns.
        if o.get("x-kubernetes-preserve-unknown-fields") is True:
            for k, nv in np.items():
                if k not in op and set(nv or {}) - {"description", "x-kubernetes-preserve-unknown-fields"}:
                    warnings.append(f"{path}.{k}")

    oi, ni = o.get("items"), n.get("items")
    if isinstance(oi, dict):
        if isinstance(ni, dict):
            walk(oi, ni, path + "[]", problems, warnings)
        else:
            problems.append(f"{path}[]: items schema removed")
    oa, na = o.get("additionalProperties"), n.get("additionalProperties")
    if isinstance(oa, dict):
        if isinstance(na, dict):
            walk(oa, na, path + ".*", problems, warnings)
        elif na is False:
            problems.append(f"{path}.*: additionalProperties disallowed")
        elif na is None:
            problems.append(f"{path}.*: additionalProperties schema removed")
    elif na is False and oa is not False:
        problems.append(f"{path}.*: additionalProperties disallowed")
    elif isinstance(na, dict) and o:
        # Absent/true before: map values (or unknown keys) of any shape
        # were accepted; a value schema now constrains them.
        problems.append(f"{path}.*: additionalProperties schema added")


def _versions(doc):
    return {v.get("name"): v for v in ((doc.get("spec") or {}).get("versions") or [])}


def compare(old, new):
    """Return the breaking differences between two CRD documents, and the new
    fields a stored CR may already hold another value in."""
    problems, warnings = [], []
    # Identity fields: changing any of these re-keys every existing CR.
    for keys in (("spec", "group"), ("spec", "scope"),
                 ("spec", "names", "plural"), ("spec", "names", "kind")):
        o, n = old, new
        for k in keys:
            o = (o or {}).get(k)
            n = (n or {}).get(k)
        if o is not None and o != n:
            problems.append(f"{'.'.join(keys)}: changed {o!r} -> {n!r}")

    ov, nv = _versions(old), _versions(new)
    for name, oldv in ov.items():
        if name not in nv:
            problems.append(f"version {name}: removed")
            continue
        if oldv.get("served", True) and not nv[name].get("served", True):
            problems.append(f"version {name}: served flipped to false")
        # kuso writes status through the /status subresource; removing it
        # (or scale) removes that endpoint.
        osub, nsub = oldv.get("subresources") or {}, nv[name].get("subresources") or {}
        for sub in osub:
            if sub not in nsub:
                problems.append(f"version {name}: subresource {sub} removed")
            elif osub[sub] != nsub[sub]:
                problems.append(f"version {name}: subresource {sub} changed")
        os_ = ((oldv.get("schema") or {}).get("openAPIV3Schema")) or {}
        ns_ = ((nv[name].get("schema") or {}).get("openAPIV3Schema")) or {}
        walk(os_, ns_, name, problems, warnings)
    return problems, warnings


def main(argv):
    if len(argv) != 2:
        raise SystemExit(__doc__)
    old_path, new_path = argv
    with open(old_path) as fh:
        old = yaml.safe_load(fh)
    with open(new_path) as fh:
        new = yaml.safe_load(fh)
    problems, warnings = compare(old, new)
    crd = (new.get("metadata") or {}).get("name", new_path)
    if warnings:
        print(f"  WARNING: {crd}: these fields were free-form and now have a schema. "
              "If a stored CR may hold another value there, check it first:", file=sys.stderr)
        for w in warnings:
            print(f"    - {w}", file=sys.stderr)
    if problems:
        print(f"  BREAKING: {crd}", file=sys.stderr)
        for p in problems:
            print(f"    - {p}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
