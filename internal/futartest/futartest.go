// Package futartest provides a fake FUTÁR API for tests. Its answers are made
// up, in the shape that the OpenAPI description of the real API gives.
package futartest

import (
	"embed"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// Key is the API key that the fake accepts.
const Key = "test-key-0000"

// Now is the moment at which the answers were "recorded": noon in Budapest.
var Now = time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)

//go:embed testdata/*.json
var files embed.FS

// Server is a fake FUTÁR API.
type Server struct {
	URL string

	mu       sync.Mutex
	requests []Request
	answers  map[string]string
	from     map[string]string
	arriveBy string
	replace  *strings.Replacer
	status   int
}

// Request is a request that the fake received.
type Request struct {
	Endpoint string
	Params   url.Values
}

// New starts a fake that stops at the end of the test.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{answers: map[string]string{
		"search":                           "search",
		"stops-for-location":               "stops_near",
		"arrivals-and-departures-for-stop": "board",
		"plan-trip":                        "plan",
		"alert-search":                     "alerts",
	}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// Answer makes an endpoint answer with another file from testdata.
func (s *Server) Answer(endpoint, file string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[endpoint] = file
}

// AnswerFrom makes the planner answer with another file for trips from this place.
func (s *Server) AnswerFrom(place, file string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.from == nil {
		s.from = map[string]string{}
	}
	s.from[place] = file
}

// AnswerArriveBy makes the planner answer with another file when the time given
// is the one to arrive by.
func (s *Server) AnswerArriveBy(file string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.arriveBy = file
}

// Replace changes texts in every answer from now on, given as pairs of old and new.
func (s *Server) Replace(oldnew ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replace = strings.NewReplacer(oldnew...)
}

// Fail makes every endpoint answer with an HTTP status and no JSON. Zero ends it.
func (s *Server) Fail(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

// Requests returns the requests received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Last returns the parameters of the last request to an endpoint.
func (s *Server) Last(endpoint string) url.Values {
	all := s.Requests()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Endpoint == endpoint {
			return all[i].Params
		}
	}
	return nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	endpoint := strings.TrimPrefix(r.URL.Path, "/otp/api/where/")
	s.mu.Lock()
	s.requests = append(s.requests, Request{endpoint, r.URL.Query()})
	file, replace, status := s.answers[endpoint], s.replace, s.status
	if other, ok := s.from[r.URL.Query().Get("fromPlace")]; ok {
		file = other
	}
	if s.arriveBy != "" && r.URL.Query().Get("arriveBy") == "true" {
		file = s.arriveBy
	}
	s.mu.Unlock()

	switch {
	case status != 0:
		http.Error(w, "failed: "+r.URL.String(), status) // like the real API, this echoes the key
	case r.URL.Query().Get("key") != Key:
		http.Error(w, "bad key "+r.URL.Query().Get("key"), http.StatusUnauthorized)
	default:
		body, err := files.ReadFile("testdata/" + file + ".json")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if replace != nil {
			body = []byte(replace.Replace(string(body)))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}
