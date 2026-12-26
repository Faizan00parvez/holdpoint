package engine

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	sigyaml "sigs.k8s.io/yaml"

	"github.com/argoproj/argo-rollouts/pkg/apis/rollouts/v1alpha1"
	analysisutil "github.com/argoproj/argo-rollouts/utils/analysis"
)

// ConfigError represents a file, schema, or unsupported-feature error (CLI exit code 2).
type ConfigError struct {
	Msg string
	Err error
}

func (e *ConfigError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Msg, e.Err)
	}
	return e.Msg
}

func (e *ConfigError) Unwrap() error {
	return e.Err
}

func configErrorf(format string, args ...any) error {
	return &ConfigError{Msg: fmt.Sprintf(format, args...)}
}

// LoadTemplateFile reads, parses, and validates a native Argo Rollouts AnalysisTemplate YAML file.
func LoadTemplateFile(path string) (*v1alpha1.AnalysisTemplate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &ConfigError{Msg: fmt.Sprintf("read template %q", path), Err: err}
	}
	tmpl, err := ParseTemplate(data)
	if err != nil {
		return nil, &ConfigError{Msg: fmt.Sprintf("template %q", path), Err: err}
	}
	return tmpl, nil
}

// ParseTemplate parses YAML bytes into an AnalysisTemplate and rejects unsupported v0.1 features.
func ParseTemplate(data []byte) (*v1alpha1.AnalysisTemplate, error) {
	if err := checkSingleYAMLDocument(data); err != nil {
		return nil, err
	}

	var meta metav1.TypeMeta
	if err := sigyaml.Unmarshal(data, &meta); err != nil {
		return nil, configErrorf("parse template metadata: %v", err)
	}
	if meta.APIVersion != "argoproj.io/v1alpha1" {
		return nil, configErrorf("unsupported apiVersion %q (expected argoproj.io/v1alpha1)", meta.APIVersion)
	}
	if meta.Kind != "AnalysisTemplate" {
		return nil, configErrorf("unsupported kind %q (only AnalysisTemplate is supported in v0.1)", meta.Kind)
	}

	// Inspect raw map first so unsupported fields like clusterTemplates or metric-level dryRun
	// produce direct errors instead of generic unknown-field failures.
	var raw map[string]any
	if err := sigyaml.Unmarshal(data, &raw); err != nil {
		return nil, configErrorf("parse template yaml: %v", err)
	}
	if err := rejectUnsupportedRawFields(raw); err != nil {
		return nil, err
	}

	var tmpl v1alpha1.AnalysisTemplate
	if err := sigyaml.UnmarshalStrict(data, &tmpl); err != nil {
		return nil, configErrorf("parse AnalysisTemplate: %v", err)
	}

	if err := ValidateTemplate(&tmpl); err != nil {
		return nil, err
	}
	return &tmpl, nil
}

func rejectUnsupportedRawFields(raw map[string]any) error {
	specMap, ok := raw["spec"].(map[string]any)
	if !ok {
		return nil
	}
	if ct, ok := specMap["clusterTemplates"].([]any); ok && len(ct) > 0 {
		return configErrorf("unsupported feature: spec.clusterTemplates is not supported in v0.1")
	}
	if t, ok := specMap["templates"].([]any); ok && len(t) > 0 {
		return configErrorf("unsupported feature: nested spec.templates is not supported in v0.1")
	}
	if dr, ok := specMap["dryRun"].([]any); ok && len(dr) > 0 {
		return configErrorf("unsupported feature: spec.dryRun is not supported in v0.1")
	}
	if args, ok := specMap["args"].([]any); ok {
		for i, a := range args {
			argMap, ok := a.(map[string]any)
			if !ok {
				continue
			}
			if vf, exists := argMap["valueFrom"]; exists && vf != nil {
				return configErrorf("unsupported feature: spec.args[%d].valueFrom is not supported in v0.1", i)
			}
		}
	}
	if metrics, ok := specMap["metrics"].([]any); ok {
		for i, m := range metrics {
			mMap, ok := m.(map[string]any)
			if !ok {
				continue
			}
			if dr, exists := mMap["dryRun"]; exists && dr != nil {
				return configErrorf("unsupported feature: spec.metrics[%d].dryRun is not supported in v0.1", i)
			}
			if prov, ok := mMap["provider"].(map[string]any); ok {
				if prom, ok := prov["prometheus"].(map[string]any); ok {
					if rq, exists := prom["rangeQuery"]; exists && rq != nil {
						return configErrorf("unsupported feature: spec.metrics[%d].provider.prometheus.rangeQuery is not supported in v0.1", i)
					}
					for _, field := range []string{"startTime", "endTime", "step"} {
						if v, exists := prom[field]; exists && v != nil {
							return configErrorf("unsupported feature: spec.metrics[%d].provider.prometheus.%s (rangeQuery) is not supported in v0.1", i, field)
						}
					}
				}
			}
		}
	}
	return nil
}

// ValidateTemplate checks all v0.1 feature restrictions on a parsed AnalysisTemplate.
func ValidateTemplate(tmpl *v1alpha1.AnalysisTemplate) error {
	if len(tmpl.Spec.DryRun) > 0 {
		return configErrorf("unsupported feature: spec.dryRun is not supported in v0.1")
	}
	if len(tmpl.Spec.Templates) > 0 {
		return configErrorf("unsupported feature: nested spec.templates is not supported in v0.1")
	}
	for i, arg := range tmpl.Spec.Args {
		if arg.ValueFrom != nil {
			return configErrorf("unsupported feature: spec.args[%d] (%s) uses valueFrom, which is not supported in v0.1", i, arg.Name)
		}
	}
	if len(tmpl.Spec.Metrics) == 0 {
		return configErrorf("template must define at least one metric")
	}

	seen := make(map[string]struct{}, len(tmpl.Spec.Metrics))
	for i, m := range tmpl.Spec.Metrics {
		if strings.TrimSpace(m.Name) == "" {
			return configErrorf("spec.metrics[%d]: name is required", i)
		}
		if _, dup := seen[m.Name]; dup {
			return configErrorf("duplicate metric name %q", m.Name)
		}
		seen[m.Name] = struct{}{}

		otherProviders := nonPrometheusProviders(m.Provider)
		if len(otherProviders) > 0 {
			return configErrorf("unsupported feature: metric %q uses non-Prometheus provider(s): %s", m.Name, strings.Join(otherProviders, ", "))
		}
		if m.Provider.Prometheus == nil {
			return configErrorf("unsupported feature: metric %q must configure provider.prometheus", m.Name)
		}
		if m.Provider.Prometheus.RangeQuery != nil {
			return configErrorf("unsupported feature: metric %q uses prometheus rangeQuery, which is not supported in v0.1", m.Name)
		}
	}
	if err := validateMeasurementRetentionRules(tmpl.Spec.MeasurementRetention, tmpl.Spec.Metrics); err != nil {
		return configErrorf("invalid measurementRetention: %v", err)
	}
	return nil
}

func checkSingleYAMLDocument(data []byte) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return configErrorf("empty template file")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var first any
	if err := dec.Decode(&first); err != nil {
		return configErrorf("parse template yaml: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return configErrorf("multiple YAML documents are not supported")
		}
		return configErrorf("parse trailing yaml: %v", err)
	}
	return nil
}

func validatePrometheusAddress(addr string) error {
	u, err := url.Parse(addr)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scheme must be http or https")
	}
	if u.Hostname() == "" {
		return fmt.Errorf("host is required")
	}
	return nil
}

func validateMeasurementRetentionRules(rules []v1alpha1.MeasurementRetention, metrics []v1alpha1.Metric) error {
	seen := make(map[string]bool, len(rules))
	for _, r := range rules {
		if seen[r.MetricName] {
			return fmt.Errorf("two Measurement Retention metric rules have the same name '%s'", r.MetricName)
		}
		seen[r.MetricName] = true
	}
	_, err := analysisutil.GetMeasurementRetentionMetrics(rules, metrics)
	return err
}

func nonPrometheusProviders(p v1alpha1.MetricProvider) []string {
	var out []string
	if p.Kayenta != nil {
		out = append(out, "kayenta")
	}
	if p.Web != nil {
		out = append(out, "web")
	}
	if p.Datadog != nil {
		out = append(out, "datadog")
	}
	if p.Wavefront != nil {
		out = append(out, "wavefront")
	}
	if p.NewRelic != nil {
		out = append(out, "newRelic")
	}
	if p.Job != nil {
		out = append(out, "job")
	}
	if p.CloudWatch != nil {
		out = append(out, "cloudWatch")
	}
	if p.Graphite != nil {
		out = append(out, "graphite")
	}
	if p.Influxdb != nil {
		out = append(out, "influxdb")
	}
	if p.SkyWalking != nil {
		out = append(out, "skyWalking")
	}
	if len(p.Plugin) > 0 {
		out = append(out, "plugin")
	}
	return out
}
