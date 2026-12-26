package engine

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/argoproj/argo-rollouts/metricproviders/prometheus"
	"github.com/argoproj/argo-rollouts/pkg/apis/rollouts/v1alpha1"
	analysisutil "github.com/argoproj/argo-rollouts/utils/analysis"

	"github.com/Faizan00parvez/holdpoint/internal/prommock"
	"github.com/Faizan00parvez/holdpoint/internal/spec"
)

const (
	// ArgoRolloutsVersion is the pinned upstream Argo Rollouts module version.
	ArgoRolloutsVersion = "v1.11.0"
	defaultStartEpoch   = 1700000000
	maxReconcileRounds  = 10000
)

// SuiteResult holds the outcome of running all tests in one spec file.
type SuiteResult struct {
	SpecPath     string       `json:"specPath"`
	TemplatePath string       `json:"templatePath,omitempty"`
	TemplateName string       `json:"templateName,omitempty"`
	Passed       bool         `json:"passed"`
	Error        string       `json:"error,omitempty"`
	Tests        []TestResult `json:"tests,omitempty"`
}

// TestResult holds the actual run outcome and assertion failures for one test case.
type TestResult struct {
	Name     string         `json:"name"`
	Passed   bool           `json:"passed"`
	Phase    string         `json:"phase"`
	Message  string         `json:"message,omitempty"`
	Error    string         `json:"error,omitempty"`
	Metrics  []MetricReport `json:"metrics"`
	Failures []string       `json:"failures,omitempty"`
	Warnings []string       `json:"warnings,omitempty"`
}

// MetricReport holds deterministic per-metric counters and measurement phases.
type MetricReport struct {
	Name             string   `json:"name"`
	Phase            string   `json:"phase"`
	Message          string   `json:"message,omitempty"`
	Attempts         int      `json:"attempts"`
	Count            int32    `json:"count"`
	Successful       int32    `json:"successful"`
	Failed           int32    `json:"failed"`
	Inconclusive     int32    `json:"inconclusive"`
	Error            int32    `json:"error"`
	ConsecutiveError int32    `json:"consecutiveError"`
	Measurements     []string `json:"measurements"`
	Values           []string `json:"values"`
}

// EvaluationResult holds the final AnalysisRun plus harness metadata not stored on the CRD.
type EvaluationResult struct {
	Run      *v1alpha1.AnalysisRun
	Attempts map[string]int
	Warnings []string
}

// RunSpecFile loads a spec file and its referenced AnalysisTemplate, then executes all tests.
func RunSpecFile(specPath string) (*SuiteResult, error) {
	s, err := spec.LoadFile(specPath)
	if err != nil {
		return nil, &ConfigError{Msg: "invalid spec", Err: err}
	}
	tmpl, err := LoadTemplateFile(s.TemplatePath)
	if err != nil {
		return nil, err
	}
	return RunSpec(s, tmpl)
}

// RunSpec validates the spec against tmpl and executes all tests in spec order.
func RunSpec(s *spec.Spec, tmpl *v1alpha1.AnalysisTemplate) (*SuiteResult, error) {
	if err := ValidateTemplate(tmpl); err != nil {
		return nil, err
	}
	knownMetrics := make(map[string]struct{}, len(tmpl.Spec.Metrics))
	for _, m := range tmpl.Spec.Metrics {
		knownMetrics[m.Name] = struct{}{}
	}

	suite := &SuiteResult{
		SpecPath:     s.Path,
		TemplatePath: s.TemplatePath,
		TemplateName: tmpl.Name,
		Passed:       true,
		Tests:        make([]TestResult, 0, len(s.Tests)),
	}

	for _, tc := range s.Tests {
		for mName := range tc.Metrics {
			if _, ok := knownMetrics[mName]; !ok {
				return nil, configErrorf("test %q: metrics references unknown metric %q (not in template %q)", tc.Name, mName, tmpl.Name)
			}
		}
		for mName := range tc.Expect.Metrics {
			if _, ok := knownMetrics[mName]; !ok {
				return nil, configErrorf("test %q: expect.metrics references unknown metric %q (not in template %q)", tc.Name, mName, tmpl.Name)
			}
		}

		eval, err := runSingleTest(tmpl, tc)
		if err != nil {
			var cfgErr *ConfigError
			if errors.As(err, &cfgErr) {
				return nil, cfgErr
			}
			// Runtime harness errors (query mismatch, fixture exhaustion) fail this test case (exit code 1).
			tr := TestResult{
				Name:   tc.Name,
				Passed: false,
				Error:  err.Error(),
			}
			if eval != nil {
				tr.Warnings = eval.Warnings
				if eval.Run != nil {
					tr.Phase = string(eval.Run.Status.Phase)
					tr.Message = eval.Run.Status.Message
					tr.Metrics = buildMetricReports(eval.Run, eval.Attempts)
				}
			}
			suite.Tests = append(suite.Tests, tr)
			suite.Passed = false
			continue
		}

		failures := checkExpectations(eval.Run, tc.Expect)
		tr := TestResult{
			Name:     tc.Name,
			Passed:   len(failures) == 0,
			Phase:    string(eval.Run.Status.Phase),
			Message:  eval.Run.Status.Message,
			Metrics:  buildMetricReports(eval.Run, eval.Attempts),
			Failures: failures,
			Warnings: eval.Warnings,
		}
		if !tr.Passed {
			suite.Passed = false
		}
		suite.Tests = append(suite.Tests, tr)
	}
	return suite, nil
}

// EvaluateTemplate executes a single template scenario and returns the final AnalysisRun.
// Conformance tests call this directly so offline state can be compared field-by-field with live Argo Rollouts.
func EvaluateTemplate(tmpl *v1alpha1.AnalysisTemplate, tc spec.Test) (*v1alpha1.AnalysisRun, error) {
	eval, err := EvaluateTemplateWithResult(tmpl, tc)
	if err != nil {
		return nil, err
	}
	return eval.Run, nil
}

// EvaluateTemplateWithResult executes a single template scenario and returns both
// the final AnalysisRun and harness metadata (attempt counts and unused-fixture warnings).
func EvaluateTemplateWithResult(tmpl *v1alpha1.AnalysisTemplate, tc spec.Test) (*EvaluationResult, error) {
	if err := ValidateTemplate(tmpl); err != nil {
		return nil, err
	}
	return runSingleTest(tmpl, tc)
}

// BuildArguments converts test arg overrides into a deterministically ordered Argo Rollouts Argument slice.
func BuildArguments(tcArgs map[string]string) []v1alpha1.Argument {
	args := make([]v1alpha1.Argument, 0, len(tcArgs))
	argNames := make([]string, 0, len(tcArgs))
	for name := range tcArgs {
		argNames = append(argNames, name)
	}
	sort.Strings(argNames)
	for _, name := range argNames {
		val := tcArgs[name]
		args = append(args, v1alpha1.Argument{
			Name:  name,
			Value: &val,
		})
	}
	return args
}

func runSingleTest(tmpl *v1alpha1.AnalysisTemplate, tc spec.Test) (*EvaluationResult, error) {
	declaredArgs := make(map[string]struct{}, len(tmpl.Spec.Args))
	for _, a := range tmpl.Spec.Args {
		declaredArgs[a.Name] = struct{}{}
	}
	for _, name := range sortedMapKeys(tc.Args) {
		if _, ok := declaredArgs[name]; !ok {
			return nil, configErrorf("test %q: args references unknown arg %q (not declared in template %q)", tc.Name, name, tmpl.Name)
		}
	}

	args := BuildArguments(tc.Args)

	run, err := analysisutil.NewAnalysisRunFromTemplates(
		[]*v1alpha1.AnalysisTemplate{tmpl.DeepCopy()},
		nil,
		args,
		nil,
		nil,
		nil,
		nil,
		sanitizeRunName(tc.Name),
		"",
		"default",
	)
	if err != nil {
		return nil, &ConfigError{Msg: fmt.Sprintf("test %q: build AnalysisRun", tc.Name), Err: err}
	}
	run.Status.MetricResults = make([]v1alpha1.MetricResult, 0, len(run.Spec.Metrics))

	resolvedMetrics := make([]v1alpha1.Metric, 0, len(run.Spec.Metrics))
	for _, metric := range run.Spec.Metrics {
		resolved, err := analysisutil.ResolveMetricArgs(metric, run.Spec.Args)
		if err != nil {
			return nil, &ConfigError{Msg: fmt.Sprintf("test %q: resolve metric %q args", tc.Name, metric.Name), Err: err}
		}
		if resolved.Provider.Prometheus != nil {
			if addr := strings.TrimSpace(resolved.Provider.Prometheus.Address); addr != "" {
				if err := validatePrometheusAddress(addr); err != nil {
					return nil, configErrorf("test %q: metric %q has invalid provider.prometheus.address %q: %v", tc.Name, resolved.Name, addr, err)
				}
			}
		}
		resolvedMetrics = append(resolvedMetrics, *resolved)
	}

	if err := analysisutil.ValidateMetrics(resolvedMetrics); err != nil {
		return nil, &ConfigError{Msg: fmt.Sprintf("test %q: invalid metrics", tc.Name), Err: err}
	}

	retentionMap, err := analysisutil.GetMeasurementRetentionMetrics(run.Spec.MeasurementRetention, resolvedMetrics)
	if err != nil {
		return nil, &ConfigError{Msg: fmt.Sprintf("test %q: invalid measurementRetention", tc.Name), Err: err}
	}

	// Build isolated in-memory transports per metric.
	transports := make(map[string]*prommock.Transport, len(resolvedMetrics))
	apis := make(map[string]*prometheus.Provider, len(resolvedMetrics))
	discardLogger := logrus.New()
	discardLogger.SetOutput(io.Discard)

	eval := &EvaluationResult{
		Run:      run,
		Attempts: make(map[string]int, len(resolvedMetrics)),
	}

	for _, metric := range resolvedMetrics {
		fixture := tc.Metrics[metric.Name]
		tr := prommock.NewTransport(metric.Name, fixture)
		promAPI, err := prommock.NewAPI(tr)
		if err != nil {
			return eval, err
		}
		logEntry := logrus.NewEntry(discardLogger).WithField("metric", metric.Name)
		provider, err := prometheus.NewPrometheusProvider(promAPI, *logEntry, metric)
		if err != nil {
			return eval, &ConfigError{Msg: fmt.Sprintf("test %q: metric %q provider", tc.Name, metric.Name), Err: err}
		}
		transports[metric.Name] = tr
		apis[metric.Name] = provider
		eval.Attempts[metric.Name] = 0
	}

	snapshotHarness := func() {
		names := make([]string, 0, len(resolvedMetrics))
		for _, m := range resolvedMetrics {
			names = append(names, m.Name)
		}
		sort.Strings(names)
		eval.Warnings = nil
		for _, name := range names {
			tr := transports[name]
			used := tr.Calls()
			total := tr.TotalResponses()
			eval.Attempts[name] = used
			if used < total {
				eval.Warnings = append(eval.Warnings, fmt.Sprintf("metric %s: %d of %d fixture response(s) unused (used %d)", name, total-used, total, used))
			}
		}
	}

	now := time.Unix(defaultStartEpoch, 0).UTC()
	for round := 0; round < maxReconcileRounds; round++ {
		if run.Status.Phase.Completed() {
			snapshotHarness()
			return eval, nil
		}

		tasks := generateMetricTasks(run, resolvedMetrics, now)
		metaNow := metav1.NewTime(now)

		for _, metric := range tasks {
			provider := apis[metric.Name]
			tr := transports[metric.Name]

			measurement := provider.Run(run, metric)
			if fatalErr := tr.FatalErr(); fatalErr != nil {
				snapshotHarness()
				return eval, fatalErr
			}

			// Replace wall-clock timestamps written by prometheus.Provider.Run with virtual time.
			started := metaNow
			finished := metaNow
			measurement.StartedAt = &started
			measurement.FinishedAt = &finished

			metricResult := analysisutil.GetResult(run, metric.Name)
			if metricResult == nil {
				metricResult = &v1alpha1.MetricResult{
					Name:     metric.Name,
					Phase:    v1alpha1.AnalysisPhaseRunning,
					Metadata: provider.GetMetadata(metric),
				}
			}
			recordMeasurement(metricResult, measurement)
			analysisutil.SetResult(run, *metricResult)
		}

		newStatus, newMessage := assessRunStatus(run, resolvedMetrics, now)
		if newStatus != run.Status.Phase {
			run.Status.Phase = newStatus
			run.Status.Message = newMessage
			if newStatus.Completed() {
				completed := metaNow
				run.Status.CompletedAt = &completed
			}
		}

		garbageCollectMeasurements(run, retentionMap, DefaultMeasurementHistoryLimit)

		if run.Status.Phase.Completed() {
			snapshotHarness()
			return eval, nil
		}

		if analysisutil.IsTerminating(run) {
			// A metric entered a failing/error/inconclusive terminal state; run the
			// termination reconcile pass immediately without advancing virtual time.
			continue
		}

		next := calculateNextReconcileTime(run, resolvedMetrics, now)
		if next == nil {
			snapshotHarness()
			return eval, fmt.Errorf("analysis run did not terminate and has no next reconcile time (phase: %s)", run.Status.Phase)
		}
		now = *next
	}

	snapshotHarness()
	return eval, fmt.Errorf("analysis run exceeded maximum reconcile rounds (%d) without terminating", maxReconcileRounds)
}

func checkExpectations(run *v1alpha1.AnalysisRun, exp spec.Expectation) []string {
	var failures []string

	if exp.Phase != nil && string(run.Status.Phase) != *exp.Phase {
		failures = append(failures, fmt.Sprintf("phase: got %s, want %s", run.Status.Phase, *exp.Phase))
	}

	metricNames := make([]string, 0, len(exp.Metrics))
	for name := range exp.Metrics {
		metricNames = append(metricNames, name)
	}
	sort.Strings(metricNames)

	for _, name := range metricNames {
		me := exp.Metrics[name]
		res := analysisutil.GetResult(run, name)
		if res == nil {
			failures = append(failures, fmt.Sprintf("metric %s: no result recorded", name))
			continue
		}
		if me.Phase != nil && string(res.Phase) != *me.Phase {
			failures = append(failures, fmt.Sprintf("metric %s phase: got %s, want %s", name, res.Phase, *me.Phase))
		}
		checkCounter(&failures, name, "count", res.Count, me.Count)
		checkCounter(&failures, name, "successful", res.Successful, me.Successful)
		checkCounter(&failures, name, "failed", res.Failed, me.Failed)
		checkCounter(&failures, name, "inconclusive", res.Inconclusive, me.Inconclusive)
		checkCounter(&failures, name, "error", res.Error, me.Error)
		checkCounter(&failures, name, "consecutiveError", res.ConsecutiveError, me.ConsecutiveError)
		if me.Measurements != nil {
			got := make([]string, 0, len(res.Measurements))
			for _, m := range res.Measurements {
				got = append(got, string(m.Phase))
			}
			if !equalStringSlices(got, me.Measurements) {
				failures = append(failures, fmt.Sprintf("metric %s measurements: got [%s], want [%s]", name, strings.Join(got, ", "), strings.Join(me.Measurements, ", ")))
			}
		}
	}

	return failures
}

func checkCounter(failures *[]string, metric, field string, got int32, want *int32) {
	if want != nil && got != *want {
		*failures = append(*failures, fmt.Sprintf("metric %s %s: got %d, want %d", metric, field, got, *want))
	}
}

func buildMetricReports(run *v1alpha1.AnalysisRun, attempts map[string]int) []MetricReport {
	reports := make([]MetricReport, 0, len(run.Status.MetricResults))
	for _, mr := range run.Status.MetricResults {
		phases := make([]string, 0, len(mr.Measurements))
		values := make([]string, 0, len(mr.Measurements))
		for _, m := range mr.Measurements {
			phases = append(phases, string(m.Phase))
			values = append(values, m.Value)
		}
		reports = append(reports, MetricReport{
			Name:             mr.Name,
			Phase:            string(mr.Phase),
			Message:          mr.Message,
			Attempts:         attempts[mr.Name],
			Count:            mr.Count,
			Successful:       mr.Successful,
			Failed:           mr.Failed,
			Inconclusive:     mr.Inconclusive,
			Error:            mr.Error,
			ConsecutiveError: mr.ConsecutiveError,
			Measurements:     phases,
			Values:           values,
		})
	}
	sort.Slice(reports, func(i, j int) bool {
		return reports[i].Name < reports[j].Name
	})
	return reports
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sanitizeRunName(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.ReplaceAll(s, " ", "-")
	if s == "" {
		return "holdpoint-run"
	}
	return s
}
