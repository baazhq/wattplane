.PHONY: build test lint fmt proto proto-lint sim query controller inventory-manager chart kind-up kind-check kind-down console console-replay console-upload console-regions console-sites console-words demo demo-days demo-restore demo-usage demo-budget demo-grid demo-grid-days demo-watch clean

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

# Needs helm. Checks the node agent's Helm chart and packages it as
# out/chart/node-agent-<version>.tgz. Nothing is published: see
# docs/node-agent-chart.md for what publishing takes.
chart:
	helm lint deploy/charts/node-agent --set inventory.address=inventory.example:9090 --set site.token=wp_lint
	helm package deploy/charts/node-agent --destination out/chart

# Needs docker, kind, kubectl and helm. Creates a local cluster with fake
# GPUs and installs the site on it: Postgres, the inventory manager, the
# mock inverter, the site controller and the web console. It starts no
# node agents and no workloads, and checks nothing: it prints the commands
# that start them by hand. See docs/demo.md.
kind-up:
	hack/kind-up.sh

# make kind-up, the node agents, and one use case checked end to end. The
# other targets below start the agents and workloads they need themselves.
kind-check:
	hack/kind-up.sh check

kind-down:
	hack/kind-up.sh down

# Forwards a local port to the web console on the kind cluster and prints
# its address and the sign-in. Needs the cluster up (make kind-up). See
# docs/console.md.
console:
	hack/console.sh

# Runs replays from the web console's Replay page on the kind cluster and
# checks each: stopped ones, the recorded day at the three speeds, and the
# three-day run. A little over an hour. Brings the cluster up if it is
# not. See docs/console.md.
console-replay:
	hack/demo/check-console-replay.sh

# Brings a file of solar readings made from the recorded day to the
# console's "Upload your own data" page, saves it and replays it, and
# checks that a file breaking each rule is refused. About 15 minutes.
# Brings the cluster up if it is not. See docs/console.md.
console-upload:
	hack/demo/check-console-upload.sh

# Checks the regions of the console's Replay page on the kind cluster:
# their order, the warning of a run with too little sun, and a run of
# three days on each clock other than Australia's replayed to its end on
# its own clock. About 55 minutes.
# Brings the cluster up if it is not. See docs/console.md.
console-regions:
	hack/demo/check-console-regions.sh

# The sites of the console on the kind cluster: the Sites page, New site,
# two sites at once, the Site page, the days of the EV charging site, the
# apartment garage's busiest day on its 5 kW grid connection ("Limit
# held", every overshoot under 10 seconds), the same day twice more with
# a fixed cap (350 W "Over the limit", 125 W "Limit held") and Compare,
# the sunny day on the solar site ("No downtime"), and deleting a site.
# About 40 minutes. Brings the
# cluster up if it is not. See docs/console.md.
console-sites:
	hack/demo/check-console-sites.sh

# Reads every page the console of the kind cluster serves, with each of
# its two sites open, for the words it no longer says and the colours of
# the old look, and runs the test that counts each page's words. A minute
# or two. Needs the cluster up (make kind-up). See docs/console.md.
console-words:
	hack/demo/check-console-words.sh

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

# Safe on real GPUs, checked against nvml-mock: the agent's chart starts
# in recommend mode and changes no limit; agent.limit_mode=restore,
# "wattplane-node-agent -restore-limits" and "helm uninstall" each put
# every GPU back to its default limit, and a restart of the agents does
# not. About 6 minutes. Needs the cluster up (make kind-up). See
# docs/node-agent-chart.md.
demo-restore:
	hack/demo/check-restore.sh

# Idle GPUs give up their power: the mixed workloads through three recorded
# days, with controller.idle_release off and then on, and a report that
# sets the two side by side. A little over an hour. Brings the cluster up
# if it is not. See docs/demo.md.
demo-usage:
	hack/demo/check-usage.sh

# A power budget from outside: the recorded day with every GPU busy, a
# budget of 2,000 W set from 11:00 to 14:00 on the site's clock, and checks
# that the fleet is under it within 15 seconds, stays under it, and rises
# again after it. About 15 minutes. Brings the cluster up if it is not.
# See docs/outside-budget.md.
demo-budget:
	hack/demo/check-budget.sh

# A site on a grid connection: a meter in place of an inverter, a grid
# connection of 3,000 W with nothing else on it, and checks that no
# reading is over the limit, that an external cap is met under it, and
# that a site with no grid connection stored is held at the safe limit.
# Then a run of a day of charger load from the console, and make demo on
# the site switched back to solar. About 15 minutes and the time of make
# demo. Brings the cluster up if it is not. See docs/grid-site.md.
demo-grid:
	hack/demo/check-grid.sh

# A recorded day of other load on a shared connection: the typical weekday
# of apartment charging at 4,000 W on a connection of 6,000 W. Checks that
# the GPUs are lowered within 15 seconds when the other load rises, lists
# each spell over the limit, and that a budget from outside still wins.
# About 15 minutes. Brings the cluster up if it is not. See
# docs/grid-site.md.
demo-grid-days:
	hack/demo/check-grid-days.sh

# One line per tick of the site controller, for a second terminal.
demo-watch:
	hack/demo/watch.sh

clean:
	rm -rf bin
