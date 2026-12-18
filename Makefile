.PHONY: build test vet snapshot

build:
	go build -o shale ./cmd/shale

test:
	go test ./...

vet:
	go vet ./...

snapshot:
	goreleaser release --snapshot --clean
