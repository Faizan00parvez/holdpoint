package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseValidSpec(t *testing.T) {
	input := `
template: ./analysis.yaml
tests:
  - name: mixed responses
    args:
      service: checkout
    metrics:
      success-rate:
        query: 'rate(requests_total{service="checkout"}[5m])'
        responses:
          - vector: [0.91, 1, "NaN", "+Inf", "-Inf"]
            warnings: ["partial series"]
          - vector: []
          - scalar: 0.99
          - scalar: "NaN"
          - error: "500 internal error"
          - raw: '{"status":"success","data":{"resultType":"vector","result":[]}}'
    expect:
      phase: Successful
      metrics:
        success-rate:
          phase: Successful
          count: 3
          successful: 2
          failed: 1
          inconclusive: 0
          error: 0
          consecutiveError: 0
          measurements: [Failed, Successful, Successful]
`
	s, err := Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if s.Template != "./analysis.yaml" {
		t.Fatalf("got template %q", s.Template)
	}
	resps := s.Tests[0].Metrics["success-rate"].Responses
	if len(resps) != 6 {
		t.Fatalf("got %d responses, want 6", len(resps))
	}
	wantVec := []SampleValue{"0.91", "1", "NaN", "+Inf", "-Inf"}
	if got := *resps[0].Vector; len(got) != len(wantVec) {
		t.Fatalf("got vec %v, want %v", got, wantVec)
	} else {
		for i := range wantVec {
			if got[i] != wantVec[i] {
				t.Fatalf("vec[%d] = %q, want %q", i, got[i], wantVec[i])
			}
		}
	}
	if len(resps[0].Warnings) != 1 || resps[0].Warnings[0] != "partial series" {
		t.Fatalf("unexpected warnings: %v", resps[0].Warnings)
	}
	if resps[1].Vector == nil || len(*resps[1].Vector) != 0 {
		t.Fatalf("expected non-nil empty vector")
	}
	if *resps[2].Scalar != "0.99" || *resps[3].Scalar != "NaN" {
		t.Fatalf("unexpected scalar values: %v %v", *resps[2].Scalar, *resps[3].Scalar)
	}
	me := s.Tests[0].Expect.Metrics["success-rate"]
	if me.Inconclusive == nil || *me.Inconclusive != 0 {
		t.Fatalf("expected explicit pointer to 0 for inconclusive")
	}
}

func TestParseYAMLSpecialFloats(t *testing.T) {
	input := `
template: ./a.yaml
tests:
  - name: yaml floats
    metrics:
      m:
        responses:
          - vector: [.nan, .inf, -.inf]
          - scalar: -.inf
    expect:
      phase: Successful
`
	s, err := Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	vec := *s.Tests[0].Metrics["m"].Responses[0].Vector
	if vec[0] != "NaN" || vec[1] != "+Inf" || vec[2] != "-Inf" {
		t.Fatalf("unexpected normalized floats: %v", vec)
	}
	if got := *s.Tests[0].Metrics["m"].Responses[1].Scalar; got != "-Inf" {
		t.Fatalf("got scalar %q, want -Inf", got)
	}
}

func TestLoadFileResolvesRelativeTemplate(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "sub", "suite.test.yaml")
	if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
		t.Fatal(err)
	}
	content := `
template: ../analysis.yaml
tests:
  - name: smoke
    expect:
      phase: Successful
`
	if err := os.WriteFile(specPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadFile(specPath)
	if err != nil {
		t.Fatalf("LoadFile failed: %v", err)
	}
	want := filepath.Join(dir, "analysis.yaml")
	if s.TemplatePath != want {
		t.Fatalf("TemplatePath = %q, want %q", s.TemplatePath, want)
	}
}

func TestParseRejections(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "empty file",
			yaml: "   \n",
			want: "empty spec file",
		},
		{
			name: "unknown top-level key",
			yaml: "template: ./a.yaml\nextra: true\ntests:\n  - name: t1\n",
			want: "field extra not found",
		},
		{
			name: "unknown test key",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    bogus: 1\n",
			want: "field bogus not found",
		},
		{
			name: "unknown expect key",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    expect:\n      summary: ok\n",
			want: "field summary not found",
		},
		{
			name: "unknown response key",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    metrics:\n      m:\n        responses:\n          - matrix: []\n",
			want: "unknown field \"matrix\"",
		},
		{
			name: "missing template",
			yaml: "tests:\n  - name: t1\n",
			want: "template is required",
		},
		{
			name: "empty tests",
			yaml: "template: ./a.yaml\ntests: []\n",
			want: "tests must contain at least one test",
		},
		{
			name: "duplicate test names",
			yaml: "template: ./a.yaml\ntests:\n  - name: dup\n    expect:\n      phase: Successful\n  - name: dup\n    expect:\n      phase: Successful\n",
			want: "duplicate test name",
		},
		{
			name: "response with zero kinds",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    metrics:\n      m:\n        responses:\n          - warnings: [\"w\"]\n",
			want: "exactly one of vector, scalar, error, or raw",
		},
		{
			name: "response with two kinds",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    metrics:\n      m:\n        responses:\n          - vector: [1]\n            scalar: 1\n",
			want: "exactly one of vector, scalar, error, or raw",
		},
		{
			name: "response vector null",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    metrics:\n      m:\n        responses:\n          - vector: null\n",
			want: "vector must be a list",
		},
		{
			name: "response invalid sample string",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    metrics:\n      m:\n        responses:\n          - scalar: \"abc\"\n",
			want: "invalid numeric sample value",
		},
		{
			name: "warnings on error response",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    metrics:\n      m:\n        responses:\n          - error: \"boom\"\n            warnings: [\"w\"]\n",
			want: "warnings is only supported with vector or scalar",
		},
		{
			name: "invalid phase",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    expect:\n      phase: Running\n",
			want: "invalid phase",
		},
		{
			name: "negative expected count",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    expect:\n      metrics:\n        m:\n          count: -1\n",
			want: "count must be >= 0",
		},
		{
			name: "trailing yaml document",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    expect:\n      phase: Successful\n---\ntemplate: ./b.yaml\n",
			want: "multiple YAML documents",
		},
		{
			name: "missing expect",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    metrics:\n      m:\n        responses: [{scalar: 1}]\n",
			want: "expect must specify at least one assertion",
		},
		{
			name: "empty expect mapping",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    expect: {}\n",
			want: "expect must specify at least one assertion",
		},
		{
			name: "empty metric expectation",
			yaml: "template: ./a.yaml\ntests:\n  - name: t1\n    expect:\n      metrics:\n        m: {}\n",
			want: "expect.metrics.m must specify at least one assertion field",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}
