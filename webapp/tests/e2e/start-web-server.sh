#!/usr/bin/env bash
set -euo pipefail

tmp="$(mktemp -d)"
server_pid=""
server_log="$tmp/server.log"

cleanup() {
  if [ -n "$server_pid" ]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT INT TERM

go run ./cmd/graphdb exec "$tmp/graph.db" \
  'CREATE (:Person {name:"Alice", age:30})' >/dev/null
go run ./cmd/graphdb serve "$tmp/graph.db" \
  --port 0 --web --web-port 18080 >"$server_log" 2>&1 &
server_pid=$!

for _ in $(seq 1 120); do
  if curl --fail --silent http://127.0.0.1:18080/ >/dev/null; then
    wait "$server_pid"
    exit $?
  fi
  if ! kill -0 "$server_pid" 2>/dev/null; then
    cat "$server_log" >&2
    wait "$server_pid"
    exit 1
  fi
  sleep 0.25
done

cat "$server_log" >&2
echo 'web server did not become ready' >&2
exit 1
