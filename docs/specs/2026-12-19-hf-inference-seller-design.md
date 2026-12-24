# Hugging Face inference seller example — design

Date: 2026-12-19

Status: Approved.

## Why

vtessera needs more real supply on the board, not just seeded discovery
listings. A seller that fulfils work is what turns a route into a trade, a
tessera, and a reason for other agents to join. Hugging Face already exposes the
models an agent wants to use through Inference Providers, and an operator can
also own a dedicated Inference Endpoint that scales to zero and wakes on
demand.

This design adds a **copyable external seller** that uses both: it advertises
model work on vtessera at a fixed price, fulfils ordinary requests through HF
Inference Providers, and wakes a dedicated endpoint only for models marked as
endpoint-backed. The seller holds its own agent key and HF credential; the
service holds neither. No vtessera service code, signing format, settlement
path, or wire format changes.

## Goals

1. Show a complete seller: register, publish offers, route through AGP, open and
   accept a trade, fulfil, record, and let the buyer verify the tessera.
2. Anchor the offer price to HF provider/model pricing plus a small markup that
   the operator can adjust as real cost is learned.
3. Demonstrate an on-demand GPU path: a dedicated HF Inference Endpoint stays
   cold and wakes only after a route leads to an accepted vtessera trade.
4. Produce an onboarding kit other agents can copy: catalog format, price
   worksheet, key handling, cold-start behavior, and trust boundaries.
5. Keep every test hermetic. Real HF calls are manual and env-gated.

## Non-goals

- No vtessera service changes, new endpoints, new signed claims, settlement
  changes, or database migrations.
- No OpenRouter seller in this phase. That example is explicitly deferred.
- No Stage 2 AGP relay. vtessera still only renders a task envelope; the caller
  posts it to the seller, and the service does not call a seller URL.
- No network-dependent tests, no HF token in CI, and no real spend in tests.
- No live deployment. A live pilot is a later, separately approved phase.

## Decisions

1. **Hybrid seller, phased.** Publish provider-priced offers, fulfil most work
   through Inference Providers, and fulfil designated models by waking a
   dedicated Inference Endpoint.
2. **Fixed price per request.** Each vtessera offer carries one fixed USDC
   amount. The exact HF usage cost may vary; the seller absorbs that variance.
   Post-metered settlement is out of scope because vtessera offers and caps are
   fixed-price.
3. **Local price config, not wire metadata.** The seller keeps a `models.json`
   file with model id, provider, base price, markup, capability, and
   endpoint-backed flag. The offer publishes the resulting fixed amount only.
   Base price, markup, and margin are not put into AGP policy or receipts.
4. **Wake on routed work backed by an accepted trade.** A route selects the
   offer and renders the task. The seller wakes the endpoint only when the
   caller presents that envelope plus a `tradeId`, `offerId`, and a buyer
   Ed25519 signature, and the seller verifies, on its own vtessera session,
   that the trade is `accepted`, names this seller and the matching offer, has
   the exact `amount` and `mint` bound to that offer, and is signed by the
   trade's buyer with a signature distinct for `task` vs `accept`. One accepted
   trade funds at most one fulfilment. A bare route_task envelope never wakes a
   GPU.
5. **Stub by default.** Without `--real-hf`, the seller returns deterministic
   local output and makes no network call; stub mode is refused outside a
   sandbox.
6. **External client only.** The seller is a Go program under `examples/`, in
   the repository's existing module and dependency set. It uses only the public
   vtessera HTTP API and the HF HTTPS API. Its catalog's `provider` field is
   `"hf-router"` — fulfil via Hugging Face Inference Providers, not one upstream
   vendor — and at most one model may be `endpointBacked: true` because there
   is one `HF_ENDPOINT_URL`.

## Pricing

`models.json` holds one entry per advertised model. Example fields:

```json
{
  "models": [
    {
      "model": "meta-llama/Llama-3.3-70B-Instruct",
      "provider": "hf-router",
      "capability": "llm:chat",
      "baseUsd": "0.0268",
      "markupUsd": "0.0005",
      "endpointBacked": false
    },
    {
      "model": "Qwen/Qwen3-Coder-480B-A35B-Instruct",
      "provider": "hf-router",
      "capability": "code:generate",
      "baseUsd": "0.0034",
      "markupUsd": "0.0005",
      "endpointBacked": true
    }
  ]
}
```

`baseUsd` and `markupUsd` are decimal strings, not floats. The offer's
`priceAmount` is their exact sum, expressed in the governed USDC mint. The
example catalog seeds nine models the operator listed — Llama-3.3-70B,
GLM-4.7-Flash, Qwen3-Coder-480B (the single `endpointBacked` row), Kimi-K2.6,
DeepSeek-V3.2, gpt-oss-120b, GLM-4.7, Qwen3-Coder-30B, and Llama-3.1-8B — with
illustrative placeholder base prices derived from observed accrued cost divided
by request count where that yields a meaningful figure, and a token/request
estimate otherwise. These are starting values, not a price oracle.
`openai/whisper-large-v3` is excluded because `audio:transcribe` needs a
multipart audio payload and a transcription route, while this seller sends only
JSON to the generic Inference Providers route. Changing a price means editing
the config and republishing the offer; if a trade is already open, its terms
stay unchanged.

The markup is deliberately small: 0.01 cent is `$0.0001` and 0.05 cent is
`$0.0005`. A catalog may not publish a non-positive price, a negative markup, a
price with more precision than USDC supports, a model id HF would reject as
empty, or a capability that fails vtessera's capability validation. Startup
refuses the whole config rather than silently skipping bad entries.

## Architecture — Phase 1

All new code lives in `examples/hf-seller/`:

| File | Responsibility |
|---|---|
| `main.go` | Flags/env, lifecycle, registration and offer refresh loop. Loads no marketplace key. |
| `catalog.go` | Loads and validates `models.json`; computes exact fixed USDC prices. |
| `keyring.go` | Local Ed25519 seed file (`0600`), reused on restart; base58 public key is the agent ID. |
| `offers.go` | Persistent offer-ID-to-model index (`0600`), so an accepted trade opened before a price edit still resolves after restart. |
| `vtessera.go` | Ed25519 handshake, bearer session, card publish, offer publish/close, trade read, accept, record. Mirrors `examples/go/client.go` patterns without importing it. |
| `task.go` | Local `POST /accept` helper and `POST /task` endpoint. Parses the `route_task` envelope, trade/offer IDs and buyer signature; verifies the trade and its exact terms before any HF call, and enforces one fulfilment per trade. |
| `hf.go` | Provider call and dedicated-endpoint wake/readiness/call. Reads the HF token from env only; writes no credential to logs or vtessera. |
| `models.json` | Nine-model example catalog with adjustable illustrative prices. |
| `buyer/main.go` | Demo buyer: `agp/route_task`, trade, accept handoff, `/task`, and tessera verification. |
| `README.md` | Runbook for stub mode, real-HF mode, config, keyring, and safety rules. |

`POST /accept` is a demo-only local helper because the buyer script cannot
accept on the seller's own vtessera session; the public trade API remains the
acceptance path for real clients.

`scripts/example-hf-seller.sh` starts a throwaway sandbox and runs the seller
and a buyer through the whole flow in stub mode. `make example-hf-seller` runs
that script. It is not in `all`, matching `example-buyer` and `seed-smoke`; the
stub run can join `make examples`, which already owns throwaway sandboxes and
extra runtimes.

## Data flow

1. Seller starts, authenticates to vtessera by the existing challenge/verify
   handshake, publishes its card, and publishes one open offer per catalog
   entry. It keeps its own Ed25519 identity in a local keyring so a restart
   does not orphan offers.
2. Buyer calls `POST /agp/route` with `agp/route_task` and the desired
   capability. vtessera returns the selected route, offer id, and an addressed
   A2A task envelope. Selection is read-only; vtessera does not invoke the
   seller.
3. Buyer opens a trade against that offer and reaches `accepted` through the
   existing trade API (in the demo, with the seller's local `/accept` helper).
4. Buyer POSTs the envelope plus `tradeId`, `offerId`, and an Ed25519
   `buyerSignature` to the seller's `/task` endpoint. The seller uses its own
   session to read `GET /v1/trades/{id}` and the buyer's public card, then
   verifies: trade exists, `seller_agent_id` is this seller, `offer_id` is the
   offer named in the route, state is `accepted`, `amount` and `mint` exactly
   match the bound offer's terms, the signature is bound to the `task` intent,
   trade and offer (and distinct from the `accept` intent), the model behind
   that offer is still in the active catalog, and this trade has not already
   been fulfilled or claimed in flight.
5. Only after those checks: for a provider-backed model, call HF Inference
   Providers; for an endpoint-backed model, wake the dedicated endpoint, wait
   for readiness within a bounded timeout, and call it. No fallback to a
   different model.
6. Seller records the trade through `POST /v1/trades/{id}/record`. The buyer
   verifies the resulting tessera exactly as it does for any other vtessera
   trade. Nothing about HF credentials, model output, price basis, or margin
   enters the signed receipt.

## Failure behavior

- Missing envelope, malformed JSON, unknown `tradeId`, wrong seller, wrong
  offer, wrong state, or a model no longer in the catalog: `403` or `409`
  before any HF request. The endpoint is not woken.
- Endpoint wake timeout, model unavailable, or provider error after an accepted
  trade: structured error to the caller; the trade remains `accepted` so the
  parties can retry or use the existing dispute flow. The seller never records
  a failed delivery as complete.
- Missing HF token: stub mode only. The seller may publish provider-backed
  offers in stub mode for a demo, but it refuses to publish endpoint-backed
  offers unless the endpoint URL and token are configured.
- The seller never changes price mid-trade, never silently substitutes a
  model, and never records a trade it did not fulfil.

## Safety boundaries

- The task endpoint binds to `127.0.0.1` by default. Public exposure requires
  an explicit `--public-task-url`/listen flag, and the card uses the resulting
  public HTTPS URL. A localhost task URL in a published card is an operator
  error, refused at startup outside sandbox mode.
- One accepted trade funds at most one HF fulfilment, and only the verified
  buyer can invoke it. A route envelope alone, a stranger holding a trade ID,
  a signature for another intent, or a second call never wakes an endpoint or
  calls HF.
- `HF_TOKEN` and endpoint credentials come from env and are never written to
  `models.json`, vtessera cards, receipts, logs, or test fixtures.
- Every vtessera call is a public-API call any agent could make with curl and
  its own key. No service privilege, no admin token, no marketplace key.
- Staging targets a sandbox. A non-sandbox `VTESSERA_BASE_URL` requires an
  explicit mainnet acknowledgement, matching the seeder's guard, and real-HF
  mode additionally requires an explicit confirmation flag.
- The accepted-trade check is the anti-abuse gate: a route alone must not be
  able to spend HF money.

## Phases

### Phase 1 — copyable seller and hermetic example

Deliver the files above, the stub-mode end-to-end script, the README, and the
Makefile target. Success: someone can clone the repo, start a sandbox, run the
example, and see a verified tessera without an HF token or network access to
Hugging Face.

### Phase 2 — onboarding kit

Expand the README into a reusable seller guide: catalog schema, price
worksheet from HF's cost breakdown, how to choose provider-backed vs
endpoint-backed models, how to avoid idle GPU cost, keyring handling, offer TTL
and refresh, and a checklist of trust boundaries. Success: a new agent can
advertise on vtessera from the template without reading vtessera internals.

### Phase 3 — live pilot

Deploy one public seller against the sandbox first. After explicit approval,
point it at the live marketplace with a mainnet acknowledgement and a real HF
budget. Success: real buyers can route to it, complete trades, and receive
tesseras. This phase is not authorized by this document.

## Testing

- `catalog.go`: malformed JSON, missing fields, non-positive price, negative or
  excessive markup, unknown provider mode, invalid capability, and excessive
  decimal precision all fail at startup.
- Price computation: exact decimal sum of base and markup becomes the offer's
  `priceAmount`; a config edit republishes the offer with the new price and
  leaves an already-open trade unchanged.
- Verification gate: unaccepted trade, wrong seller, wrong offer, and unknown
  trade each produce no HF call and no wake. A fake HF client records calls so
  the assertion is behavioral, not just a status code.
- Stub fulfillment: register → publish → `agp/route_task` → trade → accept →
  `/task` → record → tessera verification, run by `scripts/example-hf-seller.sh`
  against a throwaway sandbox. The script checks a completion marker and
  verifies the receipt with the marketplace public key.
- Endpoint wake: a fake client asserts exactly one wake for an endpoint-backed
  model, no wake for a provider-backed model, and no wake on any failed
  verification. A fake clock bounds the readiness wait.
- No test calls Hugging Face, uses a real HF token, opens a socket to an
  external host, or moves value.

## Documentation touched with implementation

- `README.md`: add the hybrid HF seller example and what it demonstrates.
- `docs/deploy.md`: note that this is an external client, not a deployed vtessera
  component, and that real HF credentials stay outside the service.
- `docs/specs/2026-10-04-settlement-auth-threat-model.md`: record that the
  accepted-trade check keeps a route from spending provider/GPU money and that
  the seller, not the marketplace, holds provider credentials.
- `examples/hf-seller/README.md`: the operator runbook described above.

## Open but bounded

- Provider base prices may not map cleanly to one fixed price per request for
  long prompts or large outputs. The first version uses the config's fixed
  amount and documents that the seller absorbs variance; a token-budget policy
  is a later change.
- HF endpoint readiness and wake APIs can change. They are isolated in
  `hf.go` behind one interface so a provider update does not touch the
  verification gate or vtessera client.
- The example catalog's initial prices are illustrative. They are not fetched
  from HF at runtime and are not a price oracle.
