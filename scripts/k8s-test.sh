#!/usr/bin/env bash
# Runs the Kubernetes backend's integration test against a kind cluster you already have.
# It creates the reconciler's ClusterRole and binding (deploy/kubernetes-backend), mints a short-lived
# token for that service account, and runs the test as it. Test namespaces are named acme-it<number>
# and deleted afterwards. Nothing is downloaded.
#   scripts/k8s-test.sh [kubectl-context]        default: kind-infrapilot-test
set -euo pipefail
cd "$(dirname "$0")/.."
CTX="${1:-kind-infrapilot-test}"
K() { kubectl --context "$CTX" "$@"; }
K get ns infrapilot >/dev/null 2>&1 || K create ns infrapilot
K get sa infrapilot-reconciler -n infrapilot >/dev/null 2>&1 || K create sa infrapilot-reconciler -n infrapilot
K apply -f deploy/kubernetes-backend/clusterrole.yaml -f deploy/kubernetes-backend/clusterrolebinding.yaml -f deploy/kubernetes-backend/admission-policy.yaml >/dev/null
D=$(mktemp -d); trap 'rm -rf "$D"' EXIT
K create token infrapilot-reconciler -n infrapilot --duration=30m > "$D/token"
K config view --minify --raw -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d > "$D/ca.crt"
K8S_API_URL="$(K config view --minify -o jsonpath='{.clusters[0].cluster.server}')" \
K8S_TOKEN_FILE="$D/token" K8S_CA_FILE="$D/ca.crt" K8S_ADMIN_CONTEXT="$CTX" \
  go test -count=1 -tags integration -v -run TestAKubernetesNamespaceIsReal ./internal/k8sstore
