# Every module of the workspace (go.work): the core and the sub-modules
# ported to v3.
PACKAGES := $(addsuffix /...,$(shell go list -m -f '{{.Dir}}'))

.PHONY: build
build:
	go build $(PACKAGES)

.PHONY: test
test:
	go test -race -covermode=atomic -coverprofile=coverage.txt $(PACKAGES)

.PHONY: vet
vet:
	go vet $(PACKAGES)

# Fails when the go.mod or go.sum of a module is not tidy on its own. go.work
# hides a missing requirement here and in the tests, but users build each
# module without the workspace.
.PHONY: tidy-check
tidy-check:
	@for dir in $(shell go list -m -f '{{.Dir}}'); do \
		(cd $$dir && GOWORK=off go mod tidy -diff) || { echo "=== $$dir: run GOWORK=off go mod tidy"; exit 1; }; \
	done

.PHONY: benchmark
benchmark:
	go test -run='^$$' -bench=. $(PACKAGES)

# Regenerates the gRPC code of the Controller↔Worker protocol; needs protoc,
# protoc-gen-go and protoc-gen-go-grpc. The generated code is committed, so
# building does not need them.
.PHONY: proto
proto:
	protoc --proto_path=proto \
		--go_out=. --go_opt=module=github.com/jacexh/ultron/v3 \
		--go-grpc_out=. --go-grpc_opt=module=github.com/jacexh/ultron/v3 \
		proto/ultron/v3/ultron.proto

# The Web interface: its source is in web/, its build output in
# internal/webui/dist, committed and embedded so that building the module
# needs no Node. Both need Node and pnpm.
.PHONY: web
web:
	cd web && pnpm install --frozen-lockfile && pnpm build

.PHONY: web-check
web-check:
	cd web && pnpm install --frozen-lockfile && pnpm lint && pnpm typecheck && pnpm test
