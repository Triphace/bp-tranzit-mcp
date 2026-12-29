package futar_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
	"github.com/Triphace/bp-tranzit-mcp/internal/futartest"
)

func TestRequests(t *testing.T) {
	srv := futartest.New(t)
	c := futar.New(futar.Options{BaseURL: srv.URL, APIKey: futartest.Key, Version: "1.2.3"})
	ctx := t.Context()

	if _, err := c.Search(ctx, "széll kálmán & tér"); err != nil {
		t.Fatal(err)
	}
	p := srv.Last("search")
	for k, want := range map[string]string{
		"query": "széll kálmán & tér", "version": "4", "appVersion": "bp-tranzit-mcp/1.2.3", "includeReferences": "true",
	} {
		if got := p.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}

	if _, err := c.Board(ctx, "BKK_CSF00001", time.Time{}, 30, 100); err != nil {
		t.Fatal(err)
	}
	if srv.Last("arrivals-and-departures-for-stop").Has("time") {
		t.Error("a board from now must not send a time")
	}
	if _, err := c.Board(ctx, "BKK_CSF00001", futartest.Now, 30, 100); err != nil {
		t.Fatal(err)
	}
	if got := srv.Last("arrivals-and-departures-for-stop").Get("time"); got != "1798023600" {
		t.Errorf("time = %q, want Unix seconds", got)
	}
}

func TestErrorsNeverHoldTheKey(t *testing.T) {
	const key = "very-secret-key"
	html := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body + r.URL.String()))
		}
	}
	json := func(status string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"code":404,"status":"` + status + `","text":"` + key + `","data":null}`))
		}
	}
	json200 := func(data string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"code":200,"status":"OK","data":` + data + `}`))
		}
	}
	tests := map[string]struct {
		handler http.HandlerFunc
		want    futar.ErrorKind
	}{
		"unauthorized": {html(401, ""), futar.KindUnauthorized},
		"forbidden":    {html(403, ""), futar.KindUnauthorized},
		"rate limited": {html(429, ""), futar.KindRateLimited},
		"server error": {html(502, ""), futar.KindUnavailable},
		"not JSON":     {html(200, "<html>"), futar.KindBadResponse},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.com/", http.StatusFound)
		}, futar.KindBadResponse},
		"no path":        {json("PATH_NOT_FOUND"), futar.KindNotFound},
		"bad parameters": {json("INVALID_PARAMETER"), futar.KindInvalid},
		"odd status":     {json("see " + key), futar.KindBadResponse},
		"no data":        {json200(`null`), futar.KindBadResponse},
		"no entry":       {json200(`{"limitExceeded":false}`), futar.KindBadResponse},
		"wrong shape": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"code":200,"status":"OK","data":{"entry":["` + key + `"]}}`))
		}, futar.KindBadResponse},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			_, err := futar.New(futar.Options{BaseURL: srv.URL, APIKey: key}).Alerts(t.Context())
			if !futar.IsKind(err, tt.want) {
				t.Errorf("error = %v, want kind %d", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), key) {
				t.Errorf("the error holds the key: %v", err)
			}
		})
	}

	t.Run("no connection", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		_, err := futar.New(futar.Options{BaseURL: srv.URL, APIKey: key}).Alerts(t.Context())
		if !futar.IsKind(err, futar.KindUnavailable) || strings.Contains(err.Error(), key) {
			t.Errorf("error = %v", err)
		}
	})
}

func TestEmptyResultsAreAccepted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := `{"entry":{"stopIds":[]}}`
		if strings.HasSuffix(r.URL.Path, "/stops-for-location") {
			data = `{"list":[]}`
		}
		_, _ = w.Write([]byte(`{"code":200,"status":"OK","data":` + data + `}`))
	}))
	defer srv.Close()
	c := futar.New(futar.Options{BaseURL: srv.URL})
	if r, err := c.Search(t.Context(), "xyz"); err != nil || len(r.Entry.StopIDs) != 0 {
		t.Errorf("search = %+v, %v", r, err)
	}
	if r, err := c.StopsNear(t.Context(), 47.5, 19, 100); err != nil || len(r.List) != 0 {
		t.Errorf("stops near = %+v, %v", r, err)
	}
}

func TestPlannerErrors(t *testing.T) {
	const key = "very-secret-key"
	for entry, want := range map[string]futar.ErrorKind{
		`{"plan":null,"error":{"message":"PATH_NOT_FOUND","noPath":true}}`:          futar.KindNotFound,
		`{"plan":null,"error":{"message":"TOO_CLOSE","noPath":false}}`:              futar.KindNotFound,
		`{"plan":null,"error":{"message":"SOMETHING_NEW","noPath":true}}`:           futar.KindNotFound,
		`{"plan":null,"error":{"message":"GRAPH_UNAVAILABLE","noPath":false}}`:      futar.KindUnavailable,
		`{"plan":null,"error":{"message":"GEOCODE_FROM_NOT_FOUND","noPath":false}}`: futar.KindInvalid,
		`{"plan":null,"error":{"message":"see ` + key + `","msg":"` + key + `"}}`:   futar.KindBadResponse,
		`{"plan":null,"error":null}`:                                                futar.KindBadResponse,
		`{}`:                                                                        futar.KindBadResponse,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"code":200,"status":"OK","data":{"entry":` + entry + `}}`))
		}))
		_, err := futar.New(futar.Options{BaseURL: srv.URL, APIKey: key}).Plan(t.Context(), futar.PlanRequest{From: "1,1", To: "2,2", Time: futartest.Now})
		srv.Close()
		if !futar.IsKind(err, want) || strings.Contains(err.Error(), key) {
			t.Errorf("%s gave %v, want kind %d", entry, err, want)
		}
	}
}

func TestUnreadableFieldIsNamed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"status":"OK","data":{"entry":{"stopTimes":[{"departureTime":"soon"}]}}}`))
	}))
	defer srv.Close()
	_, err := futar.New(futar.Options{BaseURL: srv.URL}).Board(t.Context(), "BKK_1", time.Time{}, 30, 10)
	// Newer versions of Go add the position in the list to the name.
	if err == nil || !strings.Contains(err.Error(), "in entry.stopTimes.") || !strings.HasSuffix(err.Error(), ".departureTime") || strings.Contains(err.Error(), "soon") {
		t.Errorf("error = %v", err)
	}
}

// A stop that someone asked about must not get into the log with an error.
func TestKeysOfTheAnswerStayOutOfErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"status":"OK","data":{"entry":{"stopIds":[]},"references":{"stops":{"BKK_F01234.a.b":{"lat":"north"}}}}}`))
	}))
	defer srv.Close()
	_, err := futar.New(futar.Options{BaseURL: srv.URL}).Search(t.Context(), "x")
	// Older versions of Go leave the key out, newer ones put it into the name.
	if err == nil || !strings.Contains(err.Error(), "in references.stops.") || !strings.HasSuffix(err.Error(), ".lat") {
		t.Fatalf("error = %v", err)
	}
	for _, private := range []string{"BKK_", "F01234", ".a.", "north", "*.*"} {
		if strings.Contains(err.Error(), private) {
			t.Errorf("%q is in the error: %v", private, err)
		}
	}
}

func TestAdmitStopsRequests(t *testing.T) {
	srv := futartest.New(t)
	full := errors.New("full")
	c := futar.New(futar.Options{BaseURL: srv.URL, APIKey: futartest.Key, Admit: func(context.Context) error { return full }})
	if _, err := c.Alerts(t.Context()); !errors.Is(err, full) {
		t.Errorf("error = %v, want %v", err, full)
	}
	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

func TestMillis(t *testing.T) {
	want := time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)
	for _, in := range []string{`1798023600000`, `"1798023600000"`, `"2026-12-23T12:00:00+01:00"`} {
		var m futar.Millis
		if err := m.UnmarshalJSON([]byte(in)); err != nil || !m.Equal(want) {
			t.Errorf("%s = %v, %v", in, m, err)
		}
	}
	var m futar.Millis
	if err := m.UnmarshalJSON([]byte("null")); err != nil || !m.IsZero() {
		t.Errorf("null = %v, %v", m, err)
	}
	if err := m.UnmarshalJSON([]byte(`"noon"`)); err == nil {
		t.Error("a word was accepted as a time")
	}
}
