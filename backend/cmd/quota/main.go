package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/api"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/config"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/store"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if err := run(); err != nil {
		slog.Error("Proxmox Quota stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dbConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return errors.New("DATABASE_URL is invalid")
	}
	dbConfig.MaxConns = 10
	dbConfig.ConnConfig.ConnectTimeout = 5 * time.Second
	db, err := pgxpool.NewWithConfig(ctx, dbConfig)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := waitForDatabase(ctx, db); err != nil {
		return err
	}
	migrateCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	err = store.Migrate(migrateCtx, db)
	cancel()
	if err != nil {
		return err
	}
	repo := &store.Store{Pool: db, CollectInterval: cfg.CollectInterval, StaleAfter: cfg.StaleAfter,
		PoolProvisioning: cfg.PoolProvisioner != nil}
	if cfg.Webhook != nil {
		repo.WebhookKey = cfg.Webhook.Key
	}
	settingsCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = repo.ApplyDiscordSettings(settingsCtx, cfg.DiscordEnabled, cfg.DiscordReminderHours)
	cancel()
	if err != nil {
		return err
	}
	stopStartHook, err := startHookListener(repo)
	if err != nil {
		return err
	}
	defer stopStartHook()
	httpServer := &http.Server{
		Addr:              cfg.Listen,
		Handler:           (&api.Server{Store: repo, Key: []byte(cfg.InternalKey), Issuer: cfg.OIDCIssuer}).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Workers{Store: repo, Proxmox: cfg.Proxmox, CollectTimeout: cfg.CollectTimeout,
			PoolProvisioner: cfg.PoolProvisioner, Webhook: cfg.Webhook}.Run(ctx)
	}()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdown); err != nil {
			slog.Warn("HTTP shutdown failed", "error", err)
		}
	}()
	slog.Info("internal API ready", "listen", cfg.Listen)
	err = httpServer.ListenAndServe()
	stop()
	<-done
	<-shutdownDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func waitForDatabase(ctx context.Context, db *pgxpool.Pool) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	retry := time.NewTicker(time.Second)
	defer retry.Stop()
	for {
		err := db.Ping(ctx)
		var networkError net.Error
		if err == nil || !errors.As(err, &networkError) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-retry.C:
		}
	}
}
