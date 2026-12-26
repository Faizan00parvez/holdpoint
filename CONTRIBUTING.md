# Contributing

Thanks for taking a look at Holdpoint. Bug reports, edge-case fixtures, and focused pull requests are welcome.

## Prerequisites

You need Go matching the version in `go.mod` for the CLI and offline test suite. Running the optional live conformance tests also requires Docker, `kind`, and `kubectl`. The original Node.js canary experiment under `lab/` needs Node.js 22 or newer and is separate from the Go CLI.

## Offline checks

Run these before opening a pull request:

```bash
gofmt -l .
go mod tidy && git diff --exit-code go.mod go.sum
go vet ./...
go vet -tags=conformance ./conformance/...
go test -count=1 ./...
go run ./cmd/holdpoint test examples/*.test.yaml
```

You should also make sure the conformance package still compiles even when you do not have a cluster running:

```bash
go test -tags=conformance -c -o /tmp/conformance.test ./conformance
go build -o /tmp/fixture-server ./conformance/fixture-server
rm -f /tmp/conformance.test /tmp/fixture-server
```

## Live conformance tests

`conformance/` compares offline Holdpoint results against a real Argo Rollouts controller in `kind`. The CI workflow in `.github/workflows/conformance.yml` pins `ARGO_ROLLOUTS_VERSION=v1.11.0` and `KIND_VERSION=v0.27.0`.

To run the suite locally:

```bash
export ARGO_ROLLOUTS_VERSION=v1.11.0
export CLUSTER_NAME=holdpoint-conformance
export CONFORMANCE_NAMESPACE=holdpoint-conformance

kind create cluster --name "${CLUSTER_NAME}" --wait 120s
kubectl create namespace argo-rollouts
kubectl apply --server-side -n argo-rollouts -f "https://github.com/argoproj/argo-rollouts/releases/download/${ARGO_ROLLOUTS_VERSION}/install.yaml"
kubectl rollout status deployment/argo-rollouts -n argo-rollouts --timeout=180s

docker build -f conformance/fixture-server/Dockerfile -t holdpoint-fixture:local .
kind load docker-image holdpoint-fixture:local --name "${CLUSTER_NAME}"
```

Create the fixture namespace, deploy the `holdpoint-fixture` Deployment and Service from `.github/workflows/conformance.yml` into `${CONFORMANCE_NAMESPACE}`, wait for readiness, then forward port 8080, wait for `/healthz`, and run the suite:

```bash
kubectl create namespace "${CONFORMANCE_NAMESPACE}"
# Apply the holdpoint-fixture Deployment and Service from .github/workflows/conformance.yml
kubectl rollout status deployment/holdpoint-fixture -n "${CONFORMANCE_NAMESPACE}" --timeout=120s

kubectl port-forward -n "${CONFORMANCE_NAMESPACE}" svc/holdpoint-fixture 18080:8080 &
pf_pid=$!
trap 'kill "${pf_pid}" 2>/dev/null || true' EXIT
ready=0
for i in $(seq 1 30); do
  if curl -fsS --max-time 2 http://127.0.0.1:18080/healthz >/dev/null; then
    ready=1
    break
  fi
  sleep 1
done
test "${ready}" -eq 1

FIXTURE_ADMIN_URL=http://127.0.0.1:18080 \
FIXTURE_CLUSTER_URL=http://holdpoint-fixture.holdpoint-conformance.svc.cluster.local:8080 \
go test -v -tags=conformance -count=1 -timeout 15m ./conformance/...
kind delete cluster --name "${CLUSTER_NAME}"
```

The test runner also reads `KUBECONFIG` and `CONFORMANCE_NAMESPACE` if you override the defaults.

## Adding an example or conformance scenario

For a new user-facing example, add a template YAML and a matching `*.test.yaml` spec under `examples/`. Keep queries and metrics minimal so someone reading the spec can trace every decision step without guessing. Make sure `holdpoint test examples/*.test.yaml` still passes.

For a behavior parity change in `internal/engine/`, add a matching scenario in `conformance/conformance_test.go` comparing run phase, metric phases, counters, retained measurement phases and values, and HTTP call counts against live Argo Rollouts. If you port additional upstream code from `argoproj/argo-rollouts`, update `NOTICE` with the file and version reference.

## Pull requests

Keep each pull request focused on one change. Explain what behavior changed and how you verified it, especially when touching `internal/engine/assess.go` or `internal/spec/`. Avoid unrelated formatting edits or generated noise under `docs/` and `lab/evidence/`.
