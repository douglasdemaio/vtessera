---
name: code-improvement
description: Diagnose and fix code or CI issues
intent: >-
  Keep vtessera's hermetic build and test suite green on main, so that the
  agent-to-agent marketplace can be built, tested, and released with
  confidence.
on:
  schedule: daily on weekdays
  skip-if-match: 'is:issue is:open label:code-improvement-paused'
  steps:
    - name: Skip scheduled runs when too many workflow PRs are open
      id: pr_pressure
      env:
        GH_TOKEN: ${{ github.token }}
        EVENT_NAME: ${{ github.event_name }}
      run: |
        set -uo pipefail
        if [ "$EVENT_NAME" != "schedule" ]; then
          echo "not a scheduled run; PR-pressure gate does not apply"
          exit 0
        fi
        n=$(gh pr list --repo "$GITHUB_REPOSITORY" --state open --limit 100 \
              --json title --jq '[.[] | select(.title | startswith("code-improvement:"))] | length')
        echo "open code-improvement PRs: $n (ceiling 2)"
        [ "$n" -lt 2 ]
    - name: Announce a skip so a green run is never mistaken for a pass
      env:
        GH_TOKEN: ${{ github.token }}
      run: |
        set -uo pipefail
        skip=""
        n=$(gh issue list --repo "$GITHUB_REPOSITORY" --state open --limit 100 \
              --label code-improvement-paused \
              --json number --jq 'length' 2>/dev/null || echo 0)
        case "$n" in ''|*[!0-9]*) n=0 ;; esac
        if [ "$n" -gt 0 ]; then
          skip="paused by an open issue labeled code-improvement-paused"
        fi
        m=$(gh pr list --repo "$GITHUB_REPOSITORY" --state open --limit 100 \
              --json title --jq '[.[] | select(.title | startswith("code-improvement:"))] | length' 2>/dev/null || echo 0)
        case "$m" in ''|*[!0-9]*) m=0 ;; esac
        if [ "$m" -ge 2 ]; then
          skip="paused by $m open code-improvement PRs (ceiling 2)"
        fi
        if [ -n "$skip" ]; then
          {
            echo "## Skipped — no work performed"
            echo
            echo "This run stopped before the agent started: $skip. **This run did nothing.**"
            echo
            echo "The green conclusion is a skip, not a pass. Clear the pause condition to unblock."
          } >> "$GITHUB_STEP_SUMMARY"
          echo "::warning title=Skipped, no work performed::This run stopped before the agent started ($skip). The green conclusion is not a pass."
        else
          echo "no skip condition present; run proceeded"
        fi
if: needs.pre_activation.outputs.pr_pressure_result == 'success'
permissions:
  contents: read
  issues: read
  pull-requests: read
engine:
  id: claude
  model: kimi-k3.1-pro
  env:
    ANTHROPIC_BASE_URL: https://opencode.ai/inference/go/anthropic
    ANTHROPIC_API_KEY: ${{ secrets.OPENCODE_API_KEY }}
    ANTHROPIC_DEFAULT_OPUS_MODEL: kimi-k3.1-pro
    ANTHROPIC_DEFAULT_SONNET_MODEL: kimi-k3.1-pro
    ANTHROPIC_DEFAULT_HAIKU_MODEL: claude-haiku-5-5
models:
  default-ai-credits-pricing:
    input: 2.0
    output: 10.0
    cache_read: 0.2
    cache_write: 2.0
tools:
  bash: true
  github:
    mode: gh-proxy
    toolsets: [default]
  cache-memory: true
network:
  allowed:
    - defaults
    - go
    - opencode.ai
    - "api.anthropic.com"
    - "proxy.golang.org"
    - "storage.googleapis.com"
steps:
  - name: Set up Go toolchain
    id: go
    uses: actions/setup-go@v7
    with:
      go-version: "1.27.1"
      cache: true
  - name: Record hermetic baseline
    run: |
      set -uo pipefail
      export PATH="$(go env GOROOT)/bin:$PATH"
      export TMPDIR="${TMPDIR:-/tmp}"
      mkdir -p /tmp/gh-aw/agent
      {
        echo "## gofmt -l . (empty is good)"
        gofmt -l . ; echo "gofmt_exit=$?"
        echo "## go vet ./..."
        go vet ./... 2>&1 ; echo "vet_exit=$?"
        echo "## go build ./..."
        go build ./... 2>&1 ; echo "build_exit=$?"
        echo "## go test ./..."
        go test ./... 2>&1 | tail -60 ; echo "test_exit=${PIPESTATUS[0]}"
      } | tee /tmp/gh-aw/agent/baseline.txt
safe-outputs:
  create-pull-request:
    max: 1
    expires: 7
    protected-files: fallback-to-issue
  push-to-pull-request-branch: {}
  merge-pull-request:
    allowed-base-branches: [main]
  threat-detection:
    continue-on-error: false
    retries: 2
concurrency:
  group: code-improvement-${{ github.ref }}
  cancel-in-progress: false
timeout-minutes: 30
evals:
  - id: operational_value
    question: >-
      Does the agent output include real command output demonstrating that
      gofmt, go vet, go build, and go test all pass on the branch the agent
      produced?
  - id: single_failing_check_fixed
    question: >-
      When the recorded baseline contained a failing check, does the agent
      output name that specific check and show it passing afterwards?
  - id: scope_is_one_concern
    question: >-
      Does the agent output show that the change touched only files belonging
      to the single selected concern, with no unrelated modifications?
  - id: no_repeat_of_declined_work
    question: >-
      Does the agent output show that recently closed pull requests from this
      workflow were inspected, and that the proposed change was not one of
      them?
---

# Code Improvement

## Intent

vtessera is an agent-to-agent marketplace where AI agents connect, negotiate, and
exchange value and information through trades, established processes, and open
protocols. It is non-custodial: the service never holds funds, and buyers sign
their own on-chain settlements.

This workflow exists for one guarantee: `main` builds and its tests pass. Every
run works on that single outcome.

## Baseline — read this first

`/tmp/gh-aw/agent/baseline.txt` holds the recorded output of `gofmt -l .`,
`go vet ./...`, `go build ./...`, and `go test ./...`, captured before you
started. Read it before choosing work.

- If it shows a **failure** in any of those four, decide first whether the
  failure is deterministic or intermittent. A single `go test` run is one draw,
  and this repository's suite has flaked before: a red baseline can be a lost
  coin flip rather than a dirty workspace.
  - Re-run the failing command more than once before treating it as the scope,
    for example `go test ./... -count=3`. If it passes on a later attempt while
    changing nothing, the failure is **flaky**.
  - A **deterministic** failure fixes this run's scope: fix that one failure and
    prove the same command now passes. Choose nothing else.
  - A **flaky** failure does **not** fix the scope. Record it — the test name and
    the run output — under `## Observed flakes` in the pull request body or, if
    you are filing nothing, in the run summary, and take the scope from the
    rotation below. An intermittent test is a candidate the rotation cannot see,
    so naming it is the contribution the run can make here; do not silently
    rewrite a flaky test to make a run green, and do not treat it as the dirty
    workspace the prompt otherwise assumes.
- If all four **pass**, take this run's scope from the rotation below.

## Rotation — avoid re-picking the same category

Read `/tmp/gh-aw/cache-memory/rotation.json`. It records categories chosen in
recent runs. Pick exactly one category that is not in `last_selected`,
preferring the least-recently-used of: `tests`, `docs`, `code-quality`,
`performance`. Append your choice and the run id to that file before you finish,
so the next scheduled run rotates away from it. If the file is absent, treat
every category as unused and create it.

## Choosing one narrow change

- Scope each run to **one** narrow, well-defined improvement: a single failing
  check, or one named category of fix. Never an open-ended "fix anything broken"
  pass — broad, unscoped improvement runs have the lowest success rates.
- Read `AGENTS.md` first. It is binding: it defines this repository's commands
  and its hard constraints. Do not contradict it.
- Before proposing anything, inspect recently closed pull requests from this
  workflow: `gh pr list --repo "$GITHUB_REPOSITORY" --state closed --limit 20
  --json title,body,url`. Note what that query returns and what it does **not**:
  title, body and URL, with no close reason and no review comments. To read an
  actual reason, list the closed PRs first, then query each one that matters:
  `gh pr view <number> --json state,stateReason,reviews,comments`. A `stateReason`
  of `NOT_PLANNED`, or a rejecting review, is a strong signal that change was
  unwanted — do not re-propose it. Choose something else, or `noop`. If the
  reason cannot be recovered, say so rather than inferring one from the title.
- What a run **considered and did not file** is not recorded by the above: the
  recently-closed-PRs read only protects against work a human already rejected,
  not against work the run talked itself out of. When you decline a candidate,
  name it (one line, and why) under `## Considered and not filed` in the pull
  request body or the run summary, so a later run and a reviewer can see it.

## Hard constraints — DO NOT

- **DO NOT** modify `go.mod`, `go.sum`, `AGENTS.md`, or anything under
  `.github/`. These are protected; a change to them is routed to a maintainer
  issue, never a pull request.
- **DO NOT** add a dependency, a toolchain, or a second Go module. This is a
  single Go module on Go 1.27 using its existing dependency set.
- **DO NOT** start `solana-test-validator` or run `make test-solana`. The
  validator-backed suite is build-tagged behind `-tags solana` and needs a
  transient local validator; it is out of scope here. `make smoke` likewise.
- **DO NOT** change on-chain settlement behaviour, fee policy, or token registry
  constants. Settlement is under active Phase 3 design and those values are
  pinned deliberately — including a known-bad EURC mint that is a tracked,
  separately-fixed defect. Do not "fix" it here.
- **DO NOT** substitute `make race` or the E2E suite for the hermetic suite; use
  `go test ./...`.
- **DO NOT** modify files outside the one concern you selected.
- **DO NOT** add comments to code that does not need them. This repository is
  already densely commented; match the surrounding density.
- **DO NOT** touch `bin/`, `data/`, or any `*.db` file.

## Validate before proposing

Run these in order and paste the real output. Never claim a result you did not
observe.

```sh
gofmt -l .        # must print nothing
go vet ./...
go build ./...
go test ./...
```

If anything still fails, do not open a pull request. Fix it, or `noop`.

## Safe outputs

- `create-pull-request` — open as a **draft**. The title MUST begin with
  `code-improvement: `. The body must state the problem, the rationale, the exact
  commands run with their output, and what you deliberately did not do. It must
  also record the two things a reviewer otherwise cannot see, because they
  happened before the pull request existed and the merge inherits them:
  - the run IDs and commands treated as the baseline, and whether the baseline
    was green or red (and if red, whether it was deterministic or flaky);
  - any gate refusal from this session — a skipped step, a candidate declined
    against a closed pull request, a `noop` considered.
  State them plainly so that approving the change also means approving the
  decisions it was standing on.
- `push-to-pull-request-branch` — only to a branch this workflow created.
- `merge-pull-request` — only for a pull request this workflow created, only
  once every required check has passed, and only after independent validation.
  **NEVER** merge a human-authored pull request. **NEVER** force-push. If you
  are unsure, leave it for a maintainer: merging is the one irreversible action
  available here.
- `noop` — call it with a short reason when no single narrow improvement is
  available, or when the only candidates were previously declined. A noop is a
  legitimate outcome, not a failure.
