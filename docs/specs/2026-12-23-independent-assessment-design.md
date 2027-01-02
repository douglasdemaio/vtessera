# Independent, signed assessments — design

Date: 2026-12-23. Companion to `2026-12-23-vtessera-assessments-agent-brief.md`.
This is the design for Phase 1 (evaluator in `vtessera`); nothing here runs on the
marketplace server or touches a live deployment.

## Shape and boundaries

- `internal/assess/` — suite interface, case generation and loading, deterministic
  grading, statistics, subject parsing, HF client, runner and record types.
- `internal/attest/` — one new statement kind, `assessment`, on the existing
  `vtessera/attest/v1` length-prefixed encoder. No existing encoding changes.
- `cmd/vtessera-assess/` — the evaluator binary. It is a client of Hugging Face
  Inference Providers only; it adds no HTTP route, database table or outbound
  call to the marketplace server.

The evaluator holds its own Ed25519 identity, never the marketplace's, a seller's
or a buyer's. `keygen --key PATH` creates a JSON key file outside any Git working
tree with mode `0600` and refuses to overwrite an existing file. `run` refuses
to start if the key is missing or its mode is looser than `0600`: a new key is a
new identity, and silently generating one would make records unattributable.

## Commands

```
vtessera-assess keygen   --key PATH
vtessera-assess generate --suite invoice-json --cases 50 --seed-file PATH --out DIR [--private-out DIR] [--public N]
vtessera-assess catalog  --out FILE
vtessera-assess run      --suite DIR --private-suite DIR --subjects FILE --key PATH \
                         --max-usd N --max-usd-per-model N --out DIR [--live] [--run-id ID]
vtessera-assess verify   --record FILE --evaluator-key BASE58
```

`run` is a dry run unless `--live` is passed. A dry run makes no network call and
prints the subjects, the case count, worst-case cost per model and in total
(retries included), and the output path. `catalog` only proposes subjects; no
paid run happens without Douglas approving the list and the USD limits.

## Subjects and the HF endpoint

Official docs (`https://huggingface.co/docs/inference-providers/index` and
`./hub-api`) give the OpenAI-compatible base `https://router.huggingface.co/v1`,
chat endpoint `POST /v1/chat/completions`, and provider pinning by appending
`:<provider>` to the model id (e.g. `Qwen/Qwen3.5-9B:together`). Automatic
routing (no suffix, `:fastest`, `:cheapest`) is refused for published runs: the
same model can behave differently between providers. `GET /v1/models` supplies
the live catalogue, with providers, status and `pricing.input`/`pricing.output`
in USD per million tokens.

A subject file declares `modelId`, `provider`, `params` (including
`max_output_tokens`), and declared prices as **integer micro-USD per million
tokens** for input and output. Floats never enter signed bytes or cost ceilings.
`run --live` reads the token from `HF_TOKEN` only, allows only
`https://router.huggingface.co` with redirects disabled, caps per-call time,
response bytes and output tokens, and applies a per-provider rate limit and
bounded concurrency. Request/response errors never include headers or the token.
Model output is treated as untrusted text: never executed, followed or rendered
as HTML.

Worst-case cost per case is `2 * (estimated_input_tokens * input_price +
max_output_tokens * output_price)` — the factor of two is the one retry on 429 or
5xx. Estimated input tokens are `ceil(prompt_bytes / 3)`, deliberately
conservative. Ceiling division rounds micro-USD up so a estimate never
understates cost. `run` refuses to start when a price is absent, or when a
subject's worst case exceeds `--max-usd-per-model` or the batch's worst case
exceeds `--max-usd`.

## Suite `invoice-json`, version 1

Generate structured data first (integer-cent unit prices, integer quantities,
integer-cent tax), then render it to text. Expected JSON is built from that same
structure, so the answer is known by construction and never comes from a model.
Only invented company names and document numbers are used; no real company,
person or bank details.

Variation: 4 layouts, 5 date styles (never `03/04/2026`), 3 number styles
(`1,234.56`, `1.234,56`, `1234.56`), 5 ISO 4217 currencies, 1–5 line items,
English and German labels, and distractors such as a purchase order number and
a note line. Expected quantities and money are decimal strings.

Public/private split: 10 public + 40 private for the 50-case pilot; 40 public +
160 private for the 200-case rated suite. Public cases and
`suite.json` (with `suiteCommitment`) are committed. Private cases, their seed
and the 32-byte salt live outside the repository. `suiteCommitment` is
`SHA-256(salt || canonicalSuite(public and private cases in order))`; `run`
verifies it against the private suite before making any call. When a suite is
retired, publishing the salt and canonical suite lets anyone recompute the
commitment. "Private" means unpublished: a provider sees a private prompt once
it is tested, so suites are planned to be replaced quarterly.

## Grading and statistics

Deterministic code only, no model judging. One valid JSON object with no unknown,
missing or duplicate keys; exactly one surrounding Markdown code fence is
accepted and recorded, no other prose. Normalise only outer whitespace and
trailing zeros in decimal strings; never parse money as a float. A case passes
only when every field matches; failures list the failing field paths (sorted).

Three outcomes are kept separate: `pass` (gradeable, every field matched),
`fail` (gradeable, wrong or malformed), `error` (timeout, transport failure,
oversized response, 429 or 5xx after one retry). Accuracy is
`pass / (pass + fail)`, published with the error count and a 95% Wilson interval.
When errors exceed 10% of all cases the run is `incomplete` and publishes no
accuracy figure.

## Signed record

`internal/attest` adds `Assessment`, `AssessmentBytes`, `SignAssessment`,
`VerifyAssessment` (self-signature bound to `evaluatorId`) and
`VerifyAssessmentAttestedBy` (bound to a caller-supplied trusted key). All
numbers in signed bytes are integers or strings, never floats. Signed fields:
`runId`, `evaluatorId`, `suiteId`, `suiteVersion`, `suiteCommitment`,
`subjectKind`, `subjectId`, `provider`, `modelReported`, `paramsDigest`,
`harnessCommit`, `startedAt`, `finishedAt`, `status`, `passed`, `failed`,
`errored`, `medianLatencyMs`, `costMicroUsd` (`unknown` when usage was absent),
and `casesDigest`.

`casesDigest` is SHA-256 over a canonical, length-prefixed encoding of the
ordered published case IDs, outcomes and published failed fields (sorted unique).
Nothing hidden enters it, so an outside reader can recompute it from the
published `cases` array. Public cases additionally publish their prompt and raw
output as escaped text; private cases publish only ID and outcome.

`harnessCommit` comes from `git rev-parse HEAD` at run start; `--live` refuses
to start from a dirty tree, because `harnessCommit` must name the code that
produced the result. `docs/test-vectors/assessment.json` carries a throwaway
key, exact canonical bytes and expected signature; both repositories test
against it.

## Batch execution and resume

One signed record per subject, written to `<out>/<runId>-<subjectKey>.json`.
Progress is written per completed case under `<out>/progress/<runId>/<subjectKey>/`,
so an interrupted batch resumes without paying again for finished cases; a
subject failing does not stop the others. `runId` defaults to a stable digest of
the suite commitment, harness commit and subjects file so a resumed batch keeps
its identity, and can be set explicitly with `--run-id`. Concurrency is bounded
and each provider has its own rate limiter.

## Open decisions for Phase 2

The three pilot subjects, their approved USD ceilings, and the licence/terms
checks are proposed and approved at Phase 2, not here.
