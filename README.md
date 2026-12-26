# Holdpoint

Holdpoint tests native Argo Rollouts `AnalysisTemplate` YAML files offline against deterministic Prometheus fixtures before they reach a cluster.

It started as a local Node.js canary-release lab ([open the interactive rollout replay](https://faizan00parvez.github.io/holdpoint/)). After digging into how Argo Rollouts handles empty vectors, `NaN`, failure limits, and provider errors, I started building this Go CLI so teams can catch policy mistakes in CI without spinning up Kubernetes.

## Holdpoint CLI (v0.1, Argo Rollouts v1.11.0)

Holdpoint pins `github.com/argoproj/argo-rollouts v1.11.0` and feeds synthetic or captured Prometheus responses through an in-memory HTTP transport directly into the real Prometheus Go client and Argo Rollouts' own `NewPrometheusProvider`, `ResolveMetricArgs`, `ValidateMetrics`, and `EvaluateResult`.

### Quick start

Run the bundled examples locally with Go 1.26+:

```bash
go run ./cmd/holdpoint test examples/*.test.yaml
```

Or build the binary and pass `--format json` for CI tooling:

```bash
go build -o holdpoint ./cmd/holdpoint
./holdpoint test --format json examples/success-rate.test.yaml
```

### Writing a test spec

Point a spec file at your existing `AnalysisTemplate` YAML and provide ordered Prometheus responses per metric:

```yaml
template: ./success-rate.yaml
tests:
  - name: tolerates one bad window
    args:
      service: checkout
    metrics:
      success-rate:
        query: 'sum(rate(http_requests_total{service="checkout",code!~"5.."}[5m])) / sum(rate(http_requests_total{service="checkout"}[5m]))'
        responses:
          - vector: [0.91]
          - vector: [0.99]
          - vector: [0.98]
    expect:
      phase: Successful
      metrics:
        success-rate:
          count: 3
          failed: 1
          successful: 2
```

Responses accept `vector` (`[]` for empty vectors, floats, or `"NaN"` / `"+Inf"` / `"-Inf"`), `scalar`, `error` (simulated Prometheus HTTP 500), or `raw` (a literal `/api/v1/query` JSON payload). Unknown YAML keys are rejected.

### Exit codes

- `0`: all assertions matched (including tests that expect `phase: Failed` or `phase: Error`)
- `1`: an assertion failed, a resolved query did not match `query`, or fixtures ran out before the run finished
- `2`: invalid CLI usage, bad YAML, or an unsupported Argo Rollouts feature

### Supported scope and explicit rejections (v0.1)

Supported: standalone `AnalysisTemplate` manifests, literal and default `args`, Prometheus instant queries, single-metric and multi-metric finite fixture sequences, and virtual-time reconciliation matching `analysis/analysis.go` (`v1.11.0`).

Rejected upfront with exit code `2`: non-Prometheus providers, Prometheus range queries (`startTime`, `endTime`, `step`), `dryRun` metrics, `secretKeyRef` or `fieldRef` args, nested `templates` or `clusterTemplates`, and non-`AnalysisTemplate` kinds.

### Verification and controller conformance

- Offline unit and integration suite: `go test -count=1 ./...` (runs on every push and PR in `.github/workflows/ci.yml`).
- Real controller conformance suite: `conformance/` runs the same scenarios against a live Argo Rollouts `v1.11.0` controller in `kind` and checks run phases, metric phases, counters, and measurement steps for zero mismatches (`.github/workflows/conformance.yml`).

---

## Original Node.js canary lab

The first milestone of Holdpoint is a local canary-release experiment. A router sends every fifth request to a candidate HTTP service. After each candidate response it chooses whether to keep sampling, route everything back to stable, or promote the candidate.

[Open the interactive rollout replay](https://faizan00parvez.github.io/holdpoint/)

Compare the faulty and healthy runs, or step through the checkpoints to see where traffic went after each decision. The replay uses recorded responses from the local HTTP experiment. After capturing a fresh run, use `node build-demo.mjs` to refresh the offline `holdpoint.html` file and the GitHub Pages copy in `docs/`.

### Run the Node experiment

With Node.js 22 or newer, run `node run.mjs`. The script starts three loopback HTTP servers on temporary ports, exercises a faulty release and a healthy control, checks the routing decisions, writes `evidence/run.json`, and closes the servers. Each rerun replaces the local capture.

### The decision

The first 19 candidate responses leave the split in place. At 20 candidate responses, a 5xx rate of 10% or above aborts the rollout. A lower rate promotes it. These illustrative thresholds make the experiment reproducible. They are not a confidence guarantee or a production recommendation.

In the faulty trial, candidate requests 3, 11 and 17 return 503. At candidate request 3 the router holds at 20% traffic. At request 20 it aborts. The next five requests go to stable, including the slot which otherwise would have gone to the candidate. A healthy candidate gets the same workload and is promoted.

### Lab scope

The traffic is sequential and synthetic. Two versioned HTTP handlers and the proxy run inside one Node process. The proxy actually forwards requests and changes destinations. "Abort" here means routing traffic away from the candidate. This first milestone does not install or roll back a Kubernetes deployment.
