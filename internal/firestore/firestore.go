// Package firestore keeps a count for each day in Cloud Firestore, so that the
// count outlives the program, and a text that one program writes for another.
// It works where the program runs on Google Cloud, as the account that it runs
// as there.
//
// It calls the REST API itself. The official client would bring some forty
// modules into the server for one request.
package firestore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"
)

const (
	// The metadata server tells a program on Google Cloud its project, and
	// gives it tokens for its account. It is reached without TLS by design.
	metadataURL = "http://metadata.google.internal/computeMetadata/v1"
	apiURL      = "https://firestore.googleapis.com/v1"

	field       = "requests" // of a day's document, which holds the count
	maxResponse = 64 << 10
)

// client calls Firestore as the account that the program runs as.
type client struct {
	metadata string
	api      string
	http     *http.Client

	mu      sync.Mutex
	project string
	token   string
	expires time.Time
}

func newClient() client {
	return client{
		metadata: metadataURL,
		api:      apiURL,
		http: &http.Client{
			Timeout: 5 * time.Second,
			// A redirect could send the token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Counter keeps the counts, in one document for each day. It is safe for
// concurrent use.
type Counter struct {
	collection string
	client
}

// New returns a Counter that keeps its documents in a collection of the
// project's default database.
func New(collection string) *Counter {
	return &Counter{collection: collection, client: newClient()}
}

type integer struct {
	Value string `json:"integerValue"`
}

// Add adds n to the count of a day such as "2026-12-24", and returns the new
// count. The first request of a day makes its document.
func (c *Counter) Add(ctx context.Context, day string, n int) (int, error) {
	project, token, err := c.account(ctx)
	if err != nil {
		return 0, err
	}
	database := "projects/" + project + "/databases/(default)"
	body, err := json.Marshal(map[string]any{"writes": []any{map[string]any{
		"update": map[string]any{"name": database + "/documents/" + c.collection + "/" + day},
		// The empty mask keeps what the document holds. Without a mask the
		// update would empty it before the count is added.
		"updateMask":       map[string]any{"fieldPaths": []string{}},
		"updateTransforms": []any{map[string]any{"fieldPath": field, "increment": integer{strconv.Itoa(n)}}},
	}}})
	if err != nil {
		return 0, err
	}
	var res struct {
		WriteResults []struct {
			TransformResults []integer `json:"transformResults"`
		} `json:"writeResults"`
	}
	if _, err := c.send(ctx, http.MethodPost, c.api+"/"+database+"/documents:commit", token, body, &res); err != nil {
		return 0, err
	}
	if len(res.WriteResults) != 1 || len(res.WriteResults[0].TransformResults) != 1 {
		return 0, errors.New("firestore: the answer holds no count")
	}
	total, err := strconv.Atoi(res.WriteResults[0].TransformResults[0].Value)
	if err != nil {
		return 0, errors.New("firestore: the count isn't a whole number")
	}
	return total, nil
}

// textField is the field of a Document that holds its text.
const textField = "text"

// Document keeps one text in a document of the project's default database. It is
// safe for concurrent use.
type Document struct {
	path string // the collection and the name
	client
}

// NewDocument returns the document with a name in a collection.
func NewDocument(collection, name string) *Document {
	return &Document{path: collection + "/" + name, client: newClient()}
}

type textValue struct {
	Value string `json:"stringValue"`
}

// Read returns the text, and when it was written. A document that doesn't exist
// yet has neither.
func (d *Document) Read(ctx context.Context) (text string, written time.Time, err error) {
	project, token, err := d.account(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	var doc struct {
		Fields     map[string]textValue `json:"fields"`
		UpdateTime time.Time            `json:"updateTime"`
	}
	status, err := d.send(ctx, http.MethodGet, d.api+"/projects/"+project+"/databases/(default)/documents/"+d.path, token, nil, &doc)
	if status == http.StatusNotFound {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	return doc.Fields[textField].Value, doc.UpdateTime, nil
}

// Write puts a text in place of the one that the document holds.
func (d *Document) Write(ctx context.Context, text string) error {
	project, token, err := d.account(ctx)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"fields": map[string]textValue{textField: {text}}})
	if err != nil {
		return err
	}
	var doc struct{}
	_, err = d.send(ctx, http.MethodPatch, d.api+"/projects/"+project+"/databases/(default)/documents/"+d.path, token, body, &doc)
	return err
}

// send calls Firestore with a token. A token that Firestore refuses is replaced
// the next time.
func (c *client) send(ctx context.Context, method, url, token string, body []byte, out any) (status int, err error) {
	status, err = c.call(ctx, method, url, "Authorization", "Bearer "+token, body, out)
	if status == http.StatusUnauthorized {
		c.mu.Lock()
		c.expires = time.Time{}
		c.mu.Unlock()
	}
	if err != nil {
		return status, fmt.Errorf("firestore: %w", err)
	}
	return status, nil
}

var projectID = regexp.MustCompile(`^[a-z0-9.:\-]{1,100}$`)

// account returns the project that the program runs in, and a token for the
// account that it runs as.
func (c *client) account(ctx context.Context) (project, token string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.project == "" {
		var id string
		if _, err := c.call(ctx, http.MethodGet, c.metadata+"/project/project-id", "Metadata-Flavor", "Google", nil, &id); err != nil {
			return "", "", fmt.Errorf("metadata server: %w", err)
		}
		if !projectID.MatchString(id) {
			return "", "", errors.New("metadata server: the project has an unexpected name")
		}
		c.project = id
	}
	if !time.Now().Before(c.expires) {
		var t struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"` // seconds
		}
		if _, err := c.call(ctx, http.MethodGet, c.metadata+"/instance/service-accounts/default/token", "Metadata-Flavor", "Google", nil, &t); err != nil {
			return "", "", fmt.Errorf("metadata server: %w", err)
		}
		if t.AccessToken == "" {
			return "", "", errors.New("metadata server: the answer holds no token")
		}
		c.token = t.AccessToken
		c.expires = time.Now().Add(time.Duration(t.ExpiresIn)*time.Second - time.Minute)
	}
	return c.project, c.token, nil
}

var statusWord = regexp.MustCompile(`^[A-Z_]{1,40}$`)

// call sends a request with one header, and reads the answer into out: as text
// if out is a *string, or else as JSON. Its errors never hold the header or the
// body of the answer, which can hold a token.
func (c *client) call(ctx context.Context, method, url, header, value string, body []byte, out any) (status int, err error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("the request can't be made")
	}
	req.Header.Set(header, value)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			return 0, errors.New("no answer in time")
		}
		return 0, errors.New("can't be reached")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return resp.StatusCode, errors.New("the answer can't be read")
	}
	if resp.StatusCode != http.StatusOK {
		// Google's APIs explain a failure with a word such as PERMISSION_DENIED.
		var failure struct {
			Error struct {
				Status string `json:"status"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &failure) == nil && statusWord.MatchString(failure.Error.Status) {
			return resp.StatusCode, fmt.Errorf("status %d (%s)", resp.StatusCode, failure.Error.Status)
		}
		return resp.StatusCode, fmt.Errorf("status %d", resp.StatusCode)
	}
	if text, ok := out.(*string); ok {
		*text = string(bytes.TrimSpace(raw))
		return resp.StatusCode, nil
	}
	if json.Unmarshal(raw, out) != nil {
		return resp.StatusCode, errors.New("the answer can't be read")
	}
	return resp.StatusCode, nil
}
