.PHONY: build test lint fmt proto proto-lint sim query controller inventory-manager kind-up kind-down clean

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

# Needs buf, protoc-gen-go and protoc-gen-go-grpc:
#   go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
#   go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
proto:
	buf generate

sim: build
	bin/wattplane-sim

query: build
	bin/wattplane-query

controller: build
	bin/wattplane-controller -cluster testdata/wattplane-cluster-mock.yaml

# Needs WATTPLANE_DATABASE_URL, the URL of a Postgres database.
inventory-manager: build
	bin/wattplane-inventory-manager

# Needs docker, kind, kubectl and helm. Runs wattplane on a local cluster
# with fake GPUs and checks that every GPU reaches Postgres.
kind-up:
	hack/kind-up.sh

kind-down:
	hack/kind-up.sh down

clean:
	rm -rf bin
