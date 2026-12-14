#!/usr/bin/env bash
# Print the Workers to deploy as a JSON array of bot names, e.g. ["xvideo"].
#
#   deploy-targets.sh --since <sha>   bots changed since <sha>, plus bots that
#                                     depend on a changed workspace package
#   deploy-targets.sh --bots all      every bot
#   deploy-targets.sh --bots "a b"    the named bots (manual dispatch)
#
# Everything is deployed when the base is unknown (first push, force push) or
# when a change could affect every bot: the lockfile, the deploy workflow, or
# this script.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

all_bots() { for d in bots/*/wrangler.toml; do basename "$(dirname "$d")"; done; }

to_json() { python3 -c 'import json,sys; print(json.dumps(sorted(set(sys.stdin.read().split()))))'; }

usage() { echo 'usage: deploy-targets.sh --since <sha> | --bots all|"bot ..."' >&2; exit 2; }
[ $# -eq 2 ] || usage
mode="$1" arg="$2"

case "$mode" in
  --bots)
    if [ "$arg" = all ]; then
      all_bots | to_json
      exit
    fi
    names="${arg//,/ }"
    [ -n "${names// /}" ] || { echo "no bot named" >&2; exit 1; }
    for b in $names; do
      [ -f "bots/$b/wrangler.toml" ] || { echo "unknown bot: $b" >&2; exit 1; }
      echo "$b"
    done | to_json
    exit
    ;;
  --since)
    if ! git cat-file -e "$arg^{commit}" 2>/dev/null; then
      echo "base $arg not in history (new branch or force push): deploy all" >&2
      all_bots | to_json
      exit
    fi
    base="$arg"
    ;;
  *) usage ;;
esac

if git diff --name-only "$base" HEAD |
  grep -qxE 'pnpm-lock\.yaml|\.github/workflows/deploy-workers\.yml|\.github/scripts/deploy-targets\.sh'; then
  echo "lockfile or deploy tooling changed: deploy all" >&2
  all_bots | to_json
  exit
fi

# "...[base]" = workspace packages changed since base, plus their dependents.
pnpm --filter "...[$base]" ls --depth -1 --json |
  python3 -c '
import json, os, sys
root = os.getcwd()
for p in json.load(sys.stdin):
    rel = os.path.relpath(p["path"], root)
    if rel.startswith("bots/") and os.path.isfile(os.path.join(rel, "wrangler.toml")):
        print(rel.split("/")[1])
' | to_json
