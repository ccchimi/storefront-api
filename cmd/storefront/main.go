// Command storefront runs the wholesale ordering API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/ccchimi/storefront-api/internal/api"
	"github.com/ccchimi/storefront-api/internal/database"
	"github.com/ccchimi/storefront-api/internal/webhook"
	"github.com/ccchimi/storefront-api/internal/wholesale"
)

// version is set at build time with -ldflags "-X main.version=v2.0.0".
var version = "dev"

const usage = `storefront %s

Usage: storefront <command>

  serve     run the API (default)
  migrate   create or update the database schema
  seed      load demo data into an empty database
  version   print the version

Environment:
  DATABASE_URL     PostgreSQL connection string (required)
  ADDR             address of the API (default :8000)
  METRICS_ADDR     address of /metrics; not served if empty
  WEBHOOK_URL      where to send events; not sent if empty
  WEBHOOK_SECRET   key that signs them, at least 16 characters
`

func main() {
	command := "serve"
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	if command == "version" {
		fmt.Println("storefront", version)
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("version", version)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	run := map[string]func(context.Context, *pgxpool.Pool, *slog.Logger) error{
		"serve": serve,
		"migrate": func(ctx context.Context, pool *pgxpool.Pool, _ *slog.Logger) error {
			return database.Migrate(ctx, pool)
		},
		"seed": func(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) error {
			err := wholesale.New(pool, wholesale.Config{}).Seed(ctx)
			if errors.Is(err, wholesale.ErrNotEmpty) {
				log.Info(err.Error())
				return nil
			}
			return err
		},
	}[command]
	if run == nil {
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	if err := withPool(ctx, log, run); err != nil {
		log.Error(command+" failed", "err", err)
		os.Exit(1)
	}
}

func withPool(ctx context.Context, log *slog.Logger, run func(context.Context, *pgxpool.Pool, *slog.Logger) error) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	pool, err := database.Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	return run(ctx, pool, log)
}

func serve(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) error {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	svc := wholesale.New(pool, wholesale.Config{})

	servers := []*http.Server{server(envOr("ADDR", ":8000"), api.New(svc, log, reg).Handler())}
	if addr := os.Getenv("METRICS_ADDR"); addr != "" {
		servers = append(servers, server(addr, promhttp.HandlerFor(reg, promhttp.HandlerOpts{})))
	}

	// Background work stops after the servers do, and before the pool closes.
	workCtx, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	var work sync.WaitGroup
	defer work.Wait()
	defer stopWork()
	work.Go(func() { maintain(workCtx, svc, log) })
	if url := os.Getenv("WEBHOOK_URL"); url != "" {
		secret := os.Getenv("WEBHOOK_SECRET")
		if len(secret) < 16 {
			return webhook.ErrSecret
		}
		d := &webhook.Dispatcher{Pool: pool, URL: url, Secret: secret, Log: log}
		work.Go(func() { d.Run(workCtx) })
	}

	failed := make(chan error, len(servers))
	for _, s := range servers {
		go func() {
			log.Info("listening", "addr", s.Addr)
			failed <- s.ListenAndServe()
		}()
	}
	var err error
	select {
	case err = <-failed:
	case <-ctx.Done():
		log.Info("shutting down")
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	for _, s := range servers {
		err = errors.Join(err, s.Shutdown(shutdownCtx))
	}
	return err
}

func server(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute}
}

func maintain(ctx context.Context, svc *wholesale.Service, log *slog.Logger) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := svc.Maintain(ctx); err != nil && ctx.Err() == nil {
			log.Error("maintenance", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
