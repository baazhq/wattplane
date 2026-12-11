.PHONY: build test lint fmt proto-lint sim query controller clean

build:
	go build -o bin/ ./cmd/...

test:
	go test ./...

# Needs golangci-lint v2: https://golangci-lint.run/docs/welcome/install/
lint:
	golangci-lint run ./...

fmt:
	golangci-lint fmt ./...

# Needs buf: https://buf.build/docs/cli/installation/
proto-lint:
	buf lint
	buf format --diff --exit-code

sim: build
	bin/wattplane-sim

query: build
	bin/wattplane-query

controller: build
	bin/wattplane-controller -cluster testdata/wattplane-cluster-mock.yaml

clean:
	rm -rf bin
