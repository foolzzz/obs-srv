#!/bin/sh
# Smoke run of the replay harness against the sample vault in both modes.
# Usage: tools/replay/smoke.sh [model]   (default model: haiku)
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
model=${1:-haiku}

cd "$root"
go build -o "$work/obs-srv" ./cmd/obs-srv
go build -o "$work/bin/obs-cli" ./cmd/obs-cli
go build -o "$work/replay" ./tools/replay

# Pristine vault: the sample vault as a git repository.
cp -R testdata/vault "$work/vault"
git -C "$work/vault" init -q
git -C "$work/vault" add -A
git -C "$work/vault" -c user.name=seed -c user.email=seed@example.com commit -q -m seed

# One caller with a fresh token.
"$work/obs-srv" gen-token > "$work/gen.txt"
sed -n 's/^token: *//p' "$work/gen.txt" > "$work/token"
hash=$(sed -n 's/^sha256: *//p' "$work/gen.txt")
cat > "$work/config.yaml" <<YAML
callers:
  - name: replay
    token_sha256: "$hash"
YAML

"$work/replay" \
  --tasks tools/replay/testdata/tasks.example.yaml \
  --vault "$work/vault" \
  --obs-srv-bin "$work/obs-srv" --obs-cli-bin "$work/bin/obs-cli" \
  --config "$work/config.yaml" --token-file "$work/token" \
  --skill skills/obs-cli/SKILL.md \
  --model "$model" --out "${OUT:-local/replay/smoke}"
