<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./assets/banner-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="./assets/banner-light.svg">
  <img src="./assets/banner-light.svg" width="900" alt="Holdpoint, offline tests for Argo Rollouts analysis. An empty Prometheus vector goes through two conditions. result[0] &gt;= 0.95 ends in Error with count=0 and error=1 when consecutiveErrorLimit is 0. len(result) &gt; 0 &amp;&amp; result[0] &gt;= 0.95 ends in Failed with count=1 and fail=1. The run phase is Failed, the spec expects Failed, and CI passes with exit 0.">
</picture>

# Holdpoint

[![ci](https://github.com/Faizan00parvez/holdpoint/actions/workflows/ci.yml/badge.svg)](https://github.com/Faizan00parvez/holdpoint/actions/workflows/ci.yml)
[![conformance](https://github.com/Faizan00parvez/holdpoint/actions/workflows/conformance.yml/badge.svg)](https://github.com/Faizan00parvez/holdpoint/actions/workflows/conformance.yml)
[![Latest release](https://img.shields.io/github/v/release/Faizan00parvez/holdpoint)](https://github.com/Faizan00parvez/holdpoint/releases)
[![Argo Rollouts v1.11.0](https://img.shields.io/badge/Argo%20Rollouts-v1.11.0-orange.svg)](https://github.com/argoproj/argo-rollouts/releases/tag/v1.11.0)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](./LICENSE)

A canary query returns no data. Does your rollout fail, retry, or error? Holdpoint tells you in CI, without a cluster.

It runs your existing `AnalysisTemplate` YAML against Prometheus responses you write down in a test file, then checks the phase and counters Argo Rollouts would end up with.

[Quick start](#quick-start) · [Why Holdpoint](#why-holdpoint) · [Write a test spec](#write-a-test-spec) · [Architecture](#architecture-and-conformance) · [Scope](#supported-and-rejected) · [Contributing](#contributing)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./assets/demo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="./assets/demo-light.svg">
  <img src="./assets/demo-light.svg" width="900" alt="Output of holdpoint test examples/empty-vector-guard.test.yaml. guarded-rate ends in Failed with count=1, unguarded-rate ends in Error with count=0, and the summary is 1/1 passed. The full text is in the section below.">
</picture>

<details>
<summary>Copyable text output</summary>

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

</details>

The test passes because its spec expects the run to end in `Failed`, and it did. `unguarded-rate` errors on the first try because this example sets `consecutiveErrorLimit: 0`.

## Why Holdpoint

These rules are easy to get wrong when you read a template in review. Each row is a test you can run from [`examples/`](./examples).

| What happens | What Argo Rollouts does with it | Result in the example |
| --- | --- | --- |
| The query returns an empty vector and the condition reads `result[0]` | The condition can't be evaluated, so the measurement is an error and not a failure. With `consecutiveErrorLimit: 0`, one is enough to end the metric. | `phase=Error`<br>`count=0 error=1`<br>[`empty-vector-guard.test.yaml`](./examples/empty-vector-guard.test.yaml) |
| Prometheus returns a 500 | The errored measurement does not use up `count`. Argo retries every 10s, and by default the fifth consecutive error ends the metric in `Error`. | `phase=Successful`<br>`count=3 ok=3 error=1`<br>[`success-rate.test.yaml`](./examples/success-rate.test.yaml) |
| One bad window out of three with `failureLimit: 1` | One failure is allowed. A second one fails the metric. | `phase=Successful`<br>`count=3 ok=2 fail=1`<br>[`success-rate.test.yaml`](./examples/success-rate.test.yaml) |

## Quick start

You need Go 1.26.10 or newer. `v0.1.0` has no prebuilt binaries, so install it with `go install` and run the bundled examples from a checkout:

```bash
go install github.com/Faizan00parvez/holdpoint/cmd/holdpoint@v0.1.0
git clone https://github.com/Faizan00parvez/holdpoint.git
cd holdpoint
holdpoint test examples/*.test.yaml
```

To run it from the checkout without installing:

```bash
go run ./cmd/holdpoint test examples/*.test.yaml
```

Add `--format json` for machine-readable output. In PowerShell, Holdpoint expands `*.test.yaml` itself.

### GitHub Actions

Save this as `.github/workflows/analysis.yml` and point the last line at your own specs:

```yaml
name: analysis

on:
  pull_request:

permissions:
  contents: read

jobs:
  holdpoint:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: "1.26"
      - run: go install github.com/Faizan00parvez/holdpoint/cmd/holdpoint@v0.1.0
      - run: holdpoint test analysis/*.test.yaml
```

## Write a test spec

A spec points at an `AnalysisTemplate` and lists the Prometheus responses each metric should receive, in order. The `template` path is relative to the spec file. This is the first test in [`examples/success-rate.test.yaml`](./examples/success-rate.test.yaml):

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

`query` is optional. When you set it, Holdpoint compares it with the PromQL after args are filled in, so a changed label or selector fails the test.

Each response uses exactly one of these shapes:

| Shape | Example | What it simulates |
| --- | --- | --- |
| `vector` | `vector: [0.98]` | An instant vector. Use `[]` for no data. Values can also be `"NaN"`, `"+Inf"`, or `"-Inf"`. |
| `scalar` | `scalar: 0.98` | A single scalar value. |
| `error` | `error: "500 internal error"` | An HTTP 500 from Prometheus. |
| `raw` | `raw: '{"status":...}'` | A literal `/api/v1/query` JSON body. |

You can add a `warnings` list next to `vector` or `scalar` to simulate Prometheus query warnings. If a run ends before using every response, Holdpoint prints a warning and the test can still pass.

Every test needs at least one assertion under `expect`, and unknown fields or args are rejected. For `consecutiveSuccessLimit`, `Inconclusive` results, and runs that finish early, see [`examples/consecutive-recovery.test.yaml`](./examples/consecutive-recovery.test.yaml).

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Every assertion matched, including tests that expect `Failed`, `Error`, or `Inconclusive`. |
| `1` | An assertion failed, a resolved query didn't match `query`, or the responses ran out before the run finished. |
| `2` | Bad CLI flags, an invalid spec or template, no files matching a glob, or an unsupported Argo Rollouts feature. |

If you pass several specs, Holdpoint runs all of them even when one is broken, and `2` takes priority over `1`. Files inside the working directory are reported with relative paths.

## Architecture and conformance

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./assets/architecture-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="./assets/architecture-light.svg">
  <img src="./assets/architecture-light.svg" width="900" alt="Top: your existing pipeline goes from pull request to Holdpoint in GitHub Actions, merge, Argo CD, and Argo Rollouts. Bottom: 13 scenarios, each a template plus fixture responses, run through offline Holdpoint and through a live Argo Rollouts v1.11.0 controller in kind. The results are compared on phases, counters, measurements, and HTTP calls.">
</picture>

Holdpoint imports Argo Rollouts `v1.11.0` as a Go module. Argo's own packages resolve args, validate metrics, call the Prometheus client, and evaluate conditions. Your fixture responses reach that client through an in-memory HTTP transport, and retry intervals run on virtual time, so tests don't wait.

One part is not Argo's code as shipped. The loop that decides when to measure, retry, and stop lives in [`analysis/analysis.go`](https://github.com/argoproj/argo-rollouts/blob/v1.11.0/analysis/analysis.go) and isn't exported, so [`internal/engine/assess.go`](./internal/engine/assess.go) is a port of it. A port can drift from the original, which is why the conformance suite exists.

[`conformance/conformance_test.go`](./conformance/conformance_test.go) runs 13 scenarios through Holdpoint and through a real Argo Rollouts `v1.11.0` controller in `kind`. It compares run and metric phases, every counter, retained measurements and their values, and the number of HTTP calls. The [conformance workflow](./.github/workflows/conformance.yml) runs it when the engine, the suite, or the Go dependencies change. These scenarios are separate from the specs in `examples/`.

## Supported and rejected

Holdpoint exits with code `2` when a template uses an explicitly rejected feature below. It doesn't skip those fields and give you a result anyway.

| Supported | Rejected |
| --- | --- |
| `AnalysisTemplate`, one YAML document per file | Other kinds, including `ClusterAnalysisTemplate`, and multi-document YAML |
| Literal and default `args` | `valueFrom` args (`secretKeyRef`, `fieldRef`, `podTemplateHashValue`) |
| Prometheus instant queries | Prometheus range queries (`rangeQuery`, `startTime`, `endTime`, `step`) and every other metric provider |
| One or more metrics, each with a finite list of responses | Nested `templates` and `clusterTemplates` |
| `measurementRetention`, with Argo's default limit of 10 | `dryRun` on the template or on a metric |

A Prometheus `address` can be empty. If you set one, it must be an `http://` or `https://` URL with a host, but Holdpoint never connects to it. Authentication, TLS settings, and custom headers are not tested.

## Contributing

[`CONTRIBUTING.md`](./CONTRIBUTING.md) covers the offline checks and how to run the conformance suite locally. Report security problems through [`SECURITY.md`](./SECURITY.md), not a public issue.

If you have a template that behaved in a way you didn't expect on a real cluster, send it through the [policy edge case form](https://github.com/Faizan00parvez/holdpoint/issues/new?template=policy_edge_case.yml). Those cases can become new conformance scenarios.

Related upstream work in Argo Rollouts: [#5337](https://github.com/argoproj/argo-rollouts/pull/5337) adds Prometheus vector edge-case tests, and [#5338](https://github.com/argoproj/argo-rollouts/pull/5338) clarifies how errors interact with `count` and the consecutive limits.

## Origin

Holdpoint began as a small Node.js canary experiment, which is still in [`lab/`](./lab/README.md). You can step through a recorded run in the [interactive replay](https://faizan00parvez.github.io/holdpoint/).

## License

Apache-2.0. See [`LICENSE`](./LICENSE) and [`NOTICE`](./NOTICE) for the Argo Rollouts attribution.
