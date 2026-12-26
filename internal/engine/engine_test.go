package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Faizan00parvez/holdpoint/internal/prommock"
	"github.com/Faizan00parvez/holdpoint/internal/spec"
	"github.com/argoproj/argo-rollouts/pkg/apis/rollouts/v1alpha1"
)

func strPtr(s string) *string                    { return &s }
func i32Ptr(v int32) *int32                      { return &v }
func svPtr(s spec.SampleValue) *spec.SampleValue { return &s }
func vecPtr(v ...spec.SampleValue) *[]spec.SampleValue {
	out := make([]spec.SampleValue, len(v))
	copy(out, v)
	return &out
}

func mustParseTemplate(t *testing.T, yml string) *v1alpha1.AnalysisTemplate {
	t.Helper()
	tmpl, err := ParseTemplate([]byte(yml))
	if err != nil {
		t.Fatalf("ParseTemplate failed: %v", err)
	}
	return tmpl
}

func runExpectPass(t *testing.T, tmplYAML string, tc spec.Test) *v1alpha1.AnalysisRun {
	t.Helper()
	tmpl := mustParseTemplate(t, tmplYAML)
	s := &spec.Spec{Tests: []spec.Test{tc}}
	suite, err := RunSpec(s, tmpl)
	if err != nil {
		t.Fatalf("RunSpec returned unexpected error: %v", err)
	}
	if !suite.Passed {
		t.Fatalf("test %q failed: err=%q failures=%v metrics=%+v", tc.Name, suite.Tests[0].Error, suite.Tests[0].Failures, suite.Tests[0].Metrics)
	}
	run, err := EvaluateTemplate(tmpl, tc)
	if err != nil {
		t.Fatalf("EvaluateTemplate failed: %v", err)
	}
	return run
}

func TestEdgeCaseChecklist(t *testing.T) {
	t.Run("1_empty_vector_unguarded_errors", func(t *testing.T) {
		tmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: empty-unguarded
spec:
  metrics:
    - name: m
      consecutiveErrorLimit: 0
      successCondition: result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, tmpl, spec.Test{
			Name: "empty unguarded",
			Metrics: map[string]spec.MetricFixture{
				"m": {Responses: []spec.Response{{Vector: vecPtr()}}},
			},
			Expect: spec.Expectation{
				Phase: strPtr("Error"),
				Metrics: map[string]spec.MetricExpectation{
					"m": {Phase: strPtr("Error"), Count: i32Ptr(0), Error: i32Ptr(1), ConsecutiveError: i32Ptr(1), Measurements: []string{"Error"}},
				},
			},
		})
	})

	t.Run("2_empty_vector_guarded_success_and_fail", func(t *testing.T) {
		passTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: empty-guarded-pass
spec:
  metrics:
    - name: m
      successCondition: len(result) == 0 || result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, passTmpl, spec.Test{
			Name:    "empty guarded pass",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr()}}}},
			Expect: spec.Expectation{
				Phase: strPtr("Successful"),
				Metrics: map[string]spec.MetricExpectation{
					"m": {Phase: strPtr("Successful"), Count: i32Ptr(1), Successful: i32Ptr(1), Measurements: []string{"Successful"}},
				},
			},
		})

		failTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: empty-guarded-fail
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, failTmpl, spec.Test{
			Name:    "empty guarded fail",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr()}}}},
			Expect: spec.Expectation{
				Phase: strPtr("Failed"),
				Metrics: map[string]spec.MetricExpectation{
					"m": {Phase: strPtr("Failed"), Count: i32Ptr(1), Failed: i32Ptr(1), Measurements: []string{"Failed"}},
				},
			},
		})
	})

	t.Run("3_nan_in_vector_and_scalar", func(t *testing.T) {
		vecTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: nan-vec
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, vecTmpl, spec.Test{
			Name:    "nan vec fails >= 0.95",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("NaN")}}}},
			Expect:  spec.Expectation{Phase: strPtr("Failed")},
		})

		vecGuardTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: nan-vec-guard
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && isNaN(result[0])
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, vecGuardTmpl, spec.Test{
			Name:    "nan vec detected by isNaN",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("NaN")}}}},
			Expect:  spec.Expectation{Phase: strPtr("Successful")},
		})

		scalarTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: nan-scalar
spec:
  metrics:
    - name: m
      successCondition: isNaN(result)
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, scalarTmpl, spec.Test{
			Name:    "nan scalar detected by isNaN",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Scalar: svPtr("NaN")}}}},
			Expect:  spec.Expectation{Phase: strPtr("Successful")},
		})
	})

	t.Run("4_pos_and_neg_inf_in_vector_and_scalar", func(t *testing.T) {
		vecTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: inf-vec
spec:
  metrics:
    - name: m
      interval: 10s
      count: 2
      successCondition: len(result) > 0 && !isInf(result[0]) && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, vecTmpl, spec.Test{
			Name: "pos inf rejected by !isInf",
			Metrics: map[string]spec.MetricFixture{
				"m": {Responses: []spec.Response{{Vector: vecPtr("+Inf")}}},
			},
			Expect: spec.Expectation{
				Phase:   strPtr("Failed"),
				Metrics: map[string]spec.MetricExpectation{"m": {Count: i32Ptr(1), Failed: i32Ptr(1)}},
			},
		})

		scalarTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: inf-scalar
spec:
  metrics:
    - name: m
      interval: 10s
      count: 2
      failureLimit: 1
      successCondition: result >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, scalarTmpl, spec.Test{
			Name: "pos inf passes and neg inf fails >= 0.95",
			Metrics: map[string]spec.MetricFixture{
				"m": {Responses: []spec.Response{{Scalar: svPtr("+Inf")}, {Scalar: svPtr("-Inf")}}},
			},
			Expect: spec.Expectation{
				Phase:   strPtr("Successful"),
				Metrics: map[string]spec.MetricExpectation{"m": {Count: i32Ptr(2), Successful: i32Ptr(1), Failed: i32Ptr(1), Measurements: []string{"Successful", "Failed"}}},
			},
		})
	})

	t.Run("5_and_9_error_does_not_consume_count_resets_consecutive_success_and_error", func(t *testing.T) {
		tmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: error-semantics
spec:
  metrics:
    - name: m
      interval: 5m
      count: 2
      consecutiveSuccessLimit: 2
      failureLimit: 0
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		run := runExpectPass(t, tmpl, spec.Test{
			Name: "error resets consecutiveSuccess and non-error resets consecutiveError",
			Metrics: map[string]spec.MetricFixture{
				"m": {Responses: []spec.Response{
					{Vector: vecPtr("0.99")},
					{Error: strPtr("500 internal error")},
					{Vector: vecPtr("0.99")},
				}},
			},
			Expect: spec.Expectation{
				Phase: strPtr("Inconclusive"),
				Metrics: map[string]spec.MetricExpectation{
					"m": {
						Phase:            strPtr("Inconclusive"),
						Count:            i32Ptr(2),
						Successful:       i32Ptr(2),
						Failed:           i32Ptr(0),
						Error:            i32Ptr(1),
						ConsecutiveError: i32Ptr(0),
						Measurements:     []string{"Successful", "Error", "Successful"},
					},
				},
			},
		})

		// Confirm DefaultErrorRetryInterval (10s) overrode interval (5m) after measurement 2 (Error).
		ms := run.Status.MetricResults[0].Measurements
		if got := ms[2].StartedAt.Sub(ms[1].FinishedAt.Time); got.Seconds() != 10 {
			t.Fatalf("expected 10s error retry interval, got %v", got)
		}
	})

	t.Run("6_failure_limit_1_tolerates_first_fails_second", func(t *testing.T) {
		tmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: fail-limit-1
spec:
  metrics:
    - name: m
      interval: 10s
      count: 3
      failureLimit: 1
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, tmpl, spec.Test{
			Name:    "tolerates one failure",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.90")}, {Vector: vecPtr("0.99")}, {Vector: vecPtr("0.98")}}}},
			Expect: spec.Expectation{
				Phase:   strPtr("Successful"),
				Metrics: map[string]spec.MetricExpectation{"m": {Count: i32Ptr(3), Successful: i32Ptr(2), Failed: i32Ptr(1)}},
			},
		})
		runExpectPass(t, tmpl, spec.Test{
			Name:    "fails on second failure",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.90")}, {Vector: vecPtr("0.88")}}}},
			Expect: spec.Expectation{
				Phase:   strPtr("Failed"),
				Metrics: map[string]spec.MetricExpectation{"m": {Count: i32Ptr(2), Failed: i32Ptr(2)}},
			},
		})
	})

	t.Run("7_inconclusive_limit_0_exceeded_on_first", func(t *testing.T) {
		tmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: inc-limit-0
spec:
  metrics:
    - name: m
      interval: 10s
      count: 3
      inconclusiveLimit: 0
      successCondition: len(result) > 0 && result[0] >= 0.99
      failureCondition: len(result) > 0 && result[0] < 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, tmpl, spec.Test{
			Name:    "first inconclusive stops run",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.97")}}}},
			Expect: spec.Expectation{
				Phase:   strPtr("Inconclusive"),
				Metrics: map[string]spec.MetricExpectation{"m": {Count: i32Ptr(1), Inconclusive: i32Ptr(1), Measurements: []string{"Inconclusive"}}},
			},
		})
	})

	t.Run("8_default_consecutive_error_limit_4_tolerates_4_errors_5th", func(t *testing.T) {
		tmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: default-cerr
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, tmpl, spec.Test{
			Name: "4 errors then success passes",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{
				{Error: strPtr("500 e1")},
				{Error: strPtr("500 e2")},
				{Error: strPtr("500 e3")},
				{Error: strPtr("500 e4")},
				{Vector: vecPtr("0.99")},
			}}},
			Expect: spec.Expectation{
				Phase: strPtr("Successful"),
				Metrics: map[string]spec.MetricExpectation{
					"m": {Phase: strPtr("Successful"), Count: i32Ptr(1), Successful: i32Ptr(1), Error: i32Ptr(4), ConsecutiveError: i32Ptr(0)},
				},
			},
		})
		runExpectPass(t, tmpl, spec.Test{
			Name: "5th consecutive error fails with Error",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{
				{Error: strPtr("500 e1")},
				{Error: strPtr("500 e2")},
				{Error: strPtr("500 e3")},
				{Error: strPtr("500 e4")},
				{Error: strPtr("500 e5")},
			}}},
			Expect: spec.Expectation{
				Phase: strPtr("Error"),
				Metrics: map[string]spec.MetricExpectation{
					"m": {Phase: strPtr("Error"), Count: i32Ptr(0), Error: i32Ptr(5), ConsecutiveError: i32Ptr(5)},
				},
			},
		})
	})

	t.Run("10_and_11_consecutive_success_exhaustion_inconclusive_vs_failed", func(t *testing.T) {
		incTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: csl-inc
spec:
  metrics:
    - name: m
      interval: 10s
      count: 3
      failureLimit: 1
      consecutiveSuccessLimit: 2
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, incTmpl, spec.Test{
			Name:    "uninterrupted streak completes early",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.99")}, {Vector: vecPtr("0.99")}}}},
			Expect: spec.Expectation{
				Phase:   strPtr("Successful"),
				Metrics: map[string]spec.MetricExpectation{"m": {Count: i32Ptr(2), Successful: i32Ptr(2)}},
			},
		})
		runExpectPass(t, incTmpl, spec.Test{
			Name:    "exhausted before streak with failureLimit >= 0 is Inconclusive",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.99")}, {Vector: vecPtr("0.90")}, {Vector: vecPtr("0.99")}}}},
			Expect: spec.Expectation{
				Phase:   strPtr("Inconclusive"),
				Metrics: map[string]spec.MetricExpectation{"m": {Count: i32Ptr(3), Successful: i32Ptr(2), Failed: i32Ptr(1)}},
			},
		})

		failTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: csl-fail
spec:
  metrics:
    - name: m
      interval: 10s
      count: 3
      failureLimit: -1
      consecutiveSuccessLimit: 2
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, failTmpl, spec.Test{
			Name:    "exhausted before streak with failureLimit -1 is Failed",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.99")}, {Vector: vecPtr("0.90")}, {Vector: vecPtr("0.99")}}}},
			Expect: spec.Expectation{
				Phase:   strPtr("Failed"),
				Metrics: map[string]spec.MetricExpectation{"m": {Count: i32Ptr(3), Successful: i32Ptr(2), Failed: i32Ptr(1)}},
			},
		})
	})

	t.Run("12_and_13_both_conditions_true_or_both_false", func(t *testing.T) {
		bothTrueTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: both-true
spec:
  metrics:
    - name: m
      successCondition: result[0] >= 0.5
      failureCondition: result[0] <= 0.9
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, bothTrueTmpl, spec.Test{
			Name:    "both true returns Failed",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.7")}}}},
			Expect:  spec.Expectation{Phase: strPtr("Failed")},
		})

		bothFalseTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: both-false
spec:
  metrics:
    - name: m
      successCondition: result[0] >= 0.99
      failureCondition: result[0] < 0.5
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, bothFalseTmpl, spec.Test{
			Name:    "both false returns Inconclusive",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.7")}}}},
			Expect:  spec.Expectation{Phase: strPtr("Inconclusive")},
		})
	})

	t.Run("14_default_count_1_vs_interval_without_count_exhaustion", func(t *testing.T) {
		oneShotTmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: one-shot
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
		runExpectPass(t, oneShotTmpl, spec.Test{
			Name:    "default effective count is 1",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.99")}}}},
			Expect: spec.Expectation{
				Phase:   strPtr("Successful"),
				Metrics: map[string]spec.MetricExpectation{"m": {Count: i32Ptr(1)}},
			},
		})

		infiniteTmpl := mustParseTemplate(t, `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: infinite
spec:
  metrics:
    - name: m
      interval: 10s
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`)
		_, err := EvaluateTemplate(infiniteTmpl, spec.Test{
			Name:    "infinite exhausts fixture",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.99")}, {Vector: vecPtr("0.99")}}}},
		})
		if !errors.Is(err, prommock.ErrFixtureExhausted) {
			t.Fatalf("expected ErrFixtureExhausted, got %v", err)
		}
	})
}

func TestArgsRawMultiMetricAndQueryMismatch(t *testing.T) {
	t.Run("args_default_override_and_raw_json", func(t *testing.T) {
		tmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: templated
spec:
  args:
    - name: service
      value: default-svc
    - name: env
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: 'rate(ok{service="{{args.service}}",env="{{args.env}}"}[5m])'
`
		expectedQ := `rate(ok{service="default-svc",env="prod"}[5m])`
		runExpectPass(t, tmpl, spec.Test{
			Name: "uses default arg and raw response",
			Args: map[string]string{"env": "prod"},
			Metrics: map[string]spec.MetricFixture{
				"m": {
					Query: &expectedQ,
					Responses: []spec.Response{{
						Raw: strPtr(`{"status":"success","warnings":["slow"],"data":{"resultType":"vector","result":[{"metric":{},"value":[1700000000,"0.98"]}]}}`),
					}},
				},
			},
			Expect: spec.Expectation{Phase: strPtr("Successful")},
		})
	})

	t.Run("query_mismatch_not_swallowed", func(t *testing.T) {
		tmpl := mustParseTemplate(t, `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: q-check
spec:
  args:
    - name: service
  metrics:
    - name: m
      consecutiveErrorLimit: 0
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: 'rate(ok{service="{{args.service}}"}[5m])'
`)
		wrong := `rate(ok{service="payments"}[5m])`
		suite, err := RunSpec(&spec.Spec{
			Tests: []spec.Test{{
				Name: "mismatch fails test directly",
				Args: map[string]string{"service": "checkout"},
				Metrics: map[string]spec.MetricFixture{
					"m": {Query: &wrong, Responses: []spec.Response{{Vector: vecPtr("0.99")}}},
				},
				Expect: spec.Expectation{Phase: strPtr("Error")},
			}},
		}, tmpl)
		if err != nil {
			t.Fatalf("unexpected ConfigError: %v", err)
		}
		if suite.Passed || !strings.Contains(suite.Tests[0].Error, "promql query mismatch") {
			t.Fatalf("expected query mismatch failure, got %+v", suite.Tests[0])
		}
	})

	t.Run("multi_metric_sibling_termination", func(t *testing.T) {
		tmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: multi
spec:
  metrics:
    - name: fast-fail
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: fast
    - name: running-sibling
      interval: 10s
      count: 3
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: slow
    - name: delayed-sibling
      initialDelay: 30s
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: delayed
`
		run := runExpectPass(t, tmpl, spec.Test{
			Name: "failing metric terminates running sibling without extra query",
			Metrics: map[string]spec.MetricFixture{
				"fast-fail":       {Responses: []spec.Response{{Vector: vecPtr("0.80")}}},
				"running-sibling": {Responses: []spec.Response{{Vector: vecPtr("0.99")}}},
				"delayed-sibling": {Responses: []spec.Response{}},
			},
			Expect: spec.Expectation{
				Phase: strPtr("Failed"),
				Metrics: map[string]spec.MetricExpectation{
					"fast-fail":       {Phase: strPtr("Failed"), Count: i32Ptr(1), Failed: i32Ptr(1)},
					"running-sibling": {Phase: strPtr("Successful"), Count: i32Ptr(1), Successful: i32Ptr(1), Measurements: []string{"Successful"}},
				},
			},
		})
		for _, mr := range run.Status.MetricResults {
			if mr.Name == "delayed-sibling" {
				t.Fatalf("delayed-sibling should not have recorded a MetricResult when terminated before initialDelay")
			}
		}
	})

	t.Run("zero_vs_omitted_assertion_fields", func(t *testing.T) {
		tmpl := mustParseTemplate(t, `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: zero-check
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`)
		// Omitted error passes even when error == 1.
		runExpectPass(t, `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: zero-check
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`, spec.Test{
			Name:    "omitted error ignored",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Error: strPtr("500 err")}, {Vector: vecPtr("0.99")}}}},
			Expect:  spec.Expectation{Phase: strPtr("Successful")},
		})

		// Explicit error: 0 fails when error == 1.
		suite, err := RunSpec(&spec.Spec{
			Tests: []spec.Test{{
				Name:    "explicit zero fails",
				Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Error: strPtr("500 err")}, {Vector: vecPtr("0.99")}}}},
				Expect: spec.Expectation{
					Phase:   strPtr("Successful"),
					Metrics: map[string]spec.MetricExpectation{"m": {Error: i32Ptr(0)}},
				},
			}},
		}, tmpl)
		if err != nil {
			t.Fatal(err)
		}
		if suite.Passed || len(suite.Tests[0].Failures) != 1 || !strings.Contains(suite.Tests[0].Failures[0], "error: got 1, want 0") {
			t.Fatalf("expected explicit 0 assertion failure, got %+v", suite.Tests[0])
		}
	})
}

func TestRejectUnsupportedTemplates(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "ClusterAnalysisTemplate",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: ClusterAnalysisTemplate\nmetadata:\n  name: x\nspec:\n  metrics: []\n",
			want: "only AnalysisTemplate is supported",
		},
		{
			name: "Rollout kind",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: Rollout\nmetadata:\n  name: x\n",
			want: "only AnalysisTemplate is supported",
		},
		{
			name: "template-level dryRun",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  dryRun:\n    - metricName: m\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n",
			want: "spec.dryRun",
		},
		{
			name: "metric-level dryRun",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  metrics:\n    - name: m\n      dryRun: true\n      provider:\n        prometheus:\n          query: up\n",
			want: "dryRun",
		},
		{
			name: "rangeQuery",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n          rangeQuery:\n            start: now() - duration(\"5m\")\n            end: now()\n            step: 30s\n",
			want: "rangeQuery",
		},
		{
			name: "rangeQuery startTime shorthand",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n          startTime: 100\n",
			want: "rangeQuery",
		},
		{
			name: "non-prometheus provider",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  metrics:\n    - name: m\n      provider:\n        web:\n          url: http://example.com\n",
			want: "non-Prometheus provider",
		},
		{
			name: "secretKeyRef arg",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  args:\n    - name: token\n      valueFrom:\n        secretKeyRef:\n          name: s\n          key: k\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n",
			want: "valueFrom",
		},
		{
			name: "fieldRef arg",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  args:\n    - name: ns\n      valueFrom:\n        fieldRef:\n          fieldPath: metadata.namespace\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n",
			want: "valueFrom",
		},
		{
			name: "podTemplateHashValue arg",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  args:\n    - name: hash\n      valueFrom:\n        podTemplateHashValue: Latest\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n",
			want: "valueFrom",
		},
		{
			name: "nested templates",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  templates:\n    - templateName: inner\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n",
			want: "nested spec.templates",
		},
		{
			name: "clusterTemplates",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  clusterTemplates:\n    - templateName: inner\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n",
			want: "spec.clusterTemplates",
		},
		{
			name: "duplicate metric names",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n    - name: m\n      provider:\n        prometheus:\n          query: up\n",
			want: "duplicate metric name",
		},
		{
			name: "multi-document template yaml",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n---\napiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: y\nspec:\n  metrics:\n    - name: m\n      provider:\n        prometheus:\n          query: up\n",
			want: "multiple YAML documents",
		},
		{
			name: "unmatched measurementRetention rule",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  measurementRetention:\n    - metricName: error-rate\n      limit: 5\n  metrics:\n    - name: success-rate\n      provider:\n        prometheus:\n          query: up\n",
			want: "Rule didn't match any metric name(s)",
		},
		{
			name: "duplicate measurementRetention rule",
			yaml: "apiVersion: argoproj.io/v1alpha1\nkind: AnalysisTemplate\nmetadata:\n  name: x\nspec:\n  measurementRetention:\n    - metricName: success-rate\n      limit: 5\n    - metricName: success-rate\n      limit: 3\n  metrics:\n    - name: success-rate\n      provider:\n        prometheus:\n          query: up\n",
			want: "same name 'success-rate'",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseTemplate([]byte(tc.yaml))
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) {
				t.Fatalf("expected ConfigError, got %T (%v)", err, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

func TestResolvedPrometheusAddressValidation(t *testing.T) {
	t.Run("templated address resolves before validation", func(t *testing.T) {
		tmpl := mustParseTemplate(t, `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: templated-addr
spec:
  args:
    - name: prometheus
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          address: "{{args.prometheus}}"
          query: up
`)
		run, err := EvaluateTemplate(tmpl, spec.Test{
			Name: "templated-addr",
			Args: map[string]string{"prometheus": "http://prom.internal:9090"},
			Metrics: map[string]spec.MetricFixture{
				"m": {Responses: []spec.Response{{Vector: vecPtr("0.99")}}},
			},
			Expect: spec.Expectation{Phase: strPtr("Successful")},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if run.Status.Phase != "Successful" {
			t.Fatalf("got phase %s, want Successful", run.Status.Phase)
		}
	})

	badCases := []struct {
		name string
		addr string
		want string
	}{
		{name: "invalid scheme", addr: "ftp://prom.local:9090", want: "scheme must be http or https"},
		{name: "missing host", addr: "http://", want: "host is required"},
		{name: "port only host", addr: "http://:9090", want: "host is required"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl := mustParseTemplate(t, fmt.Sprintf(`
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: bad-addr
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          address: %q
          query: up
`, tc.addr))
			_, err := EvaluateTemplate(tmpl, spec.Test{
				Name: "bad-addr",
				Metrics: map[string]spec.MetricFixture{
					"m": {Responses: []spec.Response{{Vector: vecPtr("0.99")}}},
				},
				Expect: spec.Expectation{Phase: strPtr("Successful")},
			})
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) {
				t.Fatalf("expected ConfigError, got %T (%v)", err, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

func TestMeasurementRetentionUnknownArgsAndUnusedWarnings(t *testing.T) {
	t.Run("default_retention_trims_over_10_and_keeps_counters_and_attempts", func(t *testing.T) {
		tmpl := mustParseTemplate(t, `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: retention-default
spec:
  metrics:
    - name: m
      interval: 1s
      count: 12
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`)
		resps := make([]spec.Response, 12)
		for i := range resps {
			resps[i] = spec.Response{Vector: vecPtr("0.99")}
		}
		eval, err := EvaluateTemplateWithResult(tmpl, spec.Test{
			Name:    "default retention 10",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: resps}},
			Expect:  spec.Expectation{Phase: strPtr("Successful")},
		})
		if err != nil {
			t.Fatalf("EvaluateTemplateWithResult failed: %v", err)
		}
		mr := eval.Run.Status.MetricResults[0]
		if mr.Count != 12 || mr.Successful != 12 {
			t.Fatalf("expected cumulative count/successful 12, got count=%d ok=%d", mr.Count, mr.Successful)
		}
		if len(mr.Measurements) != DefaultMeasurementHistoryLimit {
			t.Fatalf("expected %d retained measurements, got %d", DefaultMeasurementHistoryLimit, len(mr.Measurements))
		}
		if eval.Attempts["m"] != 12 {
			t.Fatalf("expected 12 attempts, got %d", eval.Attempts["m"])
		}
	})

	t.Run("custom_retention_limit_keeps_latest_entries", func(t *testing.T) {
		tmpl := mustParseTemplate(t, `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: retention-custom
spec:
  measurementRetention:
    - metricName: m
      limit: 3
  metrics:
    - name: m
      interval: 1s
      count: 6
      failureLimit: 2
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`)
		resps := []spec.Response{
			{Vector: vecPtr("0.99")},
			{Vector: vecPtr("0.90")},
			{Vector: vecPtr("0.99")},
			{Vector: vecPtr("0.91")},
			{Vector: vecPtr("0.99")},
			{Vector: vecPtr("0.99")},
		}
		eval, err := EvaluateTemplateWithResult(tmpl, spec.Test{
			Name:    "custom retention 3",
			Metrics: map[string]spec.MetricFixture{"m": {Responses: resps}},
			Expect:  spec.Expectation{Phase: strPtr("Successful")},
		})
		if err != nil {
			t.Fatalf("EvaluateTemplateWithResult failed: %v", err)
		}
		mr := eval.Run.Status.MetricResults[0]
		if mr.Count != 6 || mr.Successful != 4 || mr.Failed != 2 {
			t.Fatalf("unexpected counters: count=%d ok=%d fail=%d", mr.Count, mr.Successful, mr.Failed)
		}
		if len(mr.Measurements) != 3 {
			t.Fatalf("expected 3 retained measurements, got %d", len(mr.Measurements))
		}
		wantPhases := []v1alpha1.AnalysisPhase{
			v1alpha1.AnalysisPhaseFailed,
			v1alpha1.AnalysisPhaseSuccessful,
			v1alpha1.AnalysisPhaseSuccessful,
		}
		for i, want := range wantPhases {
			if mr.Measurements[i].Phase != want {
				t.Fatalf("retained measurement[%d] = %s, want %s", i, mr.Measurements[i].Phase, want)
			}
		}
		if eval.Attempts["m"] != 6 {
			t.Fatalf("expected 6 attempts, got %d", eval.Attempts["m"])
		}
	})

	t.Run("unknown_arg_returns_config_error", func(t *testing.T) {
		tmpl := mustParseTemplate(t, `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: arg-check
spec:
  args:
    - name: service
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: 'up{service="{{args.service}}"}'
`)
		_, err := EvaluateTemplate(tmpl, spec.Test{
			Name:    "unknown arg",
			Args:    map[string]string{"service": "checkout", "typo": "1"},
			Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("0.99")}}}},
		})
		var cfgErr *ConfigError
		if !errors.As(err, &cfgErr) || !strings.Contains(err.Error(), `unknown arg "typo"`) {
			t.Fatalf("expected ConfigError for unknown arg, got %T (%v)", err, err)
		}
	})

	t.Run("unused_fixture_responses_emit_warning_without_failing", func(t *testing.T) {
		tmpl := mustParseTemplate(t, `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: unused-warn
spec:
  metrics:
    - name: m
      interval: 1s
      count: 3
      failureLimit: 0
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`)
		suite, err := RunSpec(&spec.Spec{
			Tests: []spec.Test{{
				Name: "early failure leaves unused fixtures",
				Metrics: map[string]spec.MetricFixture{
					"m": {Responses: []spec.Response{
						{Vector: vecPtr("0.80")},
						{Vector: vecPtr("0.99")},
						{Vector: vecPtr("0.99")},
					}},
				},
				Expect: spec.Expectation{Phase: strPtr("Failed")},
			}},
		}, tmpl)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !suite.Passed {
			t.Fatalf("unused fixtures must not fail passing test: %+v", suite.Tests[0])
		}
		if len(suite.Tests[0].Warnings) != 1 || !strings.Contains(suite.Tests[0].Warnings[0], "2 of 3 fixture response(s) unused") {
			t.Fatalf("unexpected warnings: %v", suite.Tests[0].Warnings)
		}
	})
}
