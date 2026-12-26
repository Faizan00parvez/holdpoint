package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"

	"github.com/Faizan00parvez/holdpoint/internal/prommock"
	"github.com/Faizan00parvez/holdpoint/internal/spec"
)

type metricQueue struct {
	expectedQuery *string
	responses     []spec.Response
	index         int
	errors        []string
}

type registerPayload struct {
	Query     *string         `json:"query,omitempty"`
	Responses []spec.Response `json:"responses"`
}

type caseStatus struct {
	Calls  map[string]int `json:"calls"`
	Errors []string       `json:"errors,omitempty"`
}

type server struct {
	mu    sync.Mutex
	cases map[string]map[string]*metricQueue
}

func newServer() *server {
	return &server{
		cases: make(map[string]map[string]*metricQueue),
	}
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("/reset", s.handleReset)
	mux.HandleFunc("/register/", s.handleRegister)
	mux.HandleFunc("/status/", s.handleStatus)
	mux.HandleFunc("/case/", s.handleQuery)
	return mux
}

func (s *server) handleReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if caseID := r.URL.Query().Get("case"); caseID != "" {
		delete(s.cases, caseID)
	} else {
		s.cases = make(map[string]map[string]*metricQueue)
	}
	w.WriteHeader(http.StatusOK)
}

// POST /register/<caseID>/<metric>
func (s *server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/register/")
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		http.Error(w, "expected /register/<caseID>/<metric>", http.StatusBadRequest)
		return
	}
	caseID, metric := parts[0], parts[1]

	var payload registerPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, fmt.Sprintf("decode payload: %v", err), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cases[caseID] == nil {
		s.cases[caseID] = make(map[string]*metricQueue)
	}
	s.cases[caseID][metric] = &metricQueue{
		expectedQuery: payload.Query,
		responses:     payload.Responses,
	}
	w.WriteHeader(http.StatusOK)
}

// GET /status/<caseID>
func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	caseID := strings.TrimPrefix(r.URL.Path, "/status/")
	if caseID == "" {
		http.Error(w, "expected /status/<caseID>", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	status := caseStatus{Calls: make(map[string]int)}
	for metric, q := range s.cases[caseID] {
		status.Calls[metric] = q.index
		status.Errors = append(status.Errors, q.errors...)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

// GET|POST /case/<caseID>/<metric>/api/v1/query
func (s *server) handleQuery(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/case/")
	if !strings.HasSuffix(trimmed, prommock.QueryEndpoint) {
		http.Error(w, "unsupported endpoint", http.StatusNotFound)
		return
	}
	base := strings.TrimSuffix(trimmed, prommock.QueryEndpoint)
	parts := strings.SplitN(base, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		http.Error(w, "expected /case/<caseID>/<metric>/api/v1/query", http.StatusBadRequest)
		return
	}
	caseID, metric := parts[0], parts[1]

	query, err := prommock.ExtractQuery(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	caseMap := s.cases[caseID]
	if caseMap == nil || caseMap[metric] == nil {
		writeFixtureError(w, "not_found", fmt.Sprintf("no fixture registered for %s/%s", caseID, metric))
		return
	}
	q := caseMap[metric]
	if q.expectedQuery != nil && strings.TrimSpace(query) != strings.TrimSpace(*q.expectedQuery) {
		msg := fmt.Sprintf("query mismatch for %s/%s (call %d): got %q, want %q", caseID, metric, q.index+1, strings.TrimSpace(query), strings.TrimSpace(*q.expectedQuery))
		q.errors = append(q.errors, msg)
		writeFixtureError(w, "query_mismatch", msg)
		return
	}
	if q.index >= len(q.responses) {
		msg := fmt.Sprintf("fixture exhausted for %s/%s: requested call %d, only %d registered", caseID, metric, q.index+1, len(q.responses))
		q.errors = append(q.errors, msg)
		writeFixtureError(w, "fixture_exhausted", msg)
		return
	}

	resp := q.responses[q.index]
	q.index++

	statusCode, body, err := prommock.MarshalResponse(resp, prommock.DefaultTimestamp)
	if err != nil {
		q.errors = append(q.errors, err.Error())
		writeFixtureError(w, "marshal_error", err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_, _ = w.Write(body)
}

func writeFixtureError(w http.ResponseWriter, errType, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":    "error",
		"errorType": errType,
		"error":     msg,
	})
}

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	flag.Parse()

	srv := newServer()
	log.Printf("holdpoint fixture-server listening on %s", *addr)
	if err := http.ListenAndServe(*addr, srv.handler()); err != nil {
		log.Fatalf("server failed: %v", err)
	}
}
