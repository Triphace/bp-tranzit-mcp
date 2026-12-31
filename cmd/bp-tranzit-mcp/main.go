// Command bp-tranzit-mcp is an MCP server for live public transport data
// in Budapest. It serves Streamable HTTP, or standard input and output with
// -stdio.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata" // the container image has no time zone files

	"github.com/Triphace/bp-tranzit-mcp/internal/config"
	"github.com/Triphace/bp-tranzit-mcp/internal/firestore"
	"github.com/Triphace/bp-tranzit-mcp/internal/futar"
	"github.com/Triphace/bp-tranzit-mcp/internal/mcpserver"
	"github.com/Triphace/bp-tranzit-mcp/internal/quota"
	"github.com/Triphace/bp-tranzit-mcp/internal/settings"
	"github.com/Triphace/bp-tranzit-mcp/internal/transit"
)

// version is the release, as in CHANGELOG.md.
const version = "1.0.1"

func main() {
	stdio := flag.Bool("stdio", false, "serve standard input and output instead of HTTP")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	// Standard output belongs to the protocol with -stdio.
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log, *stdio); err != nil {
		log.Error("stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(log *slog.Logger, stdio bool) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	loc, err := time.LoadLocation("Europe/Budapest")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	limit := quota.New(cfg.DailyLimit, quota.PerSecond, quota.Burst, loc, time.Now)
	var current func(context.Context) settings.Current
	if cfg.Collection != "" {
		limit.KeepIn(firestore.New(cfg.Collection), func(err error) {
			log.Error("the count of the day wasn't kept", "error", err.Error())
		})
		// The operator's settings are in the same collection, where the admin
		// pages write them.
		kept := firestore.NewDocument(cfg.Collection, settings.Document)
		current = settings.NewSource(
			func(ctx context.Context) (string, error) {
				text, _, err := kept.Read(ctx)
				return text, err
			},
			time.Now,
			func(err error) { log.Error("the settings can't be read", "error", err.Error()) },
			func(s settings.Settings) {
				limit.SetPerDay(s.Limit(cfg.DailyLimit))
				log.Info("settings", "state", s.State, "message", s.Message, "daily_limit", s.Limit(cfg.DailyLimit), "blocked", len(s.Blocked))
			},
		).Get
	}
	admit := func(ctx context.Context) error {
		err := limit.Admit(ctx)
		if err == nil {
			mcpserver.CountAPIRequest(ctx)
		}
		return err
	}
	api := futar.New(futar.Options{APIKey: cfg.APIKey, Version: version, Admit: admit})
	// The marks must stay the same when the program restarts, so their key comes
	// from the one secret that it always has.
	measureKey := sha256.Sum256([]byte("measurement\n" + cfg.APIKey))
	limits := mcpserver.Limits{
		RequestsPerMinute: cfg.RequestsPerMinute,
		CallsPerMinute:    cfg.CallsPerMinute,
		CallsPerDay:       cfg.CallsPerDay,
		SharedPerMinute:   cfg.SharedPerMinute,
		SharedPerDay:      cfg.SharedPerDay,
		GrokPerMinute:     cfg.GrokPerMinute,
		GrokPerDay:        cfg.GrokPerDay,
		MusePerMinute:     cfg.MusePerMinute,
		MusePerDay:        cfg.MusePerDay,
		GeminiPerMinute:   cfg.GeminiPerMinute,
		GeminiPerDay:      cfg.GeminiPerDay,
	}
	server := mcpserver.New(transit.New(api, loc, time.Now), mcpserver.Options{
		Version:           version,
		Paused:            cfg.Paused,
		Limits:            limits,
		ChatGPTCardDomain: cfg.ChatGPTCardDomain,
		Location:          loc,
		Now:               time.Now,
		Logger:            log,
		Used:              limit.Used,
		Settings:          current,
		MeasureUntil:      cfg.MeasureUntil,
		MeasureKey:        measureKey[:],
	})
	if stdio {
		if err := server.RunStdio(ctx); err != nil && ctx.Err() == nil {
			return err
		}
		return nil
	}

	web := &http.Server{
		Addr: ":" + strconv.Itoa(cfg.Port),
		Handler: server.Handler(mcpserver.HTTPOptions{
			Path:        cfg.Path,
			ChatGPTPath: cfg.ChatGPTPath,
			ChatGPT:     cfg.ChatGPT,
			Claude:      cfg.Claude,
			BehindProxy: cfg.BehindProxy,
			Blocked:     cfg.Blocked,
			Origins:     cfg.Origins,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	failed := make(chan error, 1)
	go func() { failed <- web.ListenAndServe() }()
	log.Info("started", "version", version, "port", cfg.Port, "paused", cfg.Paused, "daily_limit", cfg.DailyLimit, "calls_per_day", limits.Daily(), "chatgpt_path", cfg.ChatGPTPath != "", "chatgpt_networks", len(cfg.ChatGPT), "count_in_firestore", cfg.Collection != "", "measure_until", cfg.MeasureUntil)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	err = web.Shutdown(ctx)
	server.Close()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("stopped")
	return nil
}
