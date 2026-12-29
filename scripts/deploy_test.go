// Package scripts holds only tests, of the shell scripts next to it.
package scripts

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
	"github.com/Triphace/bp-tranzit-mcp/internal/futartest"
	"github.com/Triphace/bp-tranzit-mcp/internal/mcpserver"
	"github.com/Triphace/bp-tranzit-mcp/internal/transit"
)

const (
	secretPath = "/a-long-secret-path"
	secretHost = "secret-host-ew.a.run.app"
)

// fakeGcloud keeps a service in a file. The new revision answers at TRIAL_URL.
// "Live" is at LIVE_URL, whatever has the traffic: the tests choose what runs
// there.
const fakeGcloud = `#!/bin/bash
set -eu
echo "$*" >> "$FAKE/calls"
change() { jq "$@" "$FAKE/service.json" > "$FAKE/new.json"; mv "$FAKE/new.json" "$FAKE/service.json"; }
case "$2 $3" in
"services describe") cat "$FAKE/service.json" ;;
"deploy bp-tranzit-mcp")
	if [ -n "${DEPLOY_FAILS:-}" ]; then
		echo "ERROR: the container failed to start. See https://` + secretHost + secretPath + ` or next---` + secretHost + `" >&2
		exit 1
	fi
	change --arg url "$TRIAL_URL" '.status.latestCreatedRevisionName = "rev-2"
		| .status.traffic = [{revisionName: "rev-1", percent: 100}, {revisionName: "rev-2", tag: "next", url: $url}]' ;;
"services update-traffic") ;;
*) echo "unexpected: $*" >&2; exit 2 ;;
esac
`

const oneRevision = `[{"revisionName": "rev-1", "percent": 100, "latestRevision": true}]`

// serve runs the real server against the fake API of BKK.
func serve(t *testing.T, version string, apiStatus int) string {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return futartest.Now }
	api := futartest.New(t)
	api.Fail(apiStatus)
	client := futar.New(futar.Options{BaseURL: api.URL, APIKey: futartest.Key, Admit: func(context.Context) error { return nil }})
	server := mcpserver.New(transit.New(client, loc, now), mcpserver.Options{
		Version:  version,
		Limits:   mcpserver.Limits{RequestsPerMinute: 100, CallsPerMinute: 100, CallsPerDay: 100},
		Location: loc,
		Now:      now,
		Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Used:     func() int { return 0 },
	})
	web := httptest.NewServer(server.Handler(mcpserver.HTTPOptions{Path: secretPath}))
	t.Cleanup(web.Close)
	return web.URL
}

// deploy runs the script for version 2.0.0. It returns the output and the
// calls of gcloud that change something.
func deploy(t *testing.T, trial, live, traffic string, env ...string) (output string, changes []string, ok bool) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("gcloud", fakeGcloud, 0o700)
	write("service.json", `{
		"spec": {"template": {"spec": {"containers": [{"env": [{"name": "OTHER", "value": "x"}, {"name": "MCP_PATH", "value": "`+secretPath+`"}]}]}}},
		"status": {"url": "`+live+`", "latestCreatedRevisionName": "rev-1", "traffic": `+traffic+`}}`, 0o600)
	cmd := exec.Command("./deploy.sh", "registry/image@sha256:abc", "2.0.0")
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FAKE="+dir, "TRIAL_URL="+trial,
		"PROJECT=p", "REGION=r", "SERVICE=bp-tranzit-mcp", "PAUSE=0", "GITHUB_ACTIONS=")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	for _, c := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		if !strings.Contains(c, " describe ") {
			changes = append(changes, strings.TrimSuffix(c, " --project p --region r --quiet"))
		}
	}
	return string(out), changes, err == nil
}

func TestDeploy(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("needs jq")
	}
	old, good := serve(t, "1.0.0", 0), serve(t, "2.0.0", 0)
	withoutBKK := serve(t, "2.0.0", 500)

	const (
		create  = "run deploy bp-tranzit-mcp --image registry/image@sha256:abc --no-traffic --tag next"
		promote = "run services update-traffic bp-tranzit-mcp --to-latest"
		tidy    = "run services update-traffic bp-tranzit-mcp --remove-tags next"
		back    = "run services update-traffic bp-tranzit-mcp --to-revisions rev-1=100"
	)
	split := `[{"revisionName": "rev-0", "percent": 50}, {"revisionName": "rev-1", "percent": 50}]`
	for name, c := range map[string]struct {
		trial, live, traffic string
		env                  []string
		ok                   bool
		says                 string
		changes              []string
	}{
		"works":              {good, good, oneRevision, nil, true, "Live: rev-2, version 2.0.0", []string{create, promote, tidy}},
		"doesn't start":      {good, good, oneRevision, []string{"DEPLOY_FAILS=1"}, false, "still on rev-1", []string{create}},
		"wrong version":      {old, good, oneRevision, nil, false, "failed its trial", []string{create}},
		"BKK doesn't answer": {withoutBKK, good, oneRevision, nil, false, "find_stops gave no stops", []string{create}},
		"unwell when live":   {good, old, oneRevision, nil, false, "Traffic is back on rev-1", []string{create, promote, back}},
		"split traffic":      {good, good, split, nil, false, "traffic is split", nil},
	} {
		t.Run(name, func(t *testing.T) {
			out, changes, ok := deploy(t, c.trial, c.live, c.traffic, c.env...)
			if ok != c.ok || !strings.Contains(out, c.says) {
				t.Errorf("ok is %v, want %v with %q in:\n%s", ok, c.ok, c.says, out)
			}
			if got, want := strings.Join(changes, "\n"), strings.Join(c.changes, "\n"); got != want {
				t.Errorf("changes:\n%s\nwant:\n%s", got, want)
			}
			for _, secret := range []string{secretPath, secretHost, c.trial, c.live} {
				if strings.Contains(out, secret) {
					t.Errorf("the output holds %q:\n%s", secret, out)
				}
			}
		})
	}
}
