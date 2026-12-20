.PHONY: test
test:
	go test -race -covermode=atomic -coverprofile=coverage.txt ./...

.PHONY: vet
vet:
	go vet ./...

.PHONY: benchmark
benchmark:
	go test -run='^$$' -bench=. ./...
