.PHONY: build test lint fmt proto proto-lint sim query controller inventory-manager kind-up kind-down console demo demo-days demo-watch clean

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

# Needs an inventory manager on localhost:9090 and an inverter (make sim).
controller: build
	bin/wattplane-controller

# Needs WATTPLANE_DATABASE_URL, the URL of a Postgres database.
inventory-manager: build
	bin/wattplane-inventory-manager

# Needs docker, kind, kubectl and helm. Runs wattplane on a local cluster
# with fake GPUs and a mock inverter, and checks one use case end to end.
# See docs/demo.md.
kind-up:
	hack/kind-up.sh

kind-down:
	hack/kind-up.sh down

# Forwards a local port to the web console on the kind cluster and prints
# its address and the sign-in. Needs the cluster up (make kind-up). See
# docs/console.md.
console:
	hack/console.sh

# The demo: one recorded day of sun, replayed three times on the kind
# cluster, and a report that compares the runs in out/demo/report.html. A
# little over 30 minutes. Brings the cluster up if it is not. See
# docs/demo.md.
demo:
	hack/demo/demo.sh

# Three days in a row with weaker sun on the second and third, replayed
# twice on the kind cluster: with the rule for the day
# (controller.ready_by) and without it. A little over an hour. Brings the
# cluster up if it is not. See docs/demo.md.
demo-days:
	hack/demo/check-days.sh

# One line per tick of the site controller, for a second terminal.
demo-watch:
	hack/demo/watch.sh

clean:
	rm -rf bin
