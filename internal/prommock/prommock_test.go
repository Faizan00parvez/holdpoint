package prommock

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"

	"github.com/Faizan00parvez/holdpoint/internal/spec"
)

func strPtr(s string) *string                    { return &s }
func svPtr(s spec.SampleValue) *spec.SampleValue { return &s }
func vecPtr(v ...spec.SampleValue) *[]spec.SampleValue {
	out := make([]spec.SampleValue, len(v))
	copy(out, v)
	return &out
}

func TestTransportVectorScalarWarningsAndError(t *testing.T) {
	expectedQuery := "up"
	fixture := spec.MetricFixture{
		Query: &expectedQuery,
		Responses: []spec.Response{
			{Vector: vecPtr("0.91", "NaN", "+Inf", "-Inf"), Warnings: []string{"partial"}},
			{Vector: vecPtr()},
			{Scalar: svPtr("0.99")},
			{Error: strPtr("500 internal error")},
			{Raw: strPtr(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1700000000,"0.75"]}]}}`)},
		},
	}

	tr := NewTransport("m", fixture)
	api, err := NewAPI(tr)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 1. Vector with NaN, +Inf, -Inf, warnings.
	val, warnings, err := api.Query(ctx, "up", time.Unix(DefaultTimestamp, 0))
	if err != nil {
		t.Fatalf("call 1 failed: %v", err)
	}
	vec := val.(model.Vector)
	if len(vec) != 4 {
		t.Fatalf("got %d samples, want 4", len(vec))
	}
	if float64(vec[0].Value) != 0.91 || !math.IsNaN(float64(vec[1].Value)) || !math.IsInf(float64(vec[2].Value), 1) || !math.IsInf(float64(vec[3].Value), -1) {
		t.Fatalf("unexpected vector values: %v", vec)
	}
	if len(warnings) != 1 || warnings[0] != "partial" {
		t.Fatalf("unexpected warnings: %v", warnings)
	}

	// 2. Empty vector.
	val, _, err = api.Query(ctx, "up", time.Unix(DefaultTimestamp, 0))
	if err != nil {
		t.Fatalf("call 2 failed: %v", err)
	}
	if len(val.(model.Vector)) != 0 {
		t.Fatalf("expected empty vector, got %v", val)
	}

	// 3. Scalar.
	val, _, err = api.Query(ctx, "up", time.Unix(DefaultTimestamp, 0))
	if err != nil {
		t.Fatalf("call 3 failed: %v", err)
	}
	if float64(val.(*model.Scalar).Value) != 0.99 {
		t.Fatalf("got scalar %v, want 0.99", val)
	}

	// 4. Simulated Prometheus 500 error (must NOT set FatalErr).
	_, _, err = api.Query(ctx, "up", time.Unix(DefaultTimestamp, 0))
	var apiErr *promv1.Error
	if !errors.As(err, &apiErr) || apiErr.Type != promv1.ErrServer || !strings.Contains(apiErr.Detail, "500 internal error") {
		t.Fatalf("expected simulated 500 Prometheus server error, got %v (detail=%q)", err, func() string {
			if apiErr != nil {
				return apiErr.Detail
			}
			return ""
		}())
	}
	if tr.FatalErr() != nil {
		t.Fatalf("simulated HTTP 500 must not record FatalErr, got %v", tr.FatalErr())
	}

	// 5. Raw JSON escape hatch.
	val, _, err = api.Query(ctx, "up", time.Unix(DefaultTimestamp, 0))
	if err != nil {
		t.Fatalf("call 5 failed: %v", err)
	}
	if float64(val.(model.Vector)[0].Value) != 0.75 {
		t.Fatalf("got raw vector %v, want 0.75", val)
	}

	// 6. Exhaustion sets ErrFixtureExhausted and does not repeat call 5.
	_, _, err = api.Query(ctx, "up", time.Unix(DefaultTimestamp, 0))
	if !errors.Is(err, ErrFixtureExhausted) || !errors.Is(tr.FatalErr(), ErrFixtureExhausted) {
		t.Fatalf("expected ErrFixtureExhausted, got err=%v fatal=%v", err, tr.FatalErr())
	}
}

func TestTransportSupportsGETAndDetectsQueryMismatch(t *testing.T) {
	expected := `rate(http_requests_total{service="checkout"}[5m])`
	tr := NewTransport("req", spec.MetricFixture{
		Query:     &expected,
		Responses: []spec.Response{{Scalar: svPtr("1")}},
	})

	req, err := http.NewRequest(http.MethodGet, "http://holdpoint.local/api/v1/query?query="+expected, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("GET RoundTrip failed: %v", err)
	}
	_ = resp.Body.Close()

	badReq, err := http.NewRequest(http.MethodGet, "http://holdpoint.local/api/v1/query?query=wrong", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tr.RoundTrip(badReq)
	if !errors.Is(err, ErrQueryMismatch) || !errors.Is(tr.FatalErr(), ErrQueryMismatch) {
		t.Fatalf("expected ErrQueryMismatch, got err=%v fatal=%v", err, tr.FatalErr())
	}
}

func TestTransportTrimsWhitespaceAndRejectsEmptyQuery(t *testing.T) {
	expected := "  sum(rate(http_requests_total[5m]))\n"
	tr := NewTransport("req", spec.MetricFixture{
		Query:     &expected,
		Responses: []spec.Response{{Scalar: svPtr("1")}, {Scalar: svPtr("1")}},
	})

	api, err := NewAPI(tr)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := api.Query(context.Background(), "\tsum(rate(http_requests_total[5m]))  ", time.Unix(DefaultTimestamp, 0)); err != nil {
		t.Fatalf("expected trimmed POST query match, got %v", err)
	}
	if tr.Calls() != 1 || tr.TotalResponses() != 2 {
		t.Fatalf("unexpected counts: calls=%d total=%d", tr.Calls(), tr.TotalResponses())
	}

	emptyGET, err := http.NewRequest(http.MethodGet, "http://holdpoint.local/api/v1/query", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExtractQuery(emptyGET); err == nil || !strings.Contains(err.Error(), "missing or empty query") {
		t.Fatalf("expected missing query error for GET, got %v", err)
	}

	emptyPOST, err := http.NewRequest(http.MethodPost, "http://holdpoint.local/api/v1/query", strings.NewReader("query=%20%20"))
	if err != nil {
		t.Fatal(err)
	}
	emptyPOST.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if _, err := ExtractQuery(emptyPOST); err == nil || !strings.Contains(err.Error(), "missing or empty query") {
		t.Fatalf("expected empty query error for POST, got %v", err)
	}
}
