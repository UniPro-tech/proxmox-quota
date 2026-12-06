package main

import (
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/api"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/store"
)

func startHookListener(repo *store.Store) (func(), error) {
	addr := os.Getenv("QUOTA_START_HOOK_LISTEN")
	if addr == "" {
		return func() {}, nil
	}
	token := os.Getenv("QUOTA_START_HOOK_TOKEN")
	id, err := strconv.Atoi(os.Getenv("QUOTA_START_HOOK_VMID"))
	if err != nil || id < 100 || id > 999999999 || !regexp.MustCompile("^[0-9a-fA-F]{64}$").MatchString(token) {
		return nil, errors.New("start hook needs a pilot VMID and a 64-digit hex token")
	}
	cert, err := tls.LoadX509KeyPair(os.Getenv("QUOTA_START_HOOK_TLS_CERT"), os.Getenv("QUOTA_START_HOOK_TLS_KEY"))
	if err != nil {
		return nil, errors.New("failed to load start hook TLS certificate and key")
	}
	listener, err := tls.Listen("tcp", addr, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}})
	if err != nil {
		return nil, err
	}
	server := &http.Server{
		Handler:           api.StartHookHandler(token, id, repo.StartExcess),
		ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 3 * time.Second,
		WriteTimeout: 3 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 4096,
	}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("start hook listener stopped", "error", err)
		}
	}()
	return func() { _ = server.Close() }, nil
}
