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

.PHONY: benchmark
benchmark:
	go test -run='^$$' -bench=. $(PACKAGES)
