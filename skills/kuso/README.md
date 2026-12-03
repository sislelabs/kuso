# Claude Code skill: kuso

A drop-in [Claude Code skill](https://docs.claude.com/en/docs/claude-code/skills) that teaches Claude how to operate a project deployed to [kuso](https://github.com/sislelabs/kuso) — the CLI surface, deployment lifecycle, env-var reference syntax, and the standard debugging playbook.

When this skill is installed, Claude reaches for `kuso` (not raw `kubectl`) for cluster operations, knows what `${{ db.DATABASE_URL }}` resolves to, and walks the right diagnostic order when a build fails or a pod won't come up.

## Install (one-liner)

From your project repo root:

```bash
curl -fsSL https://raw.githubusercontent.com/sislelabs/kuso/main/skills/kuso/install.sh | bash
```

That writes `.claude/skills/kuso/SKILL.md` plus the `references/` files it points at, and records the install in `.claude/skills/kuso/.installed`. Restart your Claude Code session and `/skills` will show **kuso** in the active list.

## Manual install

Copy `SKILL.md` and `references/` from this directory into `.claude/skills/kuso/` of your project.

## Update

The `kuso` CLI refreshes copies older than itself on its own, once a day, in the current repo and in the repos `kuso setup agent` set up; `kuso self-update --skills-only` does it now. To update by hand, re-run the same `curl`. `install.sh` replaces the files with the version that matches your installed `kuso` CLI (its release tag), or with `main` when there's no CLI on PATH or it's a dev build. To pin a different release, use the commands below. `export` matters: the variable has to be set before the shell expands the URL, and `install.sh` (run by `bash`) reads it too.

```bash
export KUSO_SKILL_REF=v0.27.7
curl -fsSL "https://raw.githubusercontent.com/sislelabs/kuso/${KUSO_SKILL_REF}/skills/kuso/install.sh" | bash
```

## Uninstall

```bash
rm -rf .claude/skills/kuso
```

## What's in the skill

[`SKILL.md`](./SKILL.md) is loaded whenever the skill triggers, so it stays short: the mental model, the rules, the everyday commands, and a table of which reference to open for which task. The [`references/`](./references/) files are read one at a time, when the task needs them: env vars, addons, backups, debugging, deploys, config as code, and so on.

Adding a reference: create `references/<name>.md`, add it to `FILES` (what `install.sh` downloads) and to the table in `SKILL.md`. `go test ./cmd/kusoCli -run Skill` in `cli/` checks that, the size of `SKILL.md`, and that every `kuso` command and flag in the code blocks exists.

## Requirements

- The `kuso` CLI on PATH (`curl -fsSL https://kuso.<your-domain>/install-cli.sh | sh`, or a `kuso-<os>-<arch>` binary from the GitHub releases).
- A logged-in session: `kuso login --api https://kuso.<your-domain> --token <pat>`.
- Verify both with: `kuso doctor`.

## License

AGPL-3.0, the same as kuso.
