// Command transit-admin serves pages for the person who runs a transit server
// on Cloud Run: what the server did, read from its log, and a page that pauses
// the server or sends a notice to the people who use it. The person signs in
// with their Claude account. docs/admin.md tells how to set it up.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the container image has no time zone files

	"github.com/Triphace/bp-tranzit-mcp/internal/admin"
	"github.com/Triphace/bp-tranzit-mcp/internal/claudelogin"
	"github.com/Triphace/bp-tranzit-mcp/internal/firestore"
	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("stopped", "error", err.Error())
		os.Exit(1)
	}
}

var name = regexp.MustCompile(`^[A-Za-z0-9_\-]{1,100}$`)

func run(log *slog.Logger) error {
	env := func(key, def string) string {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
		return def
	}
	address, subject := env("ADMIN_URL", ""), env("ADMIN_SUBJECT", "")
	clientID, secret := env("CLAUDE_CLIENT_ID", ""), env("CLAUDE_CLIENT_SECRET", "")
	service, view := env("LOG_SERVICE", "bp-tranzit-mcp"), env("LOG_VIEW", "")
	collection := env("FIRESTORE_COLLECTION", "")
	port, err := strconv.Atoi(env("PORT", "8080"))

	var errs []error
	if err != nil || port < 1 || port > 65535 {
		errs = append(errs, errors.New("PORT must be a whole number from 1 to 65535"))
	}
	if clientID == "" || secret == "" {
		errs = append(errs, errors.New("CLAUDE_CLIENT_ID and CLAUDE_CLIENT_SECRET are missing; they come from the OAuth app in the Claude Console"))
	}
	if !name.MatchString(service) || view != "" && !name.MatchString(view) {
		errs = append(errs, errors.New("LOG_SERVICE and LOG_VIEW must be names of letters, digits, - and _"))
	}
	// The server reads its settings from the collection of its counts by day.
	// Without the collection the pages only show, and change nothing.
	var kept admin.Store
	switch {
	case collection == "":
	case !name.MatchString(collection):
		errs = append(errs, errors.New("FIRESTORE_COLLECTION must be a name of letters, digits, - and _"))
	default:
		kept = firestore.NewDocument(collection, settings.Document)
	}
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		errs = append(errs, err)
	}
	// The sessions must stay valid when the program restarts, so their key
	// comes from the one secret that it always has.
	key := sha256.Sum256([]byte("session\n" + secret))
	pages, err := admin.New(admin.Options{
		URL:        address,
		Subject:    subject,
		SessionKey: key[:],
		SignIn:     claudelogin.New(clientID, secret, address+"/login/callback"),
		Log:        admin.NewLogs(service, view),
		Settings:   kept,
		Location:   loc,
		Now:        time.Now,
		Logger:     log,
	})
	if err != nil {
		errs = append(errs, fmt.Errorf("ADMIN_URL: %w", err))
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	web := &http.Server{
		Addr:              ":" + strconv.Itoa(port),
		Handler:           pages,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      60 * time.Second, // a page waits for the log
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	failed := make(chan error, 1)
	go func() { failed <- web.ListenAndServe() }()
	log.Info("started", "port", port, "log_service", service, "log_view", view, "someone_may_enter", subject != "", "can_change_settings", kept != nil)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := web.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("stopped")
	return nil
}
