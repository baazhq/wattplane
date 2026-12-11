.PHONY: build test lint fmt sim query controller clean

build:
	go build -o bin/ ./cmd/...

test:
	go test ./...

# Needs golangci-lint v2: https://golangci-lint.run/docs/welcome/install/
lint:
	golangci-lint run ./...

fmt:
	golangci-lint fmt ./...

sim: build
	bin/wattplane-sim

query: build
	bin/wattplane-query

controller: build
	bin/wattplane-controller -cluster testdata/wattplane-cluster-mock.yaml

clean:
	rm -rf bin
