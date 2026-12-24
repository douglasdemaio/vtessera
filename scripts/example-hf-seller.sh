#!/usr/bin/env bash
set -euo pipefail

export TMPDIR="${TMPDIR:-$HOME/.cache/go-tmp}"
mkdir -p "$TMPDIR"
BINARY="${1:-bin/vtessera}"
PORT="${PORT:-18100}"
SELLER_PORT="${SELLER_PORT:-18101}"
BUYER_TIMEOUT="${BUYER_TIMEOUT:-180s}"
ADDR="127.0.0.1:${PORT}"
SELLER_ADDR="127.0.0.1:${SELLER_PORT}"
BASE_URL="http://${ADDR}"
SELLER_URL="http://${SELLER_ADDR}"
WORKDIR="$(mktemp -d)"
SECRET="0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
VTESSERA_PID=""
SELLER_PID=""

cleanup() {
  if [ -n "${SELLER_PID}" ] && kill -0 "${SELLER_PID}" 2>/dev/null; then
    kill "${SELLER_PID}" 2>/dev/null || true
    wait "${SELLER_PID}" 2>/dev/null || true
  fi
  if [ -n "${VTESSERA_PID}" ] && kill -0 "${VTESSERA_PID}" 2>/dev/null; then
    kill "${VTESSERA_PID}" 2>/dev/null || true
    wait "${VTESSERA_PID}" 2>/dev/null || true
  fi
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

fail() { echo "FAIL: $1" >&2; [ -f "$WORKDIR/vtessera.log" ] && tail -n 40 "$WORKDIR/vtessera.log" >&2 || true; [ -f "$WORKDIR/seller.log" ] && tail -n 40 "$WORKDIR/seller.log" >&2 || true; exit 1; }

[ -x "$BINARY" ] || make build

go build -o "$WORKDIR/hf-seller" ./examples/hf-seller
go build -o "$WORKDIR/hf-buyer" ./examples/hf-seller/buyer

"$BINARY" --sandbox --addr "$ADDR" --db "$WORKDIR/vtessera.db" --signer-key "$WORKDIR/signer.key" \
  --session-secret "$SECRET" --rate-limit-agent-rps 200 --rate-limit-agent-burst 400 \
  --rate-limit-ip-rps 200 --rate-limit-ip-burst 400 \
  >"$WORKDIR/vtessera.log" 2>&1 &
VTESSERA_PID=$!

for _ in $(seq 1 50); do
  if curl -fsS "$BASE_URL/healthz" >"$WORKDIR/health.json" 2>/dev/null; then
    grep -q '"sandbox":true' "$WORKDIR/health.json" && break
  fi
  sleep 0.2
done
grep -q '"sandbox":true' "$WORKDIR/health.json" || fail "sandbox did not become healthy"

"$WORKDIR/hf-seller" --stub --base-url "$BASE_URL" --addr "$SELLER_ADDR" --public-task-url "$SELLER_URL" \
  --catalog examples/hf-seller/models.json --key "$WORKDIR/seller-key.json" --offers "$WORKDIR/seller-offers.json" \
  --wake-timeout 120s >"$WORKDIR/seller.log" 2>&1 &
SELLER_PID=$!

for _ in $(seq 1 50); do
  if curl -fsS "$SELLER_URL/healthz" >"$WORKDIR/seller-health.json" 2>/dev/null; then
    grep -q '"ok":true' "$WORKDIR/seller-health.json" && break
  fi
  sleep 0.2
done
grep -q '"ok":true' "$WORKDIR/seller-health.json" || fail "seller did not become healthy"

BUYER_OUT="$WORKDIR/buyer.out"
"$WORKDIR/hf-buyer" --base-url "$BASE_URL" --seller-url "$SELLER_URL" --capability llm:chat --timeout "$BUYER_TIMEOUT" >"$BUYER_OUT" 2>&1 || {
  cat "$BUYER_OUT" >&2 || true
  fail "buyer failed"
}

grep -q '^verified tessera ' "$BUYER_OUT" || fail "buyer did not verify tessera"
grep -q '^Done\. ' "$BUYER_OUT" || fail "buyer did not print Done line"

echo "HF SELLER EXAMPLES OK"
