# Holdpoint

[![ci](https://github.com/Faizan00parvez/holdpoint/actions/workflows/ci.yml/badge.svg)](https://github.com/Faizan00parvez/holdpoint/actions/workflows/ci.yml)
[![conformance](https://github.com/Faizan00parvez/holdpoint/actions/workflows/conformance.yml/badge.svg)](https://github.com/Faizan00parvez/holdpoint/actions/workflows/conformance.yml)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](./LICENSE)
[![Argo Rollouts v1.11.0](https://img.shields.io/badge/Argo%20Rollouts-v1.11.0-orange.svg)](https://github.com/argoproj/argo-rollouts/releases/tag/v1.11.0)

A canary query returns no data. Does your rollout fail, retry, or error? Holdpoint tells you in CI, without a cluster.

Holdpoint runs native Argo Rollouts `AnalysisTemplate` YAML files offline against deterministic Prometheus fixtures. You get the real decision outcome for empty vectors, `NaN`, `+Inf`/`-Inf`, failure limits, consecutive error retries, and sibling termination before a template ships.

```text
$ holdpoint test examples/empty-vector-guard.test.yaml
SPEC examples/empty-vector-guard.test.yaml (template: empty-vector-comparison)
  PASS unguarded index errors on empty vector while guarded fails (got Failed, as expected)
    metric guarded-rate: phase=Failed count=1 ok=0 fail=1 inconclusive=0 error=0 consec-err=0 steps=[Failed]
      values: [[]]
    metric unguarded-rate: phase=Error count=0 ok=0 fail=0 inconclusive=0 error=1 consec-err=1 steps=[Error]
      reason: could not evaluate successCondition "result[0] >= 0.95": metric result is nil or empty: no data returned from the metric provider
      values: []
SUMMARY 1/1 passed
```

Notice `unguarded-rate` hits `Error` with `count=0` because an unguarded `result[0]` fails expression evaluation on an empty vector. `guarded-rate` returns `Failed` with `count=1`. This example sets `consecutiveErrorLimit: 0`; with the default of `4`, Argo retries every `10s` and errors out on the fifth consecutive error.

## Install and run

Install the CLI with Go 1.26 or newer, then run the bundled examples from a checkout:

```bash
go install github.com/Faizan00parvez/holdpoint/cmd/holdpoint@v0.1.0
git clone https://github.com/Faizan00parvez/holdpoint.git
cd holdpoint
holdpoint test examples/*.test.yaml
```

Or run straight from a local checkout without installing:

```bash
go run ./cmd/holdpoint test examples/*.test.yaml
```

Flags work before or after spec file paths. On Windows PowerShell, Holdpoint expands globs like `examples/*.test.yaml` itself.

```bash
holdpoint test examples/empty-vector-guard.test.yaml --format json
holdpoint --version
holdpoint test --help
```

To run Holdpoint in GitHub Actions against your own specs:

```yaml
- uses: actions/checkout@v4
- uses: actions/setup-go@v5
  with:
    go-version: "1.26"
- run: go install github.com/Faizan00parvez/holdpoint/cmd/holdpoint@v0.1.0
- run: holdpoint test analysis/*.test.yaml
```

## Write a test spec

Point a test spec at an existing `AnalysisTemplate` and supply ordered Prometheus responses per metric. This example mirrors `examples/success-rate.test.yaml` and checks the resolved PromQL query from `examples/success-rate.yaml`:

```yaml
template: ./success-rate.yaml
tests:
  - name: tolerates one bad window
    args:
      service: checkout
    metrics:
      success-rate:
        query: 'sum(rate(http_requests_total{service="checkout",status!~"5.."}[5m])) / sum(rate(http_requests_total{service="checkout"}[5m]))'
        responses:
          - vector: [0.91]
          - vector: [0.98]
          - vector: [0.99]
    expect:
      phase: Successful
      metrics:
        success-rate:
          phase: Successful
          count: 3
          successful: 2
          failed: 1
          error: 0
          consecutiveError: 0
          measurements: [Failed, Successful, Successful]
```

See `examples/consecutive-recovery.test.yaml` for `consecutiveSuccessLimit`, gray-zone `Inconclusive` results, and early completion.

Responses accept one of four shapes. Use `vector` (`[]` for empty vectors, numbers, or `"NaN"`, `"+Inf"`, `"-Inf"`), `scalar`, `error` (simulated Prometheus HTTP 500), or `raw` (a literal `/api/v1/query` JSON payload). Optional `warnings` lists work with `vector` and `scalar` responses.

Every test must include at least one explicit assertion in `expect.phase` or `expect.metrics`, and every entry in `expect.metrics` must set at least one field. Unknown YAML fields and unknown template args are rejected.

If a run terminates early and leaves queued fixture responses unconsumed, Holdpoint records a warning in text and JSON output (`warnings`) without failing the test.

## Exit codes

- `0`: all assertions matched, including tests that expect `phase: Failed`, `phase: Error`, or `phase: Inconclusive`
- `1`: an assertion failed, a resolved query did not match `query`, or fixtures ran out before the run finished
- `2`: invalid CLI flags, bad or assertion-free YAML, invalid `provider.prometheus.address`, unknown args/metrics, unmatched `measurementRetention` rules, or an unsupported Argo Rollouts feature

When multiple spec files are passed, Holdpoint evaluates all of them instead of stopping on the first broken file. Every suite appears in the text or JSON output with relative paths when inside the working directory.

## How it works and why the conformance suite exists

Holdpoint pins `github.com/argoproj/argo-rollouts v1.11.0`. It feeds fixture responses through an in-memory HTTP transport straight into the real Prometheus Go client and Argo Rollouts' own `NewPrometheusProvider`, `ResolveMetricArgs`, `ValidateMetrics`, `GetMeasurementRetentionMetrics`, and condition evaluator.

Because the reconciliation loop in `analysis/analysis.go` (`v1.11.0`) is unexported upstream, `internal/engine/assess.go` is a small port of those helpers adapted for deterministic virtual time. That includes `DefaultErrorRetryInterval` (10s), `DefaultMeasurementHistoryLimit` (10), counter updates, retention trimming, and multi-metric termination. See `NOTICE` and `LICENSE` for Apache-2.0 attribution.

To check the port against real controller behavior, `conformance/` runs 13 separate scenarios against a live Argo Rollouts `v1.11.0` controller in `kind` (`.github/workflows/conformance.yml`). It compares run phases, metric phases, all counters, retained measurement phases and values, and total HTTP call counts between offline Holdpoint and the live controller. Those 13 conformance scenarios are separate from the 3 user-facing specs in `examples/`.

## Scope and explicit rejections (v0.1)

Supported: standalone `AnalysisTemplate` manifests (single-document YAML), literal and default `args`, Prometheus instant queries, single-metric and multi-metric finite fixture sequences, and `measurementRetention` validation and trimming (default limit 10).

Rejected upfront with exit code `2`: non-Prometheus providers, Prometheus range queries (`rangeQuery`, `startTime`, `endTime`, `step`), template-level or metric-level `dryRun`, `valueFrom` args (`secretKeyRef`, `fieldRef`, `podTemplateHashValue`), nested `templates` or `clusterTemplates`, multi-document YAML, non-`AnalysisTemplate` kinds, and invalid `provider.prometheus.address` URLs.

If `provider.prometheus.address` is set, Holdpoint validates that it parses as an `http://` or `https://` URL with a host. Empty addresses are allowed for offline fixtures. Prometheus authentication, TLS configuration, and custom HTTP headers are outside offline simulation scope.

Related upstream work: open Argo Rollouts PRs [#5337](https://github.com/argoproj/argo-rollouts/pull/5337) and [#5338](https://github.com/argoproj/argo-rollouts/pull/5338).

---

## Origin: local Node.js canary lab

Holdpoint started as a local Node.js canary-release experiment before evolving into the Go CLI above. A proxy sends every fifth request to a candidate HTTP service and decides whether to hold, abort back to stable, or promote after 20 candidate responses.

[Open the interactive rollout replay](https://faizan00parvez.github.io/holdpoint/)

With Node.js 22 or newer, run `node run.mjs` to capture a fresh run in `evidence/run.json`, and run `node build-demo.mjs` to rebuild `holdpoint.html` and the GitHub Pages copy in `docs/`.
