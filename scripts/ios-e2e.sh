#!/bin/bash
# End-to-end iOS tests: a real psmithd on a fresh database, and the iOS test
# target's E2E tests (which skip without it) run against it in the simulator.
# The simulator reaches the Mac's localhost directly.
#
#   scripts/ios-e2e.sh [xcodebuild -only-testing filter ...]
#
# With no filter it runs every *E2ETests class in the iOS test target.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
PGHOST=${PGTESTDB_HOST:-localhost}; PGPORT=${PGTESTDB_PORT:-5433}
PGUSER=${PGTESTDB_USER:-clark}; PGPASS=${PGTESTDB_PASSWORD:-clark}
DB="psmith_ios_e2e_$(date +%s)"
DSN="postgres://$PGUSER:$PGPASS@$PGHOST:$PGPORT/$DB?sslmode=disable"
PORT=${PSMITH_E2E_PORT:-18091}
if [ $# -gt 0 ]; then
	FILTERS=("$@")
else
	FILTERS=()
	for f in clients/psmithd-ios/PsmithiOSSnapshotTests/*E2ETests.swift; do
		FILTERS+=("PsmithiOSSnapshotTests/$(basename "$f" .swift)")
	done
fi
ONLY=()
for f in "${FILTERS[@]}"; do ONLY+=("-only-testing:$f"); done
SIM=${IOS_SIMULATOR:-iPhone 17 Pro}
ADMIN_PASSWORD=admin-password-not-secret

LLM_PORT=${PSMITH_E2E_LLM_PORT:-19099}
AUTH_PORT=${PSMITH_E2E_AUTH_PORT:-19201}
AGE_PORT=${PSMITH_E2E_AGE_PORT:-19202}

cleanup() {
	[ -n "${PID:-}" ] && kill "$PID" 2>/dev/null || true
	[ -n "${LLM_PID:-}" ] && kill "$LLM_PID" 2>/dev/null || true
	[ -n "${AUTH_PID:-}" ] && kill "$AUTH_PID" 2>/dev/null || true
	[ -n "${AGE_PID:-}" ] && kill "$AGE_PID" 2>/dev/null || true
	docker exec clark-postgres psql -U "$PGUSER" -d "${PGTESTDB_DB:-clark}" -qc "DROP DATABASE IF EXISTS \"$DB\" WITH (FORCE)" >/dev/null 2>&1 || true
}
trap cleanup EXIT

docker exec clark-postgres psql -U "$PGUSER" -d "${PGTESTDB_DB:-clark}" -qc "CREATE DATABASE \"$DB\""
goose -dir db/migrations postgres "$DSN" up >/dev/null
go build -o bin/psmithd-test ./cmd/psmithd
# The demo seeder's fake OpenAI-compatible model, streaming word by word with
# a delay, so tests can watch a reply arrive.
go build -o bin/demo-seed-test ./cmd/demo-seed
bin/demo-seed-test -llm-only -llm-port "$LLM_PORT" -chunk-delay "${PSMITH_E2E_CHUNK_DELAY:-80ms}" \
	-slow-start "${PSMITH_E2E_SLOW_START:-4s}" >"${TMPDIR:-/tmp}/psmith-ios-e2e-llm.log" 2>&1 &
LLM_PID=$!
# Stand-ins for OpenRouter's and ChatGPT's sign-in, which psmithd uses in
# place of the real ones. The sign-in tests steer it through /control.
go build -o bin/fake-provider-auth-test ./cmd/fake-provider-auth
bin/fake-provider-auth-test -addr "127.0.0.1:$AUTH_PORT" >"${TMPDIR:-/tmp}/psmith-ios-e2e-auth.log" 2>&1 &
AUTH_PID=$!
for _ in $(seq 1 100); do nc -z 127.0.0.1 "$AUTH_PORT" 2>/dev/null && break; sleep 0.1; done
nc -z 127.0.0.1 "$AUTH_PORT" || { echo "fake-provider-auth did not start"; cat "${TMPDIR:-/tmp}/psmith-ios-e2e-auth.log"; exit 1; }
# Moves a conversation's replies into the past, so a test can watch a prompt
# cache's five minutes run out in seconds. The tests run in the simulator and
# can't reach the database; this does it for them, one fixed statement, with
# both inputs checked. GET /age?conversation=<uuid>&seconds=<n>.
python3 - "$AGE_PORT" "$PGUSER" "$DB" >"${TMPDIR:-/tmp}/psmith-ios-e2e-age.log" 2>&1 <<'PY' &
import re, subprocess, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import parse_qs, urlparse

port, user, db = int(sys.argv[1]), sys.argv[2], sys.argv[3]
UUID = re.compile(r"^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$")

class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urlparse(self.path)
        q = parse_qs(url.query)
        conv = q.get("conversation", [""])[0]
        secs = q.get("seconds", [""])[0]
        if url.path != "/age" or not UUID.match(conv) or not re.match(r"^[0-9]{1,6}$", secs):
            self.send_response(400); self.end_headers(); return
        sql = (
            f"UPDATE messages SET created_at = created_at - interval '{secs} seconds' "
            f"WHERE context_id IN (SELECT id FROM contexts WHERE conversation_id = '{conv}'); "
            f"UPDATE stream_runs SET started_at = started_at - interval '{secs} seconds' "
            f"WHERE conversation_id = '{conv}';"
        )
        r = subprocess.run(["docker", "exec", "clark-postgres", "psql", "-U", user, "-d", db, "-v", "ON_ERROR_STOP=1", "-qc", sql],
                           capture_output=True, text=True)
        self.send_response(200 if r.returncode == 0 else 500)
        self.end_headers()
        self.wfile.write((r.stdout + r.stderr).encode())

HTTPServer(("127.0.0.1", port), Handler).serve_forever()
PY
AGE_PID=$!
for _ in $(seq 1 100); do nc -z 127.0.0.1 "$AGE_PORT" 2>/dev/null && break; sleep 0.1; done
nc -z 127.0.0.1 "$AGE_PORT" || { echo "the aging helper did not start"; cat "${TMPDIR:-/tmp}/psmith-ios-e2e-age.log"; exit 1; }
PSMITH_DSN="$DSN" PSMITH_ADDR="127.0.0.1:$PORT" PSMITH_BOOTSTRAP_ADMIN_USERNAME=admin \
	PSMITH_BOOTSTRAP_ADMIN_PASSWORD="$ADMIN_PASSWORD" PSMITH_CATALOG_REFRESH_INTERVAL=0 \
	PSMITH_PROVIDER_AUTH_BASE="http://127.0.0.1:$AUTH_PORT" \
	bin/psmithd-test >"${TMPDIR:-/tmp}/psmith-ios-e2e.log" 2>&1 &
PID=$!
for _ in $(seq 1 100); do nc -z 127.0.0.1 "$PORT" 2>/dev/null && break; sleep 0.1; done
nc -z 127.0.0.1 "$PORT" || { echo "psmithd did not start"; cat "${TMPDIR:-/tmp}/psmith-ios-e2e.log"; exit 1; }

# A test app left over from the previous run makes the simulator refuse the
# next launch ("Busy"), and old timelines could pass for this run's.
# Boot the device xcodebuild will pick (the newest runtime's "$SIM") and wait
# for it to finish: launching into a half-booted simulator fails as "Busy".
UDID=$(xcrun simctl list devices available -j | python3 -c '
import json, sys
name = sys.argv[1]
devs = json.load(sys.stdin)["devices"]
best = None
for rt, ds in devs.items():
    if "iOS" not in rt:
        continue
    for d in ds:
        if d["name"] == name and (best is None or rt > best[0]):
            best = (rt, d["udid"])
print(best[1] if best else "")' "$SIM")
xcrun simctl terminate "$UDID" dev.jdpedrie.PsmithiOS >/dev/null 2>&1 || true
xcrun simctl boot "$UDID" >/dev/null 2>&1 || true
xcrun simctl bootstatus "$UDID" -b >/dev/null
OUT="${PSMITH_E2E_OUT:-${TMPDIR:-/tmp}/psmith-ios-e2e}"
rm -rf "$OUT/e2e"

TEST_RUNNER_PSMITH_E2E_URL="http://127.0.0.1:$PORT" TEST_RUNNER_PSMITH_E2E_USER=admin \
TEST_RUNNER_PSMITH_E2E_PASSWORD="$ADMIN_PASSWORD" \
TEST_RUNNER_PSMITH_E2E_LLM="http://127.0.0.1:$LLM_PORT/v1" \
TEST_RUNNER_PSMITH_E2E_PROVIDER_AUTH="http://127.0.0.1:$AUTH_PORT" \
TEST_RUNNER_PSMITH_E2E_AGE="http://127.0.0.1:$AGE_PORT" \
TEST_RUNNER_PSMITH_SNAP_OUT="$OUT" \
xcodebuild test \
	-project clients/psmithd-ios/PsmithiOS.xcodeproj -scheme PsmithiOS \
	-destination "platform=iOS Simulator,id=$UDID" \
	-derivedDataPath clients/psmithd-ios/.build \
	"${ONLY[@]}"
