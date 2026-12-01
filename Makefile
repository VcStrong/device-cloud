.PHONY: build test run vet

build:
	go build -o bin/hub ./cmd/hub
	go build -o bin/provider ./cmd/provider

vet:
	go vet ./...

test:
	go test -race -count=1 ./...

run: build
	./bin/hub -config config.yaml
