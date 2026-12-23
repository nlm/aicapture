#!/usr/bin/env bash
# Checks that aicapture can read the latest releases of the agents that bring
# their own TLS library. Downloads them (some 300 MB) to a temporary directory,
# which takes up to 1 GB, and doesn't run them.
set -euo pipefail
cd "$(dirname "$0")/.."

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

get() { curl -fsSL --retry 3 --max-time 300 "$@"; }

npm_latest() { get "https://registry.npmjs.org/$1/latest" | jq -er .version; }

# extract NAME VERSION URL: keeps the archive's largest file, the program.
extract() {
  mkdir "$dir/$1"
  get "$3" | tar -xz -C "$dir/$1"
  local program
  program=$(find "$dir/$1" -type f -printf '%s %p\n' | sort -n | tail -1 | cut -d' ' -f2-)
  mv "$program" "$dir/$1-$2"
  rm -rf "${dir:?}/$1"
}

claude() {
  local v
  v=$(npm_latest @anthropic-ai/claude-code-linux-x64)
  extract claude "$v" "https://registry.npmjs.org/@anthropic-ai/claude-code-linux-x64/-/claude-code-linux-x64-$v.tgz"
}

codex() {
  local v
  v=$(npm_latest @openai/codex)
  extract codex "$v" "https://registry.npmjs.org/@openai/codex/-/codex-$v-linux-x64.tgz"
}

opencode() {
  local repo=https://github.com/anomalyco/opencode v
  # The repository also has releases of other programs, so look for a v tag.
  v=$(git ls-remote --tags --refs "$repo" 'v[0-9]*' | sed -nE 's#.*refs/tags/v([0-9]+\.[0-9]+\.[0-9]+)$#\1#p' | sort -V | tail -1)
  extract opencode "$v" "$repo/releases/download/v$v/opencode-linux-x64.tar.gz"
}

pids=()
for agent in claude codex opencode; do
  "$agent" &
  pids+=($!)
done
status=0
for pid in "${pids[@]}"; do
  wait "$pid" || { echo "FAIL a download failed" >&2; status=1; }
done

go build -o "$dir/checktls" ./internal/tools/checktls
(cd "$dir" && ./checktls claude-* codex-* opencode-*) || status=1
exit "$status"
