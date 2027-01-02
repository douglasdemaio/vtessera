BINARY := bin/vtessera
SEED_BINARY := bin/vtessera-seed
SELLER_BINARY := bin/vtessera-seller
ASSESS_BINARY := bin/vtessera-assess
PKG := ./...
GO ?= go
IMAGE ?= vtessera:local
SEED_IMAGE ?= ghcr.io/douglasdemaio/vtessera-seed
SEED_TAG ?= 0.1.0
SELLER_IMAGE ?= ghcr.io/douglasdemaio/vtessera-seller
SELLER_TAG ?= 0.1.0
MCP_IMAGE ?= ghcr.io/douglasdemaio/vtessera-mcp
MCP_TAG ?= 0.1.0

# The validator-backed suite is build-tagged so the hermetic suite never needs a
# running validator. VTESSERA_TEST_RPC_URL points it at a local test validator.
.PHONY: all build run test race test-solana test-devnet validator validator-off vet fmt lint tidy clean smoke quickstart examples example-buyer example-hf-seller image image-run fly-deploy fly-verify fly-sandbox-deploy fly-sandbox-verify sandbox-reset preflight-live seed-build seed-smoke seed-image seed-fly-deploy seller-build seller-image seller-fly-deploy mcp-build mcp-test mcp-fmt mcp-vet mcp-tidy mcp-image mcp-image-run mcp-image-push mcp-fly-deploy

# mcp/ is a separate module (see AGENTS.md), so ./... does not reach it. Its checks
# are wired in here rather than left to memory: a nested module that nothing builds
# is a module that rots quietly, and this one talks to the service's public API.
all: fmt vet test build seed-build assess-build mcp-fmt mcp-vet mcp-test mcp-build

build:
	$(GO) build -trimpath -o $(BINARY) ./cmd/vtessera

# The offer seeder is part of this module but a separate binary: it holds agent
# keys, which the marketplace must never have, so it is built and run on its own.
seed-build:
	$(GO) build -trimpath -o $(SEED_BINARY) ./cmd/vtessera-seed

# The standing seller is the other client binary that holds an agent key: it
# publishes an offer and answers routed tasks, so it is built and run on its own.
seller-build:
	$(GO) build -trimpath -o $(SELLER_BINARY) ./cmd/vtessera-seller

# Separate evaluator binary: it holds its own Ed25519 identity and never writes
# to the marketplace database.
assess-build:
	$(GO) build -trimpath -o $(ASSESS_BINARY) ./cmd/vtessera-assess

run:
	$(GO) run ./cmd/vtessera --session-secret $(or $(VTESSERA_SESSION_SECRET),0123456789abcdef0123456789abcdef)

test:
	$(GO) test $(PKG)

race:
	$(GO) test -race $(PKG)

validator:
	solana-test-validator --reset --quiet

# The validator holds ~1 GB of RAM and writes gigabytes of ledger. It must not
# outlive the suite that needs it.
#
# `pkill -x` cannot be used here: Linux truncates process names to 15
# characters, so it can never match "solana-test-validator". `pkill -f` does
# match, but this recipe's own shell command line contains the pattern, so it
# would kill itself and take make down with it. Hence: enumerate the matches,
# then skip our own PID.
validator-off:
	@for p in $$(pgrep -f solana-test-validator 2>/dev/null); do \
		[ "$$p" = "$$$$" ] || kill "$$p" 2>/dev/null || true; \
	done
	@echo "test validator stopped"

test-solana:
	$(GO) test -tags solana -timeout 30m ./internal/e2e/

# Completes a full trade against the public devnet cluster and checks the cap
# refusals there. It touches the network but moves no value: the trade settles
# off-chain and no key with a balance is used. `make test` stays hermetic, which
# is why this is behind its own tag. Override the endpoint with:
#
#   make test-devnet RPC=https://api.devnet.solana.com
test-devnet:
	$(GO) test -tags devnet -timeout 15m -run Devnet ./internal/e2e/

# Checks a cluster for real without starting the service. It runs the same
# verification the service performs at boot, so it is the only way to find out
# whether an endpoint is the cluster it claims to be before a deploy depends on
# it. Override any of the four settings:
#
#   make preflight-live CLUSTER=devnet RPC_URL=https://api.devnet.solana.com
#   make preflight-live CLUSTER=mainnet-beta RPC_URL=https://solana-rpc.publicnode.com MAINNET_ACK=1
#
# mainnet-beta requires MAINNET_ACK=1 because settlement there moves real value.
preflight-live: build
	./$(BINARY) --preflight-only \
		--cluster $(or $(CLUSTER),devnet) \
		--rpc-url $(or $(RPC_URL),https://api.devnet.solana.com) \
		$(if $(filter mainnet-beta,$(CLUSTER)),--mainnet-ack $(or $(MAINNET_ACK),1),) \
		--session-secret $(or $(VTESSERA_SESSION_SECRET),0123456789abcdef0123456789abcdef)

MCP_DIR := mcp
MCP_BINARY := $(MCP_DIR)/bin/vtessera-mcp

mcp-build:
	cd $(MCP_DIR) && $(GO) build -trimpath -o bin/vtessera-mcp ./cmd/vtessera-mcp

mcp-test:
	cd $(MCP_DIR) && $(GO) test ./...

mcp-vet:
	cd $(MCP_DIR) && $(GO) vet ./...

mcp-fmt:
	cd $(MCP_DIR) && test -z "$$($(GO) fmt ./...)" || { echo "mcp/ needs gofmt: run \'cd mcp && go fmt ./...\'"; exit 1; }

mcp-tidy:
	cd $(MCP_DIR) && $(GO) mod tidy

# The MCP server's image, built from mcp/ rather than the repo root because it is
# a separate module with its own dependency graph. No --format docker here: unlike
# the marketplace, this image has no HEALTHCHECK for the OCI format to drop.
mcp-image:
	podman build -t $(MCP_IMAGE):$(MCP_TAG) -t $(MCP_IMAGE):latest -f $(MCP_DIR)/Containerfile $(MCP_DIR)

# A local run pointed at the live marketplace, so what gets deployed is exercised
# against the real API rather than against a stub that agrees with it.
mcp-image-run: mcp-image
	podman run --rm -it -p 8080:8080 $(MCP_IMAGE):$(MCP_TAG)

# Pushing needs a gh token carrying write:packages. The scopes gh reports by
# default do not include it, and the failure is a "permission_denied" on the first
# blob rather than anything that names the missing scope. gh auth refresh -s
# write:packages is the fix; a token without it will not work.
mcp-image-push: mcp-image
	podman login ghcr.io -u "$$(gh api user -q .login)" --password-stdin < <(gh auth token)
	podman push $(MCP_IMAGE):$(MCP_TAG)
	podman push $(MCP_IMAGE):latest

vet:
	$(GO) vet $(PKG)

fmt:
	$(GO) fmt $(PKG)

tidy:
	$(GO) mod tidy

smoke: build
	./scripts/smoke.sh $(BINARY)

# Runs both quickstarts against a throwaway sandbox. Deliberately not part of
# `all`: it needs python3 (with cryptography) and node 22.18+, and the hermetic
# suite must not start depending on two more runtimes. The guides are the API's
# front door, so this is how they are kept honest rather than left to rot.
quickstart: build
	./scripts/quickstart.sh $(BINARY)

# Runs the reference clients in examples/ against a throwaway sandbox. Same
# reasoning as quickstart: needs python3 (with cryptography) and node 22.18+,
# so not part of `all`, but CI runs each client in its own fresh container on
# every change so they cannot quietly rot.
examples: build
	./scripts/examples.sh $(BINARY)

# Runs the buyer-only example (examples/buyer) against a throwaway sandbox it
# stocks with the seeder. A buyer alone cannot finish a trade — accepting is the
# seller's move — so this checks the consumer's half: discovery, trade creation
# and negotiation. It is not part of `all` because, like seed-smoke, it needs a
# running marketplace; unlike seed-smoke it needs no python.
example-buyer: build seed-build
	./scripts/example-buyer.sh $(BINARY) $(SEED_BINARY)

example-hf-seller: build
	./scripts/example-hf-seller.sh $(BINARY)

# Runs the offer seeder against a throwaway sandbox. The seeder's own tests use a
# fake marketplace, and a fake can drift from the real endpoints; this is the
# check that the real handshake, card and offer endpoints accept what the seeder
# sends, and that a refresh replaces a listing rather than duplicating it. Like
# quickstart it needs python3, so it is not part of `all`.
seed-smoke: build seed-build
	./scripts/seed.sh $(BINARY) $(SEED_BINARY)

# The seeder's image, built from its own Containerfile because it is a client of
# the marketplace rather than a marketplace. `.` is the build context because it
# imports the service's own modules.
seed-image:
	podman build -t $(SEED_IMAGE):$(SEED_TAG) -t $(SEED_IMAGE):latest -f Containerfile.seed .

# The seeder is its own Fly app (fly.seed.toml), with its own keyring volume.
# Deploying it against the sandbox is the same target with the base URL changed
# in fly.seed.toml. Set FLY_API_TOKEN first.
seed-fly-deploy:
	fly deploy -c fly.seed.toml --ha=false

# The seller's image, built from its own Containerfile because it is a client of
# the marketplace. `.` is the build context because it imports the service's own
# modules.
seller-image:
	podman build -t $(SELLER_IMAGE):$(SELLER_TAG) -t $(SELLER_IMAGE):latest -f Containerfile.seller .

# The seller is its own Fly app (fly.seller.toml), with its own key volume.
# Selling against the sandbox is the same target with the base URL changed in
# fly.seller.toml. Set FLY_API_TOKEN first.
seller-fly-deploy:
	fly deploy -c fly.seller.toml --ha=false

# podman defaults to the OCI image format, which has no HEALTHCHECK field, so it
# drops the directive with a warning and the container reports no health status.
# docker's own format keeps it. Requesting docker's format explicitly is correct
# under both, and the alternative — losing the healthcheck under podman — fails
# quietly, which is exactly the kind of thing that should not be left to memory.
image:
	podman build --format docker -t $(IMAGE) -f Containerfile .

# A local run against a persistent volume. The session secret is regenerated per
# run, which invalidates old sessions; set VTESSERA_SESSION_SECRET to keep them.
# Set VTESSERA_PUBLIC_BASE_URL to make the agent card advertise a reachable URL.
image-run: image
	podman run --rm -it -p 8080:8080 -v vtessera-data:/data \
		-e VTESSERA_SESSION_SECRET="$${VTESSERA_SESSION_SECRET:-$$(openssl rand -hex 32)}" \
		-e VTESSERA_PUBLIC_BASE_URL="$${VTESSERA_PUBLIC_BASE_URL:-}" \
		$(IMAGE)

# Deploy to Fly.io from fly.toml. The one-time setup (app, volume, secrets) is
# in docs/deploy.md; this is the part you run on every change.
#
# --ha=false is deliberate: this service owns its state on one volume, so Fly's
# default of two machines would create two marketplaces with two signing keys.
fly-deploy:
	fly deploy --ha=false

# The MCP server lives in its own Fly app and must not be deployed with `make
# fly-deploy` above: that builds the marketplace from the repo root.
# flyctl builds with the directory it is invoked from as the build context and
# ignores a `context` set in the file, so the MCP app has to be deployed from
# mcp/ - the `cd mcp` in this target is the point of it. Set FLY_API_TOKEN to
# the vtessera-mcp deploy token first; a personal account token is unauthorized
# for this app, and the marketplace app is pull-request-only.
mcp-fly-deploy:
	cd mcp && flyctl deploy

# The verification key printed here is the marketplace identity. Run it before
# and after a deploy: if it changed, the volume is gone.
fly-verify:
	@curl -fsS "https://$$(sed -n 's/^app *= *"\(.*\)"/\1/p' fly.toml).fly.dev/healthz" \
		| python3 -c "import json,sys; print('verificationKey:', json.load(sys.stdin)['verificationKey'])"

# The sandbox is a second Fly app that moves no real value. Its one-time setup
# (app, volume, secrets) is in docs/sandbox.md; this is the part you run on
# every change. Like the mainnet deploy it is a single machine: two would be two
# marketplaces with two signing keys.
fly-sandbox-deploy:
	fly deploy -c fly.sandbox.toml --ha=false

# The sandbox's verification key is its identity, and unlike the mainnet app it
# legitimately changes — on every `make sandbox-reset`. A different
# verificationKey is how a client tells a fresh sandbox from the one it is
# holding a souvenir tessera from.
fly-sandbox-verify:
	@curl -fsS "https://$$(sed -n 's/^app *= *"\(.*\)"/\1/p' fly.sandbox.toml).fly.dev/healthz" \
		| python3 -c "import json,sys; d=json.load(sys.stdin); print('verificationKey:', d['verificationKey']); print('sandbox:', d.get('sandbox'))"

# Reset the sandbox: destroy every machine and volume, then redeploy from
# scratch. The volume holds the SQLite database and the signing key, so both go
# together — a new verificationKey at /healthz is the announcement, and anything
# an agent is still holding from before is a souvenir.
#
# Run it weekly (docs/sandbox.md is the runbook). It resolves ids itself and
# skips the interactive confirms so it can be run from a cron or a phone. The
# volume is recreated explicitly rather than left to `fly deploy`, so the target
# does not depend on flyctl's current behaviour when a declared mount is absent.
#
# The deploy line is inlined rather than `$(MAKE) fly-sandbox-deploy` on
# purpose: a recipe line mentioning $(MAKE) runs even under `make -n`, so a
# dry run of this target would destroy the volume instead of printing what it
# would have done.
sandbox-reset:
	@APP="$$(sed -n 's/^app *= *"\(.*\)"/\1/p' fly.sandbox.toml)"; \
	REGION="$$(sed -n 's/^primary_region *= *"\(.*\)"/\1/p' fly.sandbox.toml)"; \
	MACHINES="$$(fly machine list -a "$$APP" --json)" || exit 1; \
	for id in $$(printf '%s' "$$MACHINES" | python3 -c "import json,sys; print(' '.join(m['id'] for m in json.load(sys.stdin)))"); do \
		echo "destroying machine $$id"; fly machine destroy "$$id" -a "$$APP" --force || exit 1; \
	done; \
	VOLUMES="$$(fly volumes list -a "$$APP" --json)" || exit 1; \
	for id in $$(printf '%s' "$$VOLUMES" | python3 -c "import json,sys; print(' '.join(v['id'] for v in json.load(sys.stdin)))"); do \
		echo "destroying volume $$id"; fly volumes destroy "$$id" -a "$$APP" --yes || exit 1; \
	done; \
	fly volumes create vtessera_sandbox_data -a "$$APP" --size 1 --region "$$REGION" --yes || exit 1; \
	fly deploy -c fly.sandbox.toml --ha=false

clean:
	rm -rf bin
