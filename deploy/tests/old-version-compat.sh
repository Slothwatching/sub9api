#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
baseline=2d5892593c94f9168ce7d60b932889c306bc8a87
scratch=$(mktemp -d)
container_id=''
cleanup() {
  if [[ -n "$container_id" ]]; then docker rm -f "$container_id" >/dev/null; fi
  rm -rf "$scratch"
}
trap cleanup EXIT
mkdir -p "$scratch/new"
old_cache="${COMPAT_OLD_CHECK_CACHE:-}"
if [[ -n "$old_cache" && -x "$old_cache" ]]; then
  old_bin="$old_cache"
else
  mkdir -p "$scratch/old"
  git archive "$baseline" backend | tar -x -C "$scratch/old"
  mkdir -p "$scratch/old/backend/cmd/compatcheck"
  cp "$root/deploy/compatcheck/main.go" "$scratch/old/backend/cmd/compatcheck/main.go"
  (cd "$scratch/old/backend" && go build -trimpath -o "$scratch/old-check" ./cmd/compatcheck)
  old_bin="$scratch/old-check"
  if [[ -n "$old_cache" ]]; then
    mkdir -p "$(dirname "$old_cache")"
    cp "$scratch/old-check" "${old_cache}.tmp.$$"
    chmod +x "${old_cache}.tmp.$$"
    mv "${old_cache}.tmp.$$" "$old_cache"
  fi
fi
git archive HEAD backend | tar -x -C "$scratch/new"
mkdir -p "$scratch/new/backend/cmd/compatcheck"
cp "$root/deploy/compatcheck/main.go" "$scratch/new/backend/cmd/compatcheck/main.go"
(cd "$scratch/new/backend" && go build -trimpath -o "$scratch/new-check" ./cmd/compatcheck)
new_bin="$scratch/new-check"
container_id=$(docker run -d --rm -e POSTGRES_PASSWORD=compat-local-only -p 127.0.0.1::5432 postgres:18-alpine)
ready=false
for attempt in $(seq 1 60); do
  # The entrypoint's temporary initialization server accepts only Unix sockets.
  if docker exec "$container_id" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then
    ready=true
    break
  fi
  sleep 1
done
if [[ "$ready" != true ]]; then
  docker logs "$container_id" >&2
  exit 1
fi
port=$(docker port "$container_id" 5432/tcp | sed 's/.*://')
export COMPAT_DATABASE_URL="postgres://postgres:compat-local-only@127.0.0.1:$port/postgres?sslmode=disable"
"$old_bin" baseline
"$new_bin" upgrade
"$old_bin" rollback
"$new_bin" reupgrade
