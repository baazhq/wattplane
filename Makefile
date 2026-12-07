.PHONY: build test sim query clean

build:
	go build -o bin/ ./cmd/...

test:
	go test ./...

sim: build
	bin/wattplane-sim

query: build
	bin/wattplane-query

clean:
	rm -rf bin
