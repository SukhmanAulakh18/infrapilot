#!/usr/bin/env bash
# Starts a token-free sandbox: open the console, pick a person, no set-up.
# The server makes its own throwaway keys and sample data (DEMO_MODE=1), and
# refuses to start next to a real database or key. Nothing reaches Kafka,
# Elasticsearch or Redis. Ctrl-C stops it and everything is forgotten.
#   scripts/sandbox.sh            http://127.0.0.1:8080/console/
#   PORT=9000 scripts/sandbox.sh  another port
set -euo pipefail
cd "$(dirname "$0")/.."
PORT="${PORT:-8080}"
DIR="$(mktemp -d)"
go build -o "$DIR/infrapilot" ./cmd/infrapilot
env -i PATH="$PATH" DEMO_MODE=1 LISTEN_ADDR="127.0.0.1:$PORT" METRICS_ADDR="127.0.0.1:$((PORT + 1010))" "$DIR/infrapilot" >"$DIR/server.log" 2>&1 &
PID=$!
trap 'kill $PID 2>/dev/null; rm -rf "$DIR"' EXIT
for _ in $(seq 1 50); do curl -sf -o /dev/null "http://127.0.0.1:$PORT/demo/personas" && break; sleep 0.2; done
curl -sf -o /dev/null "http://127.0.0.1:$PORT/demo/personas" || { echo "server did not start:"; cat "$DIR/server.log"; exit 1; }
echo
echo "Sandbox running: http://127.0.0.1:$PORT/console/"
echo "Pick a person on the sign-in page (no token). Switch person from the bar at the top. Ctrl-C to stop."
wait $PID
