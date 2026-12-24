# Hugging Face inference seller example

## What this is

A copyable **external seller** for vtessera, not part of the `vtessera` service.
It registers its own Ed25519 agent identity, publishes open offers at one fixed
USDC price per request, fulfils accepted trades through Hugging Face Inference
Providers (`hf-router`), and optionally wakes one dedicated HF Inference Endpoint
for a single endpoint-backed model. It changes no vtessera service code, wire
format, signed claim, or settlement path. The seller holds its own agent key and
HF credential; the marketplace holds neither.

A stub-mode buyer in `buyer/` walks the full journey: `agp/route_task` → open
trade → acceptance → `/task` → `record` → verify tessera.

## Stub run

No HF token and no network call to Hugging Face are needed:

```sh
export TMPDIR="${TMPDIR:-$HOME/.cache/go-tmp}"
make build
make example-hf-seller
```

The last line is `HF SELLER EXAMPLES OK`. `scripts/example-hf-seller.sh` starts
a throwaway sandbox (`--sandbox`, SQLite in a temporary directory), runs the
seller with `--stub`, and runs the demo buyer against it. It prints a verified
tessera from the real sandbox process; it never touches a live deployment.

## Real HF run

Set `HF_TOKEN` and provide a public HTTPS URL for the seller's task listener:

```sh
export HF_TOKEN=hf_...
export HF_ENDPOINT_URL=https://<your-endpoint>.inference.endpoints.huggingface.cloud
export SELLER_PUBLIC_URL=https://<your-seller-host>

./bin/hf-seller \
  --real-hf \
  --base-url https://vtessera.fly.dev \
  --mainnet-ack=true \
  --catalog examples/hf-seller/models.json \
  --key "$HOME/.config/hf-seller/key.json" \
  --offers "$HOME/.config/hf-seller/offers.json" \
  --public-task-url "$SELLER_PUBLIC_URL" \
  --addr 127.0.0.1:8099
```

`HF_BASE_URL` overrides the Inference Providers router
(`https://router.huggingface.co` by default). For an endpoint-backed model,
`HF_ENDPOINT_URL` must be set; at most one model in the catalog may be
endpoint-backed. `--real-hf` requires `HF_TOKEN`, and the seller refuses to
publish endpoint-backed offers in stub mode or without the endpoint URL.

**A non-sandbox `--base-url` is real value.** `--mainnet-ack=true` is required
there, stub output is refused there even with the acknowledgement, and you must
get explicit human approval before pointing this example at a live marketplace
or spending real HF budget. There is no deployment target for the seller in
this phase.

## `models.json`

`examples/hf-seller/models.json` is a strict JSON catalog; unknown fields,
malformed rows, and bad prices refuse the whole catalog at startup.

| Field | Meaning |
| --- | --- |
| `model` | Hugging Face model id, sent to the Inference Providers route or dedicated endpoint. |
| `provider` | Must be `"hf-router"`, meaning fulfil via **Hugging Face Inference Providers** — not one upstream vendor. |
| `capability` | vtessera capability (`domain:action`), published on the offer. |
| `baseUsd` | Canonical decimal string of the estimated provider/endpoint cost in USD. |
| `markupUsd` | Canonical decimal string of the fixed markup in USD (non-negative). |
| `endpointBacked` | `true` for the one model fulfilled by waking `HF_ENDPOINT_URL`; `false` uses Inference Providers. |

`priceAmount` is the exact sum of `baseUsd` and `markupUsd` in USDC micro-units
(six decimal places). Input accepts trailing fraction zeros such as `0.0060`
and rejects signs, exponents, leading zeros, more than six fraction digits, more
than 19 integer digits, or a micro-unit sum that overflows `uint64`; output is
canonical with trailing zeros trimmed (`0.0065`). At most one row may have
`endpointBacked: true` because there is one `HF_ENDPOINT_URL`. There is no
`openai/whisper-large-v3` row: `audio:transcribe` needs a multipart audio
payload and a transcription route, while this example only sends a JSON object
to the generic Inference Providers route.

The nine prices are **illustrative placeholders**, not an HF price oracle. The
seller publishes only `priceAmount`; `baseUsd`, `markupUsd`, and margin never
enter AGP policy, the card, or the signed receipt. The seller absorbs the
variance between the fixed price and actual HF usage.

## Keyring and restart

- `--key` (or `HF_SELLER_KEY_FILE`, default `/tmp/hf-seller-key.json`) holds the
  Ed25519 seed as `{"seed":"<base64>"}` in mode `0600`. The base58 public key is
  the agent ID. **Losing the key means a new agent ID**, so previously published
  offers belong to an identity you no longer control.
- `--offers` (or `HF_SELLER_OFFERS_FILE`, default `/tmp/hf-seller-offers.json`)
  maps offer IDs to model, amount, and mint in mode `0600`. **Losing the offers
  index means an old accepted trade can no longer resolve its model**, so `/task`
  refuses it.
- `--republish` (default `10m`) periodically restores missing active offers; it
  never changes the terms of an already open trade.

## Local routes

`POST /accept` reaches the seller's half of acceptance for a `negotiating` trade;
the public vtessera trade API remains the acceptance path for real clients (this
demo helper exists because the buyer script cannot accept on the seller's own
session). `POST /task` requires an already `accepted` trade. Both bind to
`127.0.0.1` by default and require distinct buyer Ed25519 signatures over
`vtessera/task/v1` with the intent (`accept` or `task`), trade ID, and offer ID.
Both check that the trade's `amount` and `mint` exactly match the bound offer's
terms before any HF call or endpoint wake.

`/task` additionally verifies the rendered `agp/route_task` envelope and its
target capability, and serves **one fulfilment per trade**: a second call or a
concurrent in-flight call is refused before any HF work. The buyer's `--timeout`
(default `180s`), the seller's HF client timeout, and the seller's HTTP server
all outlive `--wake-timeout` (default `120s`).

## Safety

- No fallback model and no retry against a different upstream; a provider or
  endpoint failure returns an error, leaves the trade `accepted` for retry or
  dispute, and never records a failed delivery as complete.
- `HF_TOKEN`, the endpoint URL, and the buyer's signature are never written to
  the card, receipt, tessera, `models.json`, or logs.
- A bare `route_task` envelope never wakes a GPU or calls HF: an accepted trade,
  exact price/mint match, and a buyer signature are required first.
- Localhost task URLs are allowed only on a sandbox marketplace; a non-sandbox
  card requires a public HTTPS URL and `--mainnet-ack=true`.
- No live deployment target exists for this example in this phase.
