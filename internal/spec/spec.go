package spec

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Spec defines a holdpoint test file targeting one AnalysisTemplate.
type Spec struct {
	Template     string `yaml:"template"`
	Tests        []Test `yaml:"tests"`
	Path         string `yaml:"-"`
	TemplatePath string `yaml:"-"`
}

// Test defines one offline scenario against the AnalysisTemplate.
type Test struct {
	Name    string                   `yaml:"name"`
	Args    map[string]string        `yaml:"args"`
	Metrics map[string]MetricFixture `yaml:"metrics"`
	Expect  Expectation              `yaml:"expect"`
}

// MetricFixture defines the optional expected resolved PromQL and queued responses for a metric.
type MetricFixture struct {
	Query     *string    `yaml:"query"`
	Responses []Response `yaml:"responses"`
}

// Response defines one queued Prometheus /api/v1/query response.
// Exactly one of Vector, Scalar, Error, or Raw must be set.
type Response struct {
	Vector   *[]SampleValue `yaml:"vector"`
	Scalar   *SampleValue   `yaml:"scalar"`
	Error    *string        `yaml:"error"`
	Raw      *string        `yaml:"raw"`
	Warnings []string       `yaml:"warnings"`
}

// SampleValue stores a Prometheus sample numeric value in canonical wire format
// (for example "0.99", "NaN", "+Inf", or "-Inf").
type SampleValue string

// Expectation defines assertions for a test run. Nil fields are skipped.
type Expectation struct {
	Phase   *string                      `yaml:"phase"`
	Metrics map[string]MetricExpectation `yaml:"metrics"`
}

// MetricExpectation defines optional assertions on a single metric result.
// Pointer fields distinguish an explicit 0 from an omitted assertion.
type MetricExpectation struct {
	Phase            *string  `yaml:"phase"`
	Count            *int32   `yaml:"count"`
	Successful       *int32   `yaml:"successful"`
	Failed           *int32   `yaml:"failed"`
	Inconclusive     *int32   `yaml:"inconclusive"`
	Error            *int32   `yaml:"error"`
	ConsecutiveError *int32   `yaml:"consecutiveError"`
	Measurements     []string `yaml:"measurements"`
}

// LoadFile reads, strictly parses, and validates a holdpoint spec YAML file.
func LoadFile(path string) (*Spec, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve spec path %q: %w", path, err)
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("read spec %q: %w", path, err)
	}
	s, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("spec %q: %w", path, err)
	}
	s.Path = absPath
	if filepath.IsAbs(s.Template) {
		s.TemplatePath = filepath.Clean(s.Template)
	} else {
		s.TemplatePath = filepath.Clean(filepath.Join(filepath.Dir(absPath), s.Template))
	}
	return s, nil
}

// Parse strictly decodes and validates spec YAML bytes, rejecting unknown fields.
func Parse(data []byte) (*Spec, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("empty spec file")
	}

	var s Spec
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("parse yaml: %w", err)
	}

	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple YAML documents are not supported")
		}
		return nil, fmt.Errorf("parse trailing yaml: %w", err)
	}

	if err := validate(&s); err != nil {
		return nil, err
	}
	return &s, nil
}

func validate(s *Spec) error {
	if strings.TrimSpace(s.Template) == "" {
		return fmt.Errorf("template is required")
	}
	if len(s.Tests) == 0 {
		return fmt.Errorf("tests must contain at least one test")
	}

	seen := make(map[string]struct{}, len(s.Tests))
	for i, tc := range s.Tests {
		name := strings.TrimSpace(tc.Name)
		if name == "" {
			return fmt.Errorf("tests[%d]: name is required", i)
		}
		if _, dup := seen[tc.Name]; dup {
			return fmt.Errorf("tests[%d]: duplicate test name %q", i, tc.Name)
		}
		seen[tc.Name] = struct{}{}

		for k := range tc.Args {
			if strings.TrimSpace(k) == "" {
				return fmt.Errorf("tests[%d] (%s): args key cannot be empty", i, tc.Name)
			}
		}

		for mName, fixture := range tc.Metrics {
			if strings.TrimSpace(mName) == "" {
				return fmt.Errorf("tests[%d] (%s): metric name cannot be empty", i, tc.Name)
			}
			for rIdx, resp := range fixture.Responses {
				if err := validateResponse(resp); err != nil {
					return fmt.Errorf("tests[%d] (%s): metrics.%s.responses[%d]: %w", i, tc.Name, mName, rIdx, err)
				}
			}
		}

		if tc.Expect.Phase != nil {
			if err := validatePhase(*tc.Expect.Phase); err != nil {
				return fmt.Errorf("tests[%d] (%s): expect.phase: %w", i, tc.Name, err)
			}
		}

		if tc.Expect.Phase == nil && len(tc.Expect.Metrics) == 0 {
			return fmt.Errorf("tests[%d] (%s): expect must specify at least one assertion (expect.phase or expect.metrics)", i, tc.Name)
		}

		for mName, me := range tc.Expect.Metrics {
			if strings.TrimSpace(mName) == "" {
				return fmt.Errorf("tests[%d] (%s): expect.metrics key cannot be empty", i, tc.Name)
			}
			if !hasMetricAssertion(me) {
				return fmt.Errorf("tests[%d] (%s): expect.metrics.%s must specify at least one assertion field", i, tc.Name, mName)
			}
			if me.Phase != nil {
				if err := validatePhase(*me.Phase); err != nil {
					return fmt.Errorf("tests[%d] (%s): expect.metrics.%s.phase: %w", i, tc.Name, mName, err)
				}
			}
			if err := checkNonNegative(me.Count, "count"); err != nil {
				return fmt.Errorf("tests[%d] (%s): expect.metrics.%s.%w", i, tc.Name, mName, err)
			}
			if err := checkNonNegative(me.Successful, "successful"); err != nil {
				return fmt.Errorf("tests[%d] (%s): expect.metrics.%s.%w", i, tc.Name, mName, err)
			}
			if err := checkNonNegative(me.Failed, "failed"); err != nil {
				return fmt.Errorf("tests[%d] (%s): expect.metrics.%s.%w", i, tc.Name, mName, err)
			}
			if err := checkNonNegative(me.Inconclusive, "inconclusive"); err != nil {
				return fmt.Errorf("tests[%d] (%s): expect.metrics.%s.%w", i, tc.Name, mName, err)
			}
			if err := checkNonNegative(me.Error, "error"); err != nil {
				return fmt.Errorf("tests[%d] (%s): expect.metrics.%s.%w", i, tc.Name, mName, err)
			}
			if err := checkNonNegative(me.ConsecutiveError, "consecutiveError"); err != nil {
				return fmt.Errorf("tests[%d] (%s): expect.metrics.%s.%w", i, tc.Name, mName, err)
			}
			for j, phase := range me.Measurements {
				if err := validatePhase(phase); err != nil {
					return fmt.Errorf("tests[%d] (%s): expect.metrics.%s.measurements[%d]: %w", i, tc.Name, mName, j, err)
				}
			}
		}
	}
	return nil
}

func validateResponse(r Response) error {
	set := 0
	if r.Vector != nil {
		set++
	}
	if r.Scalar != nil {
		set++
	}
	if r.Error != nil {
		set++
	}
	if r.Raw != nil {
		set++
	}
	if set != 1 {
		return fmt.Errorf("must set exactly one of vector, scalar, error, or raw (got %d)", set)
	}
	if r.Error != nil && strings.TrimSpace(*r.Error) == "" {
		return fmt.Errorf("error message cannot be empty")
	}
	if r.Raw != nil && strings.TrimSpace(*r.Raw) == "" {
		return fmt.Errorf("raw JSON payload cannot be empty")
	}
	if len(r.Warnings) > 0 && r.Vector == nil && r.Scalar == nil {
		return fmt.Errorf("warnings is only supported with vector or scalar responses")
	}
	return nil
}

func validatePhase(p string) error {
	switch p {
	case "Successful", "Failed", "Error", "Inconclusive":
		return nil
	default:
		return fmt.Errorf("invalid phase %q (expected Successful, Failed, Error, or Inconclusive)", p)
	}
}

func checkNonNegative(v *int32, field string) error {
	if v != nil && *v < 0 {
		return fmt.Errorf("%s must be >= 0 (got %d)", field, *v)
	}
	return nil
}

func hasMetricAssertion(me MetricExpectation) bool {
	return me.Phase != nil ||
		me.Count != nil ||
		me.Successful != nil ||
		me.Failed != nil ||
		me.Inconclusive != nil ||
		me.Error != nil ||
		me.ConsecutiveError != nil ||
		me.Measurements != nil
}

// UnmarshalYAML strictly decodes a response object and rejects null values,
// duplicate keys, unknown keys, and missing or conflicting response kinds.
func (r *Response) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("response must be a mapping")
	}

	seen := make(map[string]struct{}, len(node.Content)/2)
	var kindSet []string
	var out Response

	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode := node.Content[i]
		valNode := node.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			return fmt.Errorf("response key must be a string")
		}
		key := keyNode.Value
		if _, dup := seen[key]; dup {
			return fmt.Errorf("duplicate response field %q", key)
		}
		seen[key] = struct{}{}

		switch key {
		case "vector":
			if valNode.Tag == "!!null" || valNode.Kind != yaml.SequenceNode {
				return fmt.Errorf("vector must be a list of numbers or numeric strings")
			}
			vals := make([]SampleValue, 0, len(valNode.Content))
			for j, elem := range valNode.Content {
				sv, err := decodeSampleValue(elem)
				if err != nil {
					return fmt.Errorf("vector[%d]: %w", j, err)
				}
				vals = append(vals, sv)
			}
			out.Vector = &vals
			kindSet = append(kindSet, key)
		case "scalar":
			sv, err := decodeSampleValue(valNode)
			if err != nil {
				return fmt.Errorf("scalar: %w", err)
			}
			out.Scalar = &sv
			kindSet = append(kindSet, key)
		case "error":
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return fmt.Errorf("error must be a string")
			}
			msg := valNode.Value
			out.Error = &msg
			kindSet = append(kindSet, key)
		case "raw":
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return fmt.Errorf("raw must be a string")
			}
			raw := valNode.Value
			out.Raw = &raw
			kindSet = append(kindSet, key)
		case "warnings":
			if valNode.Tag == "!!null" || valNode.Kind != yaml.SequenceNode {
				return fmt.Errorf("warnings must be a list of strings")
			}
			warnings := make([]string, 0, len(valNode.Content))
			for j, elem := range valNode.Content {
				if elem.Kind != yaml.ScalarNode || elem.Tag != "!!str" {
					return fmt.Errorf("warnings[%d] must be a string", j)
				}
				warnings = append(warnings, elem.Value)
			}
			out.Warnings = warnings
		default:
			return fmt.Errorf("unknown field %q in response", key)
		}
	}

	if len(kindSet) != 1 {
		return fmt.Errorf("must set exactly one of vector, scalar, error, or raw (got %v)", kindSet)
	}
	if err := validateResponse(out); err != nil {
		return err
	}
	*r = out
	return nil
}

func decodeSampleValue(node *yaml.Node) (SampleValue, error) {
	if node.Kind != yaml.ScalarNode {
		return "", fmt.Errorf("expected float, int, or numeric string")
	}
	switch node.Tag {
	case "!!int", "!!float":
		return normalizeFloatString(node.Value)
	case "!!str":
		return normalizeFloatString(node.Value)
	default:
		return "", fmt.Errorf("expected float, int, or numeric string (got %s %q)", node.Tag, node.Value)
	}
}

func normalizeFloatString(raw string) (SampleValue, error) {
	s := strings.TrimSpace(raw)
	switch s {
	case "NaN", "nan", ".nan", ".NaN", ".NAN":
		return "NaN", nil
	case "+Inf", "Inf", "+inf", "inf", ".inf", ".Inf", ".INF", "+.inf", "+.Inf", "+.INF":
		return "+Inf", nil
	case "-Inf", "-inf", "-.inf", "-.Inf", "-.INF":
		return "-Inf", nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return "", fmt.Errorf("invalid numeric sample value %q", raw)
	}
	if math.IsNaN(f) {
		return "NaN", nil
	}
	if math.IsInf(f, 1) {
		return "+Inf", nil
	}
	if math.IsInf(f, -1) {
		return "-Inf", nil
	}
	return SampleValue(s), nil
}
