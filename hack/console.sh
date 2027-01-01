#!/usr/bin/env bash
# Forwards a local port to the web console on the cluster made by
# hack/kind-up.sh, and prints the console's address and the sign-in of the
# development cluster. Runs until it is stopped with Ctrl-C.
#
# Needs kubectl, and the cluster up (make kind-up).
set -euo pipefail

cd "$(dirname "$0")/.."

CLUSTER="${WATTPLANE_KIND_CLUSTER:-wattplane}"
PORT="${WATTPLANE_CONSOLE_PORT:-8090}"
KCTL=(kubectl --context "kind-${CLUSTER}")

"${KCTL[@]}" -n wattplane rollout status deployment/wattplane-console --timeout 3m >/dev/null
EMAIL=$("${KCTL[@]}" -n wattplane get secret wattplane-console -o jsonpath='{.data.email}' | base64 -d)

echo "The console is at http://localhost:${PORT}"
echo "Sign in with ${EMAIL} and the password of the development cluster, wattplane-dev."
echo "Ctrl-C stops the forwarding."
exec "${KCTL[@]}" -n wattplane port-forward service/wattplane-console "${PORT}:8090"
