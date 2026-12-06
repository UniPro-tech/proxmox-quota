package main

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/portal"
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func run(ctx context.Context) error {
	seconds, err := strconv.ParseInt(env("CONSOLE_RECHECK_SECONDS", "2"), 10, 64)
	if err != nil || seconds < 1 || seconds > math.MaxInt64/int64(time.Second) {
		return errors.New("invalid CONSOLE_RECHECK_SECONDS")
	}
	startup, ready := context.WithTimeout(ctx, 12*time.Second)
	app, err := portal.New(startup, portal.Config{
		DatabaseURL: os.Getenv("DATABASE_URL"), AuthURL: env("AUTH_INTERNAL_URL", "http://127.0.0.1:3001"),
		AuthKey: os.Getenv("INTERNAL_API_KEY"), Origin: env("WEB_PUBLIC_ORIGIN", "http://localhost:3000"),
		Issuer: os.Getenv("UNIQUE_OIDC_ISSUER"), PVEURL: os.Getenv("PROXMOX_URL"), PVEToken: os.Getenv("PROXMOX_TOKEN"),
		PVEPool: os.Getenv("PROXMOX_POOL"), WebDir: env("WEB_DIR", "../web/dist"), CheckEvery: time.Duration(seconds) * time.Second,
	})
	ready()
	if err != nil {
		return err
	}
	defer app.Close()
	listener, err := net.Listen("tcp", env("LISTEN_ADDR", "127.0.0.1:3000"))
	if err != nil {
		return err
	}
	workerContext, cancelWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	defer func() {
		cancelWorker()
		<-workerDone
	}()
	go func() {
		defer close(workerDone)
		app.RunWorker(workerContext)
	}()
	server := &http.Server{
		Addr: listener.Addr().String(), Handler: app.Handler(),
		ReadHeaderTimeout: 6 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 60 * time.Second, IdleTimeout: 75 * time.Second,
		BaseContext: func(_ net.Listener) context.Context { return ctx },
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	slog.Info("portal listening", "address", server.Addr)
	select {
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		return server.Shutdown(shutdown)
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("portal stopped", "error", err)
		os.Exit(1)
	}
}
