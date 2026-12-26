package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempFiles(t *testing.T, tmpl, spec string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "analysis.yaml"), []byte(tmpl), 0o600); err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(dir, "suite.test.yaml")
	if err := os.WriteFile(specPath, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	return specPath
}

func TestVersionAndHelpCommands(t *testing.T) {
	for _, flag := range []string{"version", "--version", "-version"} {
		var out, errBuf bytes.Buffer
		code := run([]string{flag}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("%s: got code %d, stderr=%s", flag, code, errBuf.String())
		}
		if !strings.Contains(out.String(), "argo-rollouts v1.11.0") || !strings.Contains(out.String(), version) {
			t.Fatalf("%s: unexpected version output: %q", flag, out.String())
		}
	}

	for _, helpArg := range []string{"--help", "-h"} {
		var out, errBuf bytes.Buffer
		code := run([]string{"test", helpArg}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("test %s: expected exit 0, got %d (stderr=%s)", helpArg, code, errBuf.String())
		}
		if !strings.Contains(out.String(), "holdpoint test") {
			t.Fatalf("test %s: expected usage on stdout, got %q", helpArg, out.String())
		}
	}
}

func TestExitCodesAndJSONOutput(t *testing.T) {
	tmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: cli-gate
spec:
  metrics:
    - name: beta
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: beta_q
    - name: alpha
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: alpha_q
`
	passSpec := `
template: ./analysis.yaml
tests:
  - name: expected failure still exits 0
    metrics:
      alpha:
        responses: [{vector: [0.99]}]
      beta:
        responses: [{vector: [0.80]}, {vector: [0.99]}]
    expect:
      phase: Failed
`
	passPath := writeTempFiles(t, tmpl, passSpec)

	// Text format, exit 0 even though AnalysisRun phase is Failed.
	var out, errBuf bytes.Buffer
	code := run([]string{"test", passPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s stdout=%s)", code, errBuf.String(), out.String())
	}
	text := out.String()
	if !strings.Contains(text, "PASS expected failure still exits 0 (got Failed, as expected)") {
		t.Fatalf("expected contextual PASS line, got:\n%s", text)
	}
	if !strings.Contains(text, "inconclusive=0 error=0 consec-err=0") {
		t.Fatalf("expected readable metric labels, got:\n%s", text)
	}
	if !strings.Contains(text, "warning: metric beta: 1 of 2 fixture response(s) unused") {
		t.Fatalf("expected unused-fixture warning, got:\n%s", text)
	}
	if !strings.Contains(text, "values: [[0.8]]") {
		t.Fatalf("expected failing metric values, got:\n%s", text)
	}
	if !strings.Contains(text, "SUMMARY 1/1 passed") {
		t.Fatalf("unexpected text output: %s", text)
	}
	alphaIdx := strings.Index(text, "metric alpha:")
	betaIdx := strings.Index(text, "metric beta:")
	if alphaIdx < 0 || betaIdx < 0 || alphaIdx > betaIdx {
		t.Fatalf("expected metrics sorted deterministically (alpha before beta):\n%s", text)
	}

	// Trailing --format json flag order.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"test", passPath, "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0 for trailing --format json, got %d (stderr=%s)", code, errBuf.String())
	}
	var parsed struct {
		Passed bool `json:"passed"`
		Suites []struct {
			SpecPath string `json:"specPath"`
			Error    string `json:"error"`
			Tests    []struct {
				Phase    string   `json:"phase"`
				Warnings []string `json:"warnings"`
			} `json:"tests"`
		} `json:"suites"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out.String())
	}
	if !parsed.Passed || parsed.Suites[0].Tests[0].Phase != "Failed" || len(parsed.Suites[0].Tests[0].Warnings) != 1 {
		t.Fatalf("unexpected json payload: %+v", parsed)
	}

	// Exit 1 on assertion mismatch with failure reason.
	failSpec := `
template: ./analysis.yaml
tests:
  - name: wrong expectation
    metrics:
      alpha:
        responses: [{vector: [0.99]}]
      beta:
        responses: [{vector: [0.80]}]
    expect:
      phase: Successful
`
	failPath := writeTempFiles(t, tmpl, failSpec)
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"test", failPath}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 on failed assertion, got %d", code)
	}
	if !strings.Contains(out.String(), "FAIL wrong expectation (got Failed)") || !strings.Contains(out.String(), "reason:") {
		t.Fatalf("expected FAIL line with reason, got:\n%s", out.String())
	}

	// Multi-spec run does not abort on bad spec; emits both suites and exits 2.
	badSpec := `
template: ./analysis.yaml
unknownField: 1
tests:
  - name: bad
    expect:
      phase: Successful
`
	badPath := writeTempFiles(t, tmpl, badSpec)
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"test", badPath, passPath, "--format=json"}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 on schema error, got %d", code)
	}
	var multi struct {
		Passed bool `json:"passed"`
		Suites []struct {
			Error  string `json:"error"`
			Passed bool   `json:"passed"`
		} `json:"suites"`
	}
	if err := json.Unmarshal(out.Bytes(), &multi); err != nil {
		t.Fatalf("expected valid json even with spec error: %v\n%s", err, out.String())
	}
	if multi.Passed || len(multi.Suites) != 2 || multi.Suites[0].Error == "" || !multi.Suites[1].Passed {
		t.Fatalf("unexpected multi-suite payload: %+v", multi)
	}

	// Exit 2 on usage errors.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"test", "--format", "xml", passPath}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 on invalid format, got %d", code)
	}
	if code := run([]string{}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 on missing command, got %d", code)
	}
}

func TestGlobExpansionAndRelativePaths(t *testing.T) {
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tmpl := `
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: glob-gate
spec:
  metrics:
    - name: m
      successCondition: len(result) > 0 && result[0] >= 0.95
      provider:
        prometheus:
          query: up
`
	spec := `
template: ./analysis.yaml
tests:
  - name: ok
    metrics:
      m:
        responses: [{vector: [0.99]}]
    expect:
      phase: Successful
`
	if err := os.MkdirAll(filepath.Join(dir, "examples"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "examples", "analysis.yaml"), []byte(tmpl), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "examples", "one.test.yaml"), []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "examples", "two.test.yaml"), []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(origWD)
	})

	var out, errBuf bytes.Buffer
	code := run([]string{"test", "examples/*.test.yaml", "--format", "json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s stdout=%s)", code, errBuf.String(), out.String())
	}
	if !strings.Contains(out.String(), `"specPath": "examples/one.test.yaml"`) || !strings.Contains(out.String(), `"specPath": "examples/two.test.yaml"`) {
		t.Fatalf("expected relative slash paths in json output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), `"templatePath": "examples/analysis.yaml"`) {
		t.Fatalf("expected relative templatePath in json output:\n%s", out.String())
	}
}
