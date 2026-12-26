package prommock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"

	"github.com/Faizan00parvez/holdpoint/internal/spec"
)

const (
	// DefaultTimestamp is a fixed Unix timestamp emitted in synthetic Prometheus responses.
	DefaultTimestamp = 1700000000
	// QueryEndpoint is the Prometheus instant query HTTP path.
	QueryEndpoint = "/api/v1/query"
)

var (
	// ErrFixtureExhausted indicates the controller requested a measurement after all queued responses were consumed.
	ErrFixtureExhausted = errors.New("fixture exhausted")
	// ErrQueryMismatch indicates the resolved PromQL sent by Argo Rollouts did not match the expected fixture query.
	ErrQueryMismatch = errors.New("promql query mismatch")
)

// Transport serves queued Prometheus /api/v1/query responses purely in memory.
type Transport struct {
	mu            sync.Mutex
	metric        string
	expectedQuery *string
	responses     []spec.Response
	index         int
	fatalErr      error
}

// NewTransport builds an in-memory RoundTripper for a single metric fixture.
func NewTransport(metric string, fixture spec.MetricFixture) *Transport {
	resps := make([]spec.Response, len(fixture.Responses))
	copy(resps, fixture.Responses)
	var expected *string
	if fixture.Query != nil {
		q := *fixture.Query
		expected = &q
	}
	return &Transport{
		metric:        metric,
		expectedQuery: expected,
		responses:     resps,
	}
}

// NewAPI returns a real Prometheus v1.API backed by the in-memory transport with zero network I/O.
func NewAPI(rt http.RoundTripper) (promv1.API, error) {
	client, err := api.NewClient(api.Config{
		Address:      "http://holdpoint.local",
		RoundTripper: rt,
	})
	if err != nil {
		return nil, fmt.Errorf("create prometheus client: %w", err)
	}
	return promv1.NewAPI(client), nil
}

// FatalErr returns any non-Prometheus harness error recorded during RoundTrip
// (such as query mismatch or fixture exhaustion).
func (t *Transport) FatalErr() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.fatalErr
}

// Calls returns how many fixture responses have been served so far.
func (t *Transport) Calls() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.index
}

// TotalResponses returns the total number of queued responses configured for this metric.
func (t *Transport) TotalResponses() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.responses)
}

// RoundTrip handles GET and POST /api/v1/query requests against the queued fixture responses.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if req.URL.Path != QueryEndpoint {
		err := fmt.Errorf("unsupported prometheus endpoint %s %s (only %s is supported)", req.Method, req.URL.Path, QueryEndpoint)
		t.recordFatal(err)
		return nil, err
	}

	query, err := ExtractQuery(req)
	if err != nil {
		t.recordFatal(err)
		return nil, err
	}

	if t.expectedQuery != nil && strings.TrimSpace(query) != strings.TrimSpace(*t.expectedQuery) {
		err := fmt.Errorf("%w for metric %q (call %d): got %q, want %q", ErrQueryMismatch, t.metric, t.index+1, strings.TrimSpace(query), strings.TrimSpace(*t.expectedQuery))
		t.recordFatal(err)
		return nil, err
	}

	if t.index >= len(t.responses) {
		err := fmt.Errorf("%w for metric %q: requested measurement #%d, but only %d response(s) were supplied (metric did not terminate within the fixture)", ErrFixtureExhausted, t.metric, t.index+1, len(t.responses))
		t.recordFatal(err)
		return nil, err
	}

	resp := t.responses[t.index]
	t.index++

	statusCode, body, err := MarshalResponse(resp, DefaultTimestamp)
	if err != nil {
		t.recordFatal(err)
		return nil, err
	}

	return &http.Response{
		StatusCode: statusCode,
		Status:     fmt.Sprintf("%d %s", statusCode, http.StatusText(statusCode)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}, nil
}

func (t *Transport) recordFatal(err error) {
	if t.fatalErr == nil {
		t.fatalErr = err
	}
}

// ExtractQuery reads the PromQL query parameter from GET query strings or POST form bodies.
func ExtractQuery(req *http.Request) (string, error) {
	if req.Method != http.MethodGet && req.Method != http.MethodPost {
		return "", fmt.Errorf("unsupported HTTP method %s for %s", req.Method, req.URL.Path)
	}
	if err := req.ParseForm(); err != nil {
		return "", fmt.Errorf("parse query form: %w", err)
	}
	q := req.FormValue("query")
	if strings.TrimSpace(q) == "" {
		return "", fmt.Errorf("missing or empty query parameter")
	}
	return q, nil
}

type apiEnvelope struct {
	Status    string   `json:"status"`
	Data      *apiData `json:"data,omitempty"`
	ErrorType string   `json:"errorType,omitempty"`
	Error     string   `json:"error,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

type apiData struct {
	ResultType string `json:"resultType"`
	Result     any    `json:"result"`
}

type vectorSample struct {
	Metric map[string]string `json:"metric"`
	Value  [2]any            `json:"value"`
}

// MarshalResponse converts a spec.Response into an HTTP status code and Prometheus /api/v1/query JSON payload.
func MarshalResponse(resp spec.Response, ts float64) (int, []byte, error) {
	switch {
	case resp.Raw != nil:
		return http.StatusOK, []byte(*resp.Raw), nil
	case resp.Error != nil:
		body, err := json.Marshal(apiEnvelope{
			Status:    "error",
			ErrorType: "internal",
			Error:     *resp.Error,
		})
		if err != nil {
			return 0, nil, fmt.Errorf("marshal error response: %w", err)
		}
		return http.StatusInternalServerError, body, nil
	case resp.Vector != nil:
		samples := make([]vectorSample, 0, len(*resp.Vector))
		for _, v := range *resp.Vector {
			samples = append(samples, vectorSample{
				Metric: map[string]string{},
				Value:  [2]any{ts, string(v)},
			})
		}
		body, err := json.Marshal(apiEnvelope{
			Status: "success",
			Data: &apiData{
				ResultType: "vector",
				Result:     samples,
			},
			Warnings: resp.Warnings,
		})
		if err != nil {
			return 0, nil, fmt.Errorf("marshal vector response: %w", err)
		}
		return http.StatusOK, body, nil
	case resp.Scalar != nil:
		body, err := json.Marshal(apiEnvelope{
			Status: "success",
			Data: &apiData{
				ResultType: "scalar",
				Result:     [2]any{ts, string(*resp.Scalar)},
			},
			Warnings: resp.Warnings,
		})
		if err != nil {
			return 0, nil, fmt.Errorf("marshal scalar response: %w", err)
		}
		return http.StatusOK, body, nil
	default:
		return 0, nil, fmt.Errorf("response has no vector, scalar, error, or raw field")
	}
}
