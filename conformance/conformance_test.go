//go:build conformance

package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/argoproj/argo-rollouts/pkg/apis/rollouts/v1alpha1"
	analysisutil "github.com/argoproj/argo-rollouts/utils/analysis"

	"github.com/Faizan00parvez/holdpoint/internal/engine"
	"github.com/Faizan00parvez/holdpoint/internal/spec"
)

var analysisRunGVR = schema.GroupVersionResource{
	Group:    "argoproj.io",
	Version:  "v1alpha1",
	Resource: "analysisruns",
}

type fixtureStatus struct {
	Calls  map[string]int `json:"calls"`
	Errors []string       `json:"errors"`
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func strPtr(s string) *string { return &s }
func vecPtr(v ...spec.SampleValue) *[]spec.SampleValue {
	out := make([]spec.SampleValue, len(v))
	copy(out, v)
	return &out
}

func newDynamicClient(t *testing.T) dynamic.Interface {
	t.Helper()
	kubeconfig := os.Getenv("KUBECONFIG")
	if kubeconfig == "" {
		if home, err := os.UserHomeDir(); err == nil {
			kubeconfig = filepath.Join(home, ".kube", "config")
		}
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		t.Fatalf("build kubeconfig: %v", err)
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("create dynamic client: %v", err)
	}
	return client
}

var adminHTTPClient = &http.Client{
	Timeout: 10 * time.Second,
}

func registerMetricFixture(t *testing.T, adminURL, caseID, metric string, fixture spec.MetricFixture) {
	t.Helper()
	body, err := json.Marshal(struct {
		Query     *string         `json:"query,omitempty"`
		Responses []spec.Response `json:"responses"`
	}{
		Query:     fixture.Query,
		Responses: fixture.Responses,
	})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	url := fmt.Sprintf("%s/register/%s/%s", adminURL, caseID, metric)
	resp, err := adminHTTPClient.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s returned %d", url, resp.StatusCode)
	}
}

func getFixtureStatus(t *testing.T, adminURL, caseID string) fixtureStatus {
	t.Helper()
	url := fmt.Sprintf("%s/status/%s", adminURL, caseID)
	resp, err := adminHTTPClient.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	var st fixtureStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return st
}

func TestConformanceAgainstArgoRollouts(t *testing.T) {
	namespace := envOrDefault("CONFORMANCE_NAMESPACE", "holdpoint-conformance")
	adminURL := envOrDefault("FIXTURE_ADMIN_URL", "http://127.0.0.1:18080")
	clusterURL := envOrDefault("FIXTURE_CLUSTER_URL", "http://holdpoint-fixture.holdpoint-conformance.svc.cluster.local:8080")
	client := newDynamicClient(t)

	cases := []struct {
		id   string
		tmpl string
		test spec.Test
	}{
		{
			id: "empty-vector-unguarded",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: empty-vector-unguarded
spec:
  metrics:
    - name: m
      consecutiveErrorLimit: 0
      successCondition: result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name:    "empty-vector-unguarded",
				Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr()}}}},
			},
		},
		{
			id: "empty-vector-guarded",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: empty-vector-guarded
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name:    "empty-vector-guarded",
				Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr()}}}},
			},
		},
		{
			id: "nan-vector",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: nan-vector
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name:    "nan-vector",
				Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{{Vector: vecPtr("NaN")}}}},
			},
		},
		{
			id: "error-vs-count",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: error-vs-count
spec:
  metrics:
    - name: m
      interval: 2s
      count: 2
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name: "error-vs-count",
				Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{
					{Error: strPtr("500 internal error")},
					{Vector: vecPtr("0.99")},
					{Vector: vecPtr("0.98")},
				}}},
			},
		},
		{
			id: "failure-limit-1",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: failure-limit-1
spec:
  metrics:
    - name: m
      interval: 2s
      count: 3
      failureLimit: 1
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name: "failure-limit-1",
				Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{
					{Vector: vecPtr("0.90")},
					{Vector: vecPtr("0.99")},
					{Vector: vecPtr("0.98")},
				}}},
			},
		},
		{
			id: "consecutive-error-limit",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: consecutive-error-limit
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name: "consecutive-error-limit",
				Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{
					{Error: strPtr("500 e1")},
					{Error: strPtr("500 e2")},
					{Error: strPtr("500 e3")},
					{Error: strPtr("500 e4")},
					{Error: strPtr("500 e5")},
				}}},
			},
		},
		{
			id: "csl-exhaustion-inconclusive",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: csl-exhaustion-inconclusive
spec:
  metrics:
    - name: m
      interval: 2s
      count: 3
      failureLimit: 1
      consecutiveSuccessLimit: 2
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name: "csl-exhaustion-inconclusive",
				Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{
					{Vector: vecPtr("0.99")},
					{Vector: vecPtr("0.90")},
					{Vector: vecPtr("0.99")},
				}}},
			},
		},
		{
			id: "csl-exhaustion-failed",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: csl-exhaustion-failed
spec:
  metrics:
    - name: m
      interval: 2s
      count: 3
      failureLimit: -1
      consecutiveSuccessLimit: 2
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name: "csl-exhaustion-failed",
				Metrics: map[string]spec.MetricFixture{"m": {Responses: []spec.Response{
					{Vector: vecPtr("0.99")},
					{Vector: vecPtr("0.90")},
					{Vector: vecPtr("0.99")},
				}}},
			},
		},
		{
			id: "multi-metric-termination",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: multi-metric-termination
spec:
  metrics:
    - name: fast-fail
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: fast
    - name: running-sibling
      interval: 15s
      count: 3
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: slow
    - name: delayed-sibling
      initialDelay: 60s
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: delayed
`,
			test: spec.Test{
				Name: "multi-metric-termination",
				Metrics: map[string]spec.MetricFixture{
					"fast-fail":       {Responses: []spec.Response{{Vector: vecPtr("0.80")}}},
					"running-sibling": {Responses: []spec.Response{{Vector: vecPtr("0.99")}}},
					"delayed-sibling": {Responses: []spec.Response{}},
				},
			},
		},
		{
			id: "args-override-and-default",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: args-override-and-default
spec:
  args:
    - name: env
      value: staging
    - name: service
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: 'rate(http_requests_total{service="{{args.service}}",env="{{args.env}}"}[5m])'
`,
			test: spec.Test{
				Name: "args-override-and-default",
				Args: map[string]string{"service": "checkout"},
				Metrics: map[string]spec.MetricFixture{
					"m": {
						Query:     strPtr(`rate(http_requests_total{service="checkout",env="staging"}[5m])`),
						Responses: []spec.Response{{Vector: vecPtr("0.99")}},
					},
				},
			},
		},
		{
			id: "inconclusive-limit-boundary",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: inconclusive-limit-boundary
spec:
  metrics:
    - name: m
      interval: 1s
      count: 4
      inconclusiveLimit: 1
      successCondition: len(result) > 0 && result[0] >= 0.99
      failureCondition: len(result) > 0 && result[0] < 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name: "inconclusive-limit-boundary",
				Metrics: map[string]spec.MetricFixture{
					"m": {Responses: []spec.Response{
						{Vector: vecPtr("0.97")},
						{Vector: vecPtr("0.995")},
						{Vector: vecPtr("0.96")},
					}},
				},
			},
		},
		{
			id: "initial-delay-and-count-zero",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: initial-delay-and-count-zero
spec:
  metrics:
    - name: m
      initialDelay: 2s
      interval: 1s
      count: 0
      failureLimit: 0
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name: "initial-delay-and-count-zero",
				Metrics: map[string]spec.MetricFixture{
					"m": {Responses: []spec.Response{
						{Vector: vecPtr("0.99")},
						{Vector: vecPtr("0.80")},
					}},
				},
			},
		},
		{
			id: "retention-over-10",
			tmpl: `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: retention-over-10
spec:
  metrics:
    - name: m
      interval: 1s
      count: 12
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`,
			test: spec.Test{
				Name: "retention-over-10",
				Metrics: map[string]spec.MetricFixture{
					"m": {Responses: []spec.Response{
						{Vector: vecPtr("0.95")},
						{Vector: vecPtr("0.96")},
						{Vector: vecPtr("0.97")},
						{Vector: vecPtr("0.98")},
						{Vector: vecPtr("0.99")},
						{Vector: vecPtr("1.00")},
						{Vector: vecPtr("1.01")},
						{Vector: vecPtr("1.02")},
						{Vector: vecPtr("1.03")},
						{Vector: vecPtr("1.04")},
						{Vector: vecPtr("1.05")},
						{Vector: vecPtr("1.06")},
					}},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			tmpl, err := engine.ParseTemplate([]byte(tc.tmpl))
			if err != nil {
				t.Fatalf("ParseTemplate: %v", err)
			}

			eval, err := engine.EvaluateTemplateWithResult(tmpl, tc.test)
			if err != nil {
				t.Fatalf("offline EvaluateTemplateWithResult: %v", err)
			}
			offlineRun := eval.Run

			liveTmpl := tmpl.DeepCopy()
			for i := range liveTmpl.Spec.Metrics {
				m := &liveTmpl.Spec.Metrics[i]
				m.Provider.Prometheus.Address = fmt.Sprintf("%s/case/%s/%s", clusterURL, tc.id, m.Name)
				registerMetricFixture(t, adminURL, tc.id, m.Name, tc.test.Metrics[m.Name])
			}

			runName := fmt.Sprintf("hp-%s-%d", tc.id, time.Now().UnixNano())
			ar, err := analysisutil.NewAnalysisRunFromTemplates(
				[]*v1alpha1.AnalysisTemplate{liveTmpl},
				nil,
				engine.BuildArguments(tc.test.Args),
				nil,
				nil,
				nil,
				nil,
				runName,
				"",
				namespace,
			)
			if err != nil {
				t.Fatalf("NewAnalysisRunFromTemplates: %v", err)
			}
			ar.TypeMeta = metav1.TypeMeta{
				APIVersion: "argoproj.io/v1alpha1",
				Kind:       "AnalysisRun",
			}

			rawObj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(ar)
			if err != nil {
				t.Fatalf("ToUnstructured: %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()

			if _, err := client.Resource(analysisRunGVR).Namespace(namespace).Create(ctx, &unstructured.Unstructured{Object: rawObj}, metav1.CreateOptions{}); err != nil {
				t.Fatalf("create AnalysisRun: %v", err)
			}
			defer func() {
				_ = client.Resource(analysisRunGVR).Namespace(namespace).Delete(context.Background(), runName, metav1.DeleteOptions{})
			}()

			liveRun := waitForCompletion(t, ctx, client, namespace, runName)
			st := getFixtureStatus(t, adminURL, tc.id)
			if len(st.Errors) > 0 {
				t.Fatalf("fixture server errors: %v", st.Errors)
			}

			assertRunsMatch(t, offlineRun, liveRun)
			for _, m := range liveTmpl.Spec.Metrics {
				wantCalls := eval.Attempts[m.Name]
				gotCalls := st.Calls[m.Name]
				if gotCalls != wantCalls {
					t.Errorf("metric %s calls mismatch: offline=%d live=%d", m.Name, wantCalls, gotCalls)
				}
			}
		})
	}
}

func waitForCompletion(t *testing.T, ctx context.Context, client dynamic.Interface, namespace, name string) *v1alpha1.AnalysisRun {
	t.Helper()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		u, err := client.Resource(analysisRunGVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("get AnalysisRun %s: %v", name, err)
		}
		var run v1alpha1.AnalysisRun
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &run); err != nil {
			t.Fatalf("FromUnstructured: %v", err)
		}
		if run.Status.Phase.Completed() {
			return &run
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for AnalysisRun %s (last phase: %s, message: %s)", name, run.Status.Phase, run.Status.Message)
		case <-ticker.C:
		}
	}
}

func assertRunsMatch(t *testing.T, offline, live *v1alpha1.AnalysisRun) {
	t.Helper()
	if offline.Status.Phase != live.Status.Phase {
		t.Fatalf("run phase mismatch: offline=%s live=%s (live message: %s)", offline.Status.Phase, live.Status.Phase, live.Status.Message)
	}

	offMap := make(map[string]v1alpha1.MetricResult, len(offline.Status.MetricResults))
	for _, mr := range offline.Status.MetricResults {
		offMap[mr.Name] = mr
	}
	liveMap := make(map[string]v1alpha1.MetricResult, len(live.Status.MetricResults))
	for _, mr := range live.Status.MetricResults {
		liveMap[mr.Name] = mr
	}
	if len(offMap) != len(liveMap) {
		t.Fatalf("metricResults count mismatch: offline=%d live=%d", len(offMap), len(liveMap))
	}

	for name, om := range offMap {
		lm, ok := liveMap[name]
		if !ok {
			t.Fatalf("metric %q present offline but missing live", name)
		}
		if om.Phase != lm.Phase {
			t.Errorf("metric %s phase: offline=%s live=%s", name, om.Phase, lm.Phase)
		}
		if om.Count != lm.Count || om.Successful != lm.Successful || om.Failed != lm.Failed || om.Inconclusive != lm.Inconclusive || om.Error != lm.Error || om.ConsecutiveError != lm.ConsecutiveError || om.ConsecutiveSuccess != lm.ConsecutiveSuccess {
			t.Errorf("metric %s counters mismatch:\n  offline: count=%d ok=%d fail=%d inc=%d err=%d cerr=%d csucc=%d\n  live:    count=%d ok=%d fail=%d inc=%d err=%d cerr=%d csucc=%d",
				name,
				om.Count, om.Successful, om.Failed, om.Inconclusive, om.Error, om.ConsecutiveError, om.ConsecutiveSuccess,
				lm.Count, lm.Successful, lm.Failed, lm.Inconclusive, lm.Error, lm.ConsecutiveError, lm.ConsecutiveSuccess,
			)
		}
		offPhases := measurementPhases(om.Measurements)
		livePhases := measurementPhases(lm.Measurements)
		if !reflect.DeepEqual(offPhases, livePhases) {
			t.Errorf("metric %s measurements: offline=%v live=%v", name, offPhases, livePhases)
		}
		offValues := measurementValues(om.Measurements)
		liveValues := measurementValues(lm.Measurements)
		if !reflect.DeepEqual(offValues, liveValues) {
			t.Errorf("metric %s measurement values: offline=%v live=%v", name, offValues, liveValues)
		}
	}
}

func measurementPhases(ms []v1alpha1.Measurement) []v1alpha1.AnalysisPhase {
	out := make([]v1alpha1.AnalysisPhase, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Phase)
	}
	return out
}

func measurementValues(ms []v1alpha1.Measurement) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Value)
	}
	return out
}
