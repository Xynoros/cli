#!/usr/bin/env bash
# test-keycloak-live.sh — the launcher's live tests, against a real Keycloak:
# every test of internal/launcher whose name ends in Live, which liveKeycloak
# (internal/launcher/identitysync_live_test.go) holds the live tests to.
#
# The Keycloak is one of the run's own, from the image the launcher runs
# (internal/launcher/scripts/keycloak-image.sh), with an admin password made
# for the run. It is removed by name when the run ends, however it ends.
#
# It fails when a live test fails, when one is skipped, and when none ran.
# Go runs on this machine, with the SDK's modules in its cache or on GOPROXY.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
cd "$ROOT"
source "$ROOT/build-tools/container-runtime.sh"
RT="$(detect_container_runtime)"
image="$(sh internal/launcher/scripts/keycloak-image.sh)"

pulls=0
until "$RT" image pull "$image"; do
  pulls=$((pulls + 1))
  [[ "$pulls" -lt 4 ]] || { echo "$image could not be pulled, asked $pulls times" >&2; exit 1; }
  sleep $((pulls * 10))
done

keycloak="xynolog-live-keycloak-$$"
said="$(mktemp)"
remove() {
  "$RT" stop "$keycloak" >/dev/null 2>&1 || true
  "$RT" rm "$keycloak" >/dev/null 2>&1 || true
  rm -f "$said"
}
trap remove EXIT
fail() {
  echo "Keycloak's log:" >&2
  "$RT" logs "$keycloak" 2>&1 | tail -n 200 >&2
  echo "$1" >&2
  exit 1
}

port="$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')"
KC_BOOTSTRAP_ADMIN_PASSWORD="$(python3 -c 'import secrets; print(secrets.token_hex(16))')"
export KC_BOOTSTRAP_ADMIN_PASSWORD
export XYNOLOG_LIVE_KEYCLOAK="http://127.0.0.1:$port"

# The password is handed on from this process's environment, not written on the
# command line.
"$RT" run --detach --name "$keycloak" --memory 2g --publish "127.0.0.1:$port:8080" \
  --env KC_BOOTSTRAP_ADMIN_USERNAME=admin --env KC_BOOTSTRAP_ADMIN_PASSWORD \
  "$image" start-dev >/dev/null

deadline=$((SECONDS + 180))
until curl --fail --silent --max-time 5 --output /dev/null "$XYNOLOG_LIVE_KEYCLOAK/realms/master"; do
  [[ "$SECONDS" -lt "$deadline" ]] || fail "Keycloak did not answer within three minutes"
  sleep 1
done

go test -count=1 -timeout 10m -v -run 'Live$' ./internal/launcher | tee "$said" || fail "A live test failed"
if grep -E '^ *--- SKIP: ' "$said" >&2; then fail "A live test was skipped"; fi
grep -q '^--- PASS: ' "$said" || fail "No live test ran"
