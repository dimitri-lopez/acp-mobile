#!/usr/bin/env bash
# Hermetic acp-mobile integration suite. Builds acp-mobile + fakemux, starts
# the fake sessions and one private app instance (own XDG_RUNTIME_DIR, state,
# local-only), runs the puppeteer tests, and tears everything down.
#
# One command:  testing/run-e2e.sh
# Never touches the user's real sessions, Emacs daemon, or ~/.hermes/state.db.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
JSD="$HOME/.hermes/cache/scratch/jsd"
CHROMIUM="/nix/store/66fwidpz045aq5s9szdkg7znc4skgdwx-chromium-143.0.7499.169/bin/chromium"
SHOTS="$HOME/.hermes/cache/scratch/p2-tests-shots"

# A free port, starting at 8110.
port=8110
while ss -ltn 2>/dev/null | grep -q ":$port "; do port=$((port + 1)); done

TMP="$(mktemp -d "${TMPDIR:-/tmp}/acp-mobile-p2-tests.XXXXXX")"
RUNTIME="$TMP/runtime"
STATE="$TMP/state"
mkdir -p "$RUNTIME" "$STATE" "$SHOTS" "$TMP/omp-none"
touch "$TMP/projects.md"

export XDG_RUNTIME_DIR="$RUNTIME"
export ACP_MOBILE_STATE_DIR="$STATE"
export ACP_MOBILE_LOCAL_ONLY=1
export ACP_MOBILE_DEV_WEB="$ROOT/web"
export ACP_MOBILE_HERMES_DB="$TMP/empty-state.db"   # absent → history stays off the real DB
export ACP_MOBILE_OMP_DIRS="$TMP/omp-none"
export ACP_MOBILE_PROJECTS_MD="$TMP/projects.md"
export ACP_MOBILE_USAGE=0

# Throwaway Emacs daemon for the escape-hatch stop sheet (T45). A private
# $TMP (0700) is required: Emacs refuses a world-writable socket dir. The
# app reaches it through EMACS_SOCKET_NAME; the restart command is a no-op
# so a test can never restart a real daemon.
EMACS_SOCKET="$TMP/emacs.sock"
emacs -Q --daemon="$EMACS_SOCKET" --eval '(progn (require (quote org)) (load "/home/dimitril/.config/doom/lisp/phone-window.el" nil t))' >"$TMP/emacs.log" 2>&1
export EMACS_SOCKET_NAME="$EMACS_SOCKET"
export ACP_MOBILE_RESTART_EMACS_CMD=true

BIN="$TMP/acp-mobile-bin"
FAKEMUX="$TMP/fakemux"
EMPTYDB="$TMP/emptydb"
PIDS=()

cleanup() {
  for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
  if [ -n "${EMACS_SOCKET_NAME:-}" ]; then emacsclient -s "$EMACS_SOCKET_NAME" -e '(kill-emacs)' 2>/dev/null || true; fi
  sleep 0.2
  rm -rf "$TMP"
}
trap cleanup EXIT

echo "== build =="
nix shell nixpkgs#go -c sh -c "CGO_ENABLED=0 go build -o '$BIN' . && CGO_ENABLED=0 go build -o '$FAKEMUX' ./testing/fakemux && CGO_ENABLED=0 go build -o '$EMPTYDB' ./testing/emptydb"
# An empty Hermes-shaped DB: history/usage answer empty instead of 503.
"$EMPTYDB" "$TMP/empty-state.db"
# Keep the usage alert push off: a missing ntfy topic makes ntfySend a no-op
# (the provider fetches still run read-only and answer into the empty DB).
printf '{"ntfyTopicFile":"%s/ntfy-topic","ntfyServer":"http://127.0.0.1:9"}\n' "$TMP" >"$STATE/config.json"

echo "== fakemux =="
start_fakemux() {
  local name="$1"; shift
  "$FAKEMUX" -dir "$RUNTIME/acp-multiplex" "$@" >"$TMP/fakemux-$name.log" 2>&1 &
  PIDS+=($!)
}
start_fakemux long   -scenario "$ROOT/testing/fixtures/long-thread.jsonl"
start_fakemux short  -scenario "$ROOT/testing/fixtures/short-idle.jsonl"
start_fakemux busy   -scenario "$ROOT/testing/fixtures/no-turn-end.jsonl" -stale
start_fakemux stream -scenario "$ROOT/testing/fixtures/streaming.jsonl" -stream "$ROOT/testing/fixtures/streaming-live.jsonl" -stream-ms 300

echo "== app =="
"$BIN" --test-mode "$port" >"$TMP/app.log" 2>&1 &
APP_PID=$!
PIDS+=("$APP_PID")

# Wait for the authkey, then for the HTTP listener.
for _ in $(seq 1 100); do [ -s "$STATE/authkey" ] && break; sleep 0.1; done
AUTHKEY="$(tr -d '\n' < "$STATE/authkey")"
for _ in $(seq 1 100); do curl -s -o /dev/null "http://127.0.0.1:$port/" && break; sleep 0.2; done

# Let fakemux sockets register and the first probe settle.
sleep 0.5

MANIFEST="$TMP/manifest.json"
# fakemux pids are PIDS[0..3] (the app is PIDS[4]).
printf '{"port":%s,"base":"http://127.0.0.1:%s","authkey":"%s","shotsDir":"%s","sessions":{' "$port" "$port" "$AUTHKEY" "$SHOTS" >"$MANIFEST"
printf '"long":{"pid":%s,"ctl":"%s/acp-multiplex/%s.ctl"},"short":{"pid":%s,"ctl":"%s/acp-multiplex/%s.ctl"},"busy":{"pid":%s,"ctl":"%s/acp-multiplex/%s.ctl"},"stream":{"pid":%s,"ctl":"%s/acp-multiplex/%s.ctl"}}' \
  "${PIDS[0]}" "$RUNTIME" "${PIDS[0]}" "${PIDS[1]}" "$RUNTIME" "${PIDS[1]}" "${PIDS[2]}" "$RUNTIME" "${PIDS[2]}" "${PIDS[3]}" "$RUNTIME" "${PIDS[3]}" >>"$MANIFEST"
printf '}\n' >>"$MANIFEST"

echo "== run tests (port $port) =="
export ACP_E2E_MANIFEST="$MANIFEST"
export ACP_E2E_CHROMIUM="$CHROMIUM"
export ACP_E2E_NODE_PATH="$JSD/node_modules"
nix shell nixpkgs#nodejs -c node "$ROOT/testing/e2e/run.js"
