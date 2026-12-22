#!/usr/bin/env bash
#
# git wrapper for the incident agent. The implement phase lets the agent
# edit files and run `git status/diff/log/show/add/commit`. Git runs
# programs named in config (core.fsmonitor, diff.external, core.pager,
# filter/diff/merge drivers, hooks, credential helpers, sshCommand ...),
# and the checkout's .git/config is writable by the agent. So:
#
#   - system and global config are not read; the settings git needs come
#     from GIT_CONFIG_COUNT, which outranks every config file and pins the
#     fixed-name executors to no-ops (diff.external has no "off" value, an
#     empty one makes every diff fail, so it is left to the check below);
#   - the repo's own config may only hold the plain keys `git clone` and
#     `git checkout -b` write. Anything else (an fsmonitor, a driver, an
#     include, worktree config) makes every git call refuse to run;
#   - every inherited GIT_* variable is dropped and HOME does not exist, so
#     no ~/.config/git/attributes and no ~/.gnupg/gpg.conf (which can name
#     programs; `log --format=%G?` runs gpg) is read;
#   - a checkout with a second repository inside it is refused: git runs
#     itself there (a gitlink in the index is enough) under that repository's
#     own config, which the check below does not see;
#   - no transport is allowed, so nothing can be fetched or pushed;
#   - global options (-c, -C, --git-dir, --exec-path ...) are refused;
#   - the subcommands the agent may run take only the options listed below,
#     by exact name because git also accepts abbreviations. That leaves out
#     every option that reads or writes a file of the caller's choosing
#     (--no-index, --output, -O, commit -F, --pathspec-from-file ...).
#
# The real binary is /usr/bin/git; the entrypoint calls it directly for
# its own trusted clone and push.
set -euo pipefail

real="${KUSO_GIT_REAL:-/usr/bin/git}"

# Global options that only change output or locking pass (Claude Code
# runs `git --no-optional-locks status` itself); -c, -C, --git-dir,
# --exec-path, --config-env and the rest are refused.
globals=0
for arg in "$@"; do
  case "$arg" in
    --no-optional-locks|--no-pager|-P|--literal-pathspecs|--glob-pathspecs|\
    --noglob-pathspecs|--icase-pathspecs|--version|--help) globals=$((globals + 1)) ;;
    -*)
      echo "git: global option ${arg%%=*} is not allowed in the incident agent" >&2
      exit 2
      ;;
    *) break ;;
  esac
done

for var in "${!GIT_@}"; do unset "$var"; done
unset PAGER VISUAL EDITOR SSH_ASKPASS GNUPGHOME XDG_CONFIG_HOME

export HOME=/nonexistent
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
export GIT_PAGER=cat GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true

overrides=(
  "core.hooksPath=/dev/null"
  "core.fsmonitor=false"
  "core.pager=cat"
  "core.editor=true"
  "core.sshCommand=false"
  "credential.helper="
  "protocol.allow=never"
  "gpg.program=false"
  "gpg.openpgp.program=false"
  "gpg.x509.program=false"
  "gpg.ssh.program=false"
  "log.showSignature=false"
  "commit.gpgSign=false"
  "tag.gpgSign=false"
  "sequence.editor=true"
  "user.name=kuso-incident-agent"
  "user.email=incident-agent@kuso.local"
)
export GIT_CONFIG_COUNT="${#overrides[@]}"
for i in "${!overrides[@]}"; do
  export "GIT_CONFIG_KEY_${i}=${overrides[$i]%%=*}"
  export "GIT_CONFIG_VALUE_${i}=${overrides[$i]#*=}"
done

# Inside a repository, refuse to run if its config names anything beyond
# what clone/checkout write. --no-includes lists include.path itself
# instead of following it, so includes are refused too.
if "$real" rev-parse --git-dir >/dev/null 2>&1; then
  if ! keys="$("$real" config --local --no-includes --name-only --list -z 2>/dev/null | tr '\0' '\n')"; then
    echo "git: could not read this repository's config; refusing" >&2
    exit 2
  fi
  while IFS= read -r key; do
    [ -n "$key" ] || continue
    case "$key" in
      core.repositoryformatversion|core.filemode|core.bare|core.logallrefupdates|\
      core.ignorecase|core.precomposeunicode|core.symlinks|\
      remote.origin.url|remote.origin.fetch|\
      branch.*.remote|branch.*.merge) ;;
      *)
        echo "git: this repository's config sets '${key}', which the incident agent does not allow; refusing" >&2
        exit 2
        ;;
    esac
  done <<<"$keys"
  if worktree="$("$real" rev-parse --show-toplevel 2>/dev/null)" && [ -n "$worktree" ]; then
    if ! nested="$(find "$worktree" -mindepth 2 -name .git -print -quit)" || [ -n "$nested" ]; then
      echo "git: this checkout holds another repository (${nested:-unreadable directory}), which the incident agent does not allow; refusing" >&2
      exit 2
    fi
  fi
fi

refuse() {
  echo "git: $1 is not allowed in the incident agent" >&2
  exit 2
}

history_opts='-p|-u|--patch|-s|--no-patch|-U[0-9]+|--unified=[0-9]+|--stat(=[0-9,]+)?|--numstat|--shortstat|--summary|--name-only|--name-status|--raw|-z|--check|--exit-code|--quiet|-q|-w|-b|--ignore-(all-space|space-change|space-at-eol|blank-lines|cr-at-eol)|--word-diff(=[a-z]+)?|--color(=[a-z]+)?|--no-color|--minimal|--patience|--histogram|--diff-filter=[A-Za-z]+|-M|-C|--find-renames|--no-renames|--no-ext-diff|--no-textconv|--no-prefix|--full-index|--binary|-a|--text|-R|--relative|-S.*|-G.*'
log_opts="$history_opts"'|-[0-9]+|-n[0-9]*|--max-count=[0-9]+|--skip=[0-9]+|--oneline|--(format|pretty)(=.*)?|--date=.*|--abbrev-commit|--abbrev=[0-9]+|--graph|--decorate(=[a-z]+)?|--no-decorate|--all|--branches|--tags|--remotes|--merges|--no-merges|--first-parent|--reverse|--follow|--full-history|--(since|until|after|before|author|committer|grep)=.*|-i|-E|-F|-L.+|-m|-c|--cc'

# opts_for prints the pattern of allowed options, or fails for a
# subcommand the agent's tool allowlist does not offer: those calls come
# from Claude Code itself and from the entrypoint.
opts_for() {
  case "$1" in
    diff) printf '%s' "$history_opts|--cached|--staged|--merge-base" ;;
    log|show) printf '%s' "$log_opts" ;;
    status) printf '%s' '-s|-b|-sb|--short|--branch|--long|--porcelain(=v?[12])?|-z|-v|-u(no|normal|all)?|--untracked-files(=[a-z]+)?|--ignored(=[a-z]+)?|--show-stash|--ahead-behind|--no-ahead-behind|--no-renames' ;;
    add) printf '%s' '-A|--all|-u|--update|-v|--verbose|-n|--dry-run|-f|--force|-N|--intent-to-add' ;;
    commit) printf '%s' '-[aqvsn]+|-[aqvsn]*m.*|--message(=.*)?|--all|--quiet|--verbose|--signoff|--no-verify|--dry-run|--amend|--no-edit|--allow-empty|--no-gpg-sign' ;;
    *) return 1 ;;
  esac
}

sub_index=$((globals + 1))
sub="${!sub_index:-}"
if opts="$(opts_for "$sub")"; then
  top=""
  [ "$sub" != diff ] || top="$("$real" rev-parse --show-toplevel 2>/dev/null)" \
    || refuse "diff outside a repository"
  for arg in "${@:$((sub_index + 1))}"; do
    # Arguments after "--" are checked too: `commit -m -- --file=x` makes
    # "--" the message and --file an option.
    if [ "$arg" != "--" ] && [[ "$arg" == -* ]] && ! [[ "$arg" =~ ^($opts)$ ]]; then
      refuse "$sub option ${arg%%=*}"
    fi
    # `git diff A B` turns into --no-index by itself when either path is
    # outside the repository.
    if [ "$sub" = diff ]; then
      case "$arg" in
        ..|../*|*/..|*/../*) refuse "diff path '$arg' (give it from the current directory, without '..')" ;;
        "$top"|"$top"/*) ;;
        /*) refuse "diff path '$arg' outside the repository" ;;
      esac
    fi
  done
fi

exec "$real" "$@"
