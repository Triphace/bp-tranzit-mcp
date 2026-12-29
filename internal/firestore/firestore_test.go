package firestore

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const token = "secret-token-0000"

// fake stands for the metadata server and for Firestore.
type fake struct {
	t *testing.T

	mu      sync.Mutex
	counts  map[string]int // by the name of the document
	text    *string        // of the document with a text; nil if there is none yet
	tokens  int            // tokens given out
	bodies  []string       // of the commits
	failure string         // what Firestore answers instead, with status 403
	refuse  bool           // answer the next commit with status 401
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /metadata/project/project-id":
		if r.Header.Get("Metadata-Flavor") != "Google" {
			f.t.Error("the metadata server was asked without its header")
		}
		_, _ = io.WriteString(w, "my-project\n")
	case "GET /metadata/instance/service-accounts/default/token":
		f.tokens++
		_, _ = io.WriteString(w, `{"access_token":"`+token+`","expires_in":3599,"token_type":"Bearer"}`)
	case "POST /api/projects/my-project/databases/(default)/documents:commit":
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			f.t.Errorf("Authorization = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		f.bodies = append(f.bodies, string(body))
		switch {
		case f.refuse:
			f.refuse = false
			http.Error(w, `{"error":{"code":401,"message":"token `+token+` is too old","status":"UNAUTHENTICATED"}}`, http.StatusUnauthorized)
			return
		case f.failure != "":
			http.Error(w, f.failure, http.StatusForbidden)
			return
		}
		var commit struct {
			Writes []struct {
				Update           struct{ Name string }
				UpdateTransforms []struct{ Increment integer }
			}
		}
		if err := json.Unmarshal(body, &commit); err != nil || len(commit.Writes) != 1 || len(commit.Writes[0].UpdateTransforms) != 1 {
			f.t.Errorf("commit = %s", body)
			return
		}
		n, _ := strconv.Atoi(commit.Writes[0].UpdateTransforms[0].Increment.Value)
		f.counts[commit.Writes[0].Update.Name] += n
		_, _ = io.WriteString(w, `{"writeResults":[{"updateTime":"2026-12-23T11:00:00.000000Z","transformResults":[{"integerValue":"`+
			strconv.Itoa(f.counts[commit.Writes[0].Update.Name])+`"}]}],"commitTime":"2026-12-23T11:00:00.000000Z"}`)
	case "GET /api/projects/my-project/databases/(default)/documents/quota/settings":
		switch {
		case f.failure != "":
			http.Error(w, f.failure, http.StatusForbidden)
		case f.text == nil:
			http.Error(w, `{"error":{"code":404,"message":"Document not found.","status":"NOT_FOUND"}}`, http.StatusNotFound)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "projects/my-project/databases/(default)/documents/quota/settings", "updateTime": "2026-12-27T09:30:00.123456Z",
				"fields": map[string]any{"text": map[string]string{"stringValue": *f.text}},
			})
		}
	case "PATCH /api/projects/my-project/databases/(default)/documents/quota/settings":
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			f.t.Errorf("Authorization = %q", got)
		}
		if f.failure != "" {
			http.Error(w, f.failure, http.StatusForbidden)
			return
		}
		var doc struct {
			Fields map[string]struct{ StringValue string }
		}
		if err := json.NewDecoder(r.Body).Decode(&doc); err != nil || len(doc.Fields) != 1 {
			f.t.Errorf("the document that was written can't be read: %v", err)
			return
		}
		text := doc.Fields["text"].StringValue
		f.text = &text
		_, _ = io.WriteString(w, `{"name":"projects/my-project/databases/(default)/documents/quota/settings"}`)
	default:
		f.t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

func setup(t *testing.T) (*Counter, *fake) {
	f := &fake{t: t, counts: make(map[string]int)}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := New("quota")
	c.metadata, c.api = srv.URL+"/metadata", srv.URL+"/api"
	return c, f
}

func TestDocument(t *testing.T) {
	c, f := setup(t)
	d := NewDocument("quota", "settings")
	d.metadata, d.api = c.metadata, c.api

	if text, written, err := d.Read(t.Context()); err != nil || text != "" || !written.IsZero() {
		t.Errorf("a document that doesn't exist gave %q, %v and %v", text, written, err)
	}
	const want = `{"state":"paused","message":"Karbantartás \"ma\"."}`
	if err := d.Write(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	text, written, err := d.Read(t.Context())
	if err != nil || text != want || written.Format(time.RFC3339) != "2026-12-27T09:30:00Z" {
		t.Errorf("read %q, written %v, error %v", text, written, err)
	}
	if err := d.Write(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if text, _, err := d.Read(t.Context()); err != nil || text != "" {
		t.Errorf("an emptied document gave %q and %v", text, err)
	}

	f.failure = `{"error":{"code":403,"message":"Missing or insufficient permissions for ` + token + `.","status":"PERMISSION_DENIED"}}`
	for name, err := range map[string]error{
		"read":  func() error { _, _, err := d.Read(t.Context()); return err }(),
		"write": d.Write(t.Context(), "x"),
	} {
		if err == nil || !strings.Contains(err.Error(), "status 403 (PERMISSION_DENIED)") || strings.Contains(err.Error(), token) {
			t.Errorf("%s: error = %v, want one with the status and without the token", name, err)
		}
	}
}

func TestAdd(t *testing.T) {
	c, f := setup(t)
	for _, step := range []struct {
		day     string
		n, want int
	}{{"2026-12-23", 1, 1}, {"2026-12-23", 2, 3}, {"2026-12-24", 1, 1}} {
		got, err := c.Add(t.Context(), step.day, step.n)
		if err != nil || got != step.want {
			t.Errorf("adding %d to %s gave %d and %v, want %d", step.n, step.day, got, err, step.want)
		}
	}
	// The mask must be there and empty, or the update would empty the document.
	const want = `{"writes":[{"update":{"name":"projects/my-project/databases/(default)/documents/quota/2026-12-23"},` +
		`"updateMask":{"fieldPaths":[]},"updateTransforms":[{"fieldPath":"requests","increment":{"integerValue":"1"}}]}]}`
	if f.bodies[0] != want {
		t.Errorf("commit = %s, want %s", f.bodies[0], want)
	}
	if f.tokens != 1 {
		t.Errorf("%d tokens were fetched for three requests, want 1", f.tokens)
	}
}

func TestFailures(t *testing.T) {
	c, f := setup(t)
	expect := func(part string) {
		t.Helper()
		_, err := c.Add(t.Context(), "2026-12-23", 1)
		if err == nil || !strings.Contains(err.Error(), part) || strings.Contains(err.Error(), token) {
			t.Errorf("error = %v, want one with %q and without the token", err, part)
		}
	}
	f.failure = `{"error":{"code":403,"message":"Missing or insufficient permissions for ` + token + `.","status":"PERMISSION_DENIED"}}`
	expect("status 403 (PERMISSION_DENIED)")
	f.failure = "<html>" + token + "</html>"
	expect("status 403")
	f.failure = ""

	// A token that Firestore refuses is replaced.
	f.refuse = true
	expect("status 401 (UNAUTHENTICATED)")
	if n, err := c.Add(t.Context(), "2026-12-23", 1); err != nil || n != 1 || f.tokens != 2 {
		t.Errorf("after a refused token: count %d, error %v, %d tokens fetched, want 1, none and 2", n, err, f.tokens)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Add(ctx, "2026-12-23", 1); err == nil || strings.Contains(err.Error(), "http") {
		t.Errorf("error = %v, want one without the address", err)
	}

	c.api = "http://127.0.0.1:1" // nothing listens here
	expect("can't be reached")
}
