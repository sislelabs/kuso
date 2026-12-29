#!/usr/bin/env python3
"""Splits the lines of stdin over CI jobs: shard.py <i>/<n> prints the i-th part.

Every line lands in exactly one part. The heaviest go first, each to the part
with the least work so far; a line without a weight counts as 2 seconds, so a
stale or missing weight only costs balance.
"""
import sys

# Seconds on a runner, roughly: the test binary's link plus its run.
WEIGHTS = {
    # packages
    "kuso/server/internal/http": 40, "kuso/server/internal/kube": 40, "kuso/server/internal/http/handlers": 30,
    "kuso/server/internal/db": 25, "kuso/cmd/kusoCli": 20, "kuso/server/internal/projects": 15,
    "kuso/server/internal/github": 12, "kuso/server/internal/buildcontroller": 12, "kuso/server/internal/backup": 10,
    "kuso/server/internal/addons": 10, "kuso/server/internal/scaletest": 10, "github.com/sislelabs/kuso/mcp/internal/tools": 10,
    "kuso/server/internal/vulnscan": 8, "kuso/server/internal/incidents": 8, "kuso/server/internal/notify": 8,
    "kuso/server/cmd/kuso-server": 8, "kuso/server/internal/errorscan": 6, "kuso/server/internal/alerts": 6,
    "kuso/server/internal/builds": 6, "kuso/server/internal/previewdb": 6, "kuso/server/internal/audit": 5,
    "kuso/server/internal/nodejoin": 5, "kuso/server/internal/updater": 5, "kuso/server/internal/activator": 5,
}


def main():
    part, of = (int(x) for x in sys.argv[1].split("/"))
    if not 1 <= part <= of:
        sys.exit(f"no part {part} of {of}")
    load, mine = [0.0] * of, []
    for line in sorted(set(sys.stdin.read().split("\n")) - {""}, key=lambda s: (-WEIGHTS.get(s, 2), s)):
        i = load.index(min(load))
        load[i] += WEIGHTS.get(line, 2)
        if i == part - 1:
            mine.append(line)
    print("\n".join(mine))


main()
