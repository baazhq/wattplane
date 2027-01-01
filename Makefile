# Where make publish pushes the image and both charts, and what make chart
# writes into the packaged charts: the account baazhq on Docker Hub.
REGISTRY ?= baazhq
# The processors the one image tag of make publish holds, whatever machine
# runs it.
PLATFORMS ?= linux/amd64,linux/arm64

.PHONY: build test lint docs-check fmt proto proto-lint sim query controller inventory-manager chart publish kind-up kind-bare kind-check kind-down real-check console console-replay console-upload console-regions console-sites console-realsites console-words console-modes demo demo-live demo-sites demo-days demo-restore demo-install demo-usage demo-budget demo-grid demo-grid-days demo-watch clean

build:
	go build -o bin/ ./cmd/...

# GOTESTFLAGS goes to go test: make test GOTESTFLAGS=-v lists every test,
# and whether it was skipped. The tests that need Postgres are skipped
# unless WATTPLANE_TEST_DATABASE_URL is set: see CONTRIBUTING.md.
GOTESTFLAGS ?=
test:
	go test $(GOTESTFLAGS) ./...

# Needs golangci-lint v2: https://golangci-lint.run/docs/welcome/install/
lint: docs-check
	golangci-lint run ./...
	hack/check-headers.sh

# Checks the README, the files beside it and every page of docs/: links,
# headings, pictures, each page's budget of words, the index, and the words
# the pages do not use. Needs Go only. Part of make lint.
docs-check:
	go run ./hack/docscheck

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

# Needs helm. Checks both Helm charts and packages them as
# out/chart/wattplane-server-<version>.tgz and
# out/chart/wattplane-node-agent-<version>.tgz. The packaged charts name
# REGISTRY for the image and for the console's install command. Nothing is
# pushed. See docs/install.md.
chart:
	REGISTRY=$(REGISTRY) hack/chart.sh

# Run by hand: no workflow publishes. Needs docker and helm, and a sign-in
# to Docker Hub. Builds the image for every processor of PLATFORMS, tags it
# with the charts' appVersion, and pushes baazhq/wattplane and the charts
# baazhq/wattplane-server and baazhq/wattplane-node-agent.
# PUBLISH_DRY_RUN=1 builds everything and prints each push in place of
# running it. See docs/install.md.
publish:
	REGISTRY=$(REGISTRY) PLATFORMS=$(PLATFORMS) hack/publish.sh

# Needs docker, kind, kubectl and helm. Creates a local cluster with fake
# GPUs and installs the site on it: Postgres, the inventory manager, the
# mock inverter, the site controller and the web console. Then it starts
# the node agents and the mixed sample workloads, and ends by printing
# "make console": after the two, a replay starts from the console with
# nothing else to set up. It checks nothing. See docs/quick-start.md.
#
# make kind-up SEED=0 leaves out the console's two sample sites, so the
# console opens on Sites, with no site yet. Sites that are there already stay.
#
# The simulated fleet is 32 H100 on four servers. make kind-up FLEET=l40s
# brings up the smaller one, 8 L40S on two servers, and SERVERS=n, from 1
# to 8, changes the number of servers. The fleets are the files of
# deploy/kind/fleets. A cluster keeps the fleet it was made with: make
# kind-down first for another.
SEED ?= 1
FLEET ?=
SERVERS ?=
kind-up:
	WATTPLANE_SEED_SITES=$(SEED) WATTPLANE_FLEET=$(FLEET) WATTPLANE_SERVERS=$(SERVERS) hack/kind-up.sh

# The cluster and the site only, with no node agents and no workloads: the
# steps of CONTRIBUTING.md that start them by hand begin here.
kind-bare:
	WATTPLANE_SEED_SITES=$(SEED) WATTPLANE_FLEET=$(FLEET) WATTPLANE_SERVERS=$(SERVERS) hack/kind-up.sh bare

# make kind-up FLEET=l40s, the node agents, and one use case checked end to
# end: the check is written for the l40s fleet. The other targets below
# start the agents and workloads they need themselves.
kind-check:
	hack/kind-up.sh check

kind-down:
	hack/kind-up.sh down

# The first-run check on real GPUs: five steps against a real cluster with
# both charts installed (docs/install.md), and a report in
# out/real-check/report.txt. IT CHANGES THE POWER LIMIT OF EVERY GPU for a
# few minutes, and ends with each at its default. It refuses to run where a
# server reports simulated power: kind has make kind-check. Needs kubectl.
real-check:
	hack/real-check.sh

# Forwards a local port to the web console on the kind cluster and prints
# its address and the sign-in. Needs the cluster up (make kind-up). See
# docs/console.md.
console:
	hack/console.sh

# Each check below is written for one simulated fleet and says so at its
# top. Three run on the fleet that is up, the default with none, and take
# every number from the fleet's file: console-replay, console-sites and
# hack/demo/check-console.sh. Every other one is written for the l40s
# fleet (make kind-up FLEET=l40s), brings that fleet up when no cluster is
# up, and with another fleet up changes nothing and says so.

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
# apartment garage's busiest day on its 40 kW grid connection ("Limit
# held", every overshoot under 10 seconds), the same day twice more with
# a fixed cap (700 W "Over the limit", 250 W "Limit held") and Compare,
# the sunny day on the solar site ("No downtime"), and deleting a site.
# The numbers are the default fleet's and come from the fleet's file.
# About 55 minutes. Brings the cluster up if it is not. See
# docs/console.md.
console-sites:
	hack/demo/check-console-sites.sh

# Checks the console with two real sites on the kind cluster: each gets
# its GPU servers with the command of its own page, each page shows its
# own site alone, "Set limits" and an external cap reach one site, a site
# is deleted from its Site page, and a replay started in the console runs
# to its end beside a live real site. For any fleet with two GPU servers
# or more. About 10 minutes. Needs the cluster up with its agents.
console-realsites:
	hack/demo/check-console-realsites.sh

# Reads every page the console of the kind cluster serves, with each of
# its two sites open, for the words it no longer says and the colours of
# the old look, and runs the test that counts each page's words. A minute
# or two. Needs the cluster up (make kind-up FLEET=l40s). See
# docs/console.md.
console-words:
	hack/demo/check-console-words.sh

# The demo: one recorded day of sun, replayed three times on the kind
# cluster, and a report that compares the runs in out/demo/report.html. A
# little over 30 minutes. Brings the cluster up if it is not. See
# CONTRIBUTING.md.
demo:
	hack/demo/demo.sh

# Three days in a row with weaker sun on the second and third, replayed
# twice on the kind cluster: with the rule for the day
# (controller.ready_by) and without it. A little over an hour. Brings the
# cluster up if it is not. See CONTRIBUTING.md.
demo-days:
	hack/demo/check-days.sh

# Safe on real GPUs, checked against nvml-mock: the agent's chart starts
# in recommend mode and changes no limit; agent.limit_mode=restore,
# "wattplane-node-agent -restore-limits" and "helm uninstall" each put
# every GPU back to its default limit, and a restart of the agents does
# not. About 6 minutes. Needs the cluster up (make kind-up FLEET=l40s). See
# docs/install.md.
demo-restore:
	hack/demo/check-restore.sh

# The console's flow on real GPUs, checked on kind: with the agent chart
# in recommend mode no limit changes, "Set limits" makes every GPU enforce
# its wanted limit, "Back to default limits" and helm uninstall bring
# every GPU to its default, and a restarted agent leaves every limit as
# it was. The agents run with the test-only key test_report_real_power,
# which makes them say their GPU power is real. About 5 minutes. Needs the
# cluster up (make kind-up FLEET=l40s). See docs/console.md.
console-modes:
	hack/demo/check-console-modes.sh

# The install for a real cluster, checked on kind: the wattplane-server chart in
# a namespace of its own with nothing set but the console's account, its
# Secrets, the console's install command run as shown, and an upgrade and
# an uninstall. About 6 minutes. Needs the cluster up with its agents
# (make kind-check). See docs/install.md.
demo-install:
	hack/demo/check-install.sh

# A real site, checked on kind: the wattplane-server chart in a namespace of
# its own, agents that report real power by the test-only key
# test_report_real_power, a rack made as a real site, its Live page, the
# calls a real site refuses, "Set limits" and "Stop setting limits". About
# 3 minutes. Needs the cluster up with its agents (make kind-check). See
# docs/console.md.
demo-live:
	hack/demo/check-live.sh

# Three real sites on one WattPlane, beside the simulated side: a Solar +
# battery site read through evcc, a rack and a venue with an external
# cap, each with a GPU server of its own, and a replay on the simulated
# side while they are live. It needs four GPU servers: the h100 fleet has
# them as it comes, and the l40s fleet with make kind-up FLEET=l40s
# SERVERS=4. About 12 minutes. Needs the cluster up with its agents
# (make kind-check). See docs/live.md.
demo-sites:
	hack/demo/sites.sh

# Idle GPUs give up their power: the mixed workloads through three recorded
# days, with controller.idle_release off and then on, and a report that
# sets the two side by side. A little over an hour. Brings the cluster up
# if it is not. See CONTRIBUTING.md.
demo-usage:
	hack/demo/check-usage.sh

# A power budget from outside: the recorded day with every GPU busy, a
# budget of 2,000 W set from 11:00 to 14:00 on the site's clock, and checks
# that the fleet is under it within 15 seconds, stays under it, and rises
# again after it. About 15 minutes. Brings the cluster up if it is not.
# See docs/external-cap.md.
demo-budget:
	hack/demo/check-budget.sh

# A site on a grid connection: a meter in place of an inverter, a grid
# connection of 3,000 W with nothing else on it, and checks that no
# reading is over the limit, that an external cap is met under it, and
# that a site with no grid connection stored is held at the safe limit.
# Then a run of a day of charger load from the console, and make demo on
# the site switched back to solar. About 15 minutes and the time of make
# demo. Brings the cluster up if it is not. See docs/ev-charging.md.
demo-grid:
	hack/demo/check-grid.sh

# A recorded day of other load on a shared connection: the typical weekday
# of apartment charging at 4,000 W on a connection of 6,000 W. Checks that
# the GPUs are lowered within 15 seconds when the other load rises, lists
# each spell over the limit, and that a budget from outside still wins.
# About 15 minutes. Brings the cluster up if it is not. See
# docs/ev-charging.md.
demo-grid-days:
	hack/demo/check-grid-days.sh

# One line per tick of the site controller, for a second terminal.
demo-watch:
	hack/demo/watch.sh

clean:
	rm -rf bin
