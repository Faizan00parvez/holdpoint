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

func TestVersionCommand(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := run([]string{"version"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("got code %d, stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "argo-rollouts v1.11.0") {
		t.Fatalf("unexpected version output: %q", out.String())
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
        responses: [{vector: [0.80]}]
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
	if !strings.Contains(out.String(), "SUMMARY 1/1 passed") {
		t.Fatalf("unexpected text output: %s", out.String())
	}
	alphaIdx := strings.Index(out.String(), "metric alpha:")
	betaIdx := strings.Index(out.String(), "metric beta:")
	if alphaIdx < 0 || betaIdx < 0 || alphaIdx > betaIdx {
		t.Fatalf("expected metrics sorted deterministically (alpha before beta):\n%s", out.String())
	}

	// JSON format.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"test", "--format", "json", passPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0 for json, got %d (stderr=%s)", code, errBuf.String())
	}
	var parsed struct {
		Passed bool `json:"passed"`
		Suites []struct {
			Tests []struct {
				Phase string `json:"phase"`
			} `json:"tests"`
		} `json:"suites"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out.String())
	}
	if !parsed.Passed || parsed.Suites[0].Tests[0].Phase != "Failed" {
		t.Fatalf("unexpected json payload: %+v", parsed)
	}

	// Exit 1 on assertion mismatch.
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

	// Exit 2 on unknown YAML field.
	badSpec := `
template: ./analysis.yaml
unknownField: 1
tests:
  - name: bad
`
	badPath := writeTempFiles(t, tmpl, badSpec)
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"test", badPath}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 on schema error, got %d", code)
	}
	if errBuf.Len() == 0 {
		t.Fatalf("expected diagnostic on stderr for exit 2")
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
