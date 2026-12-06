package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/store"
)

type Server struct {
	Store  *store.Store
	Key    []byte
	Issuer string
}

type handler func(http.ResponseWriter, *http.Request, domain.Actor, []byte)

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.Store.Pool.Ping(ctx); err != nil {
			failure(w, http.StatusServiceUnavailable, "データベースに接続できません")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("GET /v1/dashboard", s.secure(s.dashboard))
	mux.Handle("POST /v1/collection", s.secure(s.requestCollection))
	mux.Handle("GET /v1/collection", s.secure(s.collectionRequest))
	mux.Handle("GET /v1/vms", s.secure(s.vms))
	mux.Handle("GET /v1/notifications", s.secure(s.history))
	mux.Handle("POST /v1/pools", s.secure(s.savePool))
	mux.Handle("PUT /v1/pools", s.secure(s.savePool))
	mux.Handle("DELETE /v1/pools", s.secure(s.removePool))
	mux.Handle("PUT /v1/settings", s.secure(s.settings))
	return mux
}

func (s *Server) secure(next handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
		if err != nil {
			failure(w, http.StatusRequestEntityTooLarge, "リクエストが大きすぎます")
			return
		}
		actor, valid := authenticate(s.Key, s.Issuer, r, body, time.Now())
		if !valid {
			failure(w, http.StatusUnauthorized, "Web サーバーと管理者を確認できません")
			return
		}
		next(w, r, actor, body)
	})
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request, _ domain.Actor, _ []byte) {
	data, err := s.Store.Dashboard(r.Context(), time.Now())
	respond(w, data, err)
}

func (s *Server) requestCollection(w http.ResponseWriter, r *http.Request, actor domain.Actor, body []byte) {
	if len(body) > 0 {
		failure(w, http.StatusBadRequest, "再収集のリクエストにデータは指定できません")
		return
	}
	request, err := s.Store.RequestCollection(r.Context(), actor)
	if err != nil {
		respond(w, nil, err)
		return
	}
	writeJSON(w, http.StatusAccepted, request)
}

func (s *Server) collectionRequest(w http.ResponseWriter, r *http.Request, _ domain.Actor, _ []byte) {
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id < 1 {
		failure(w, http.StatusBadRequest, "再収集のリクエスト ID が正しくありません")
		return
	}
	request, err := s.Store.CollectionRequest(r.Context(), id)
	respond(w, request, err)
}

func (s *Server) vms(w http.ResponseWriter, r *http.Request, _ domain.Actor, _ []byte) {
	query := r.URL.Query()
	offset, valid := pageOffset(query.Get("page"))
	if !valid || len(query.Get("q")) > 255 || query.Get("pool") != "" && !domain.ValidPoolID(query.Get("pool")) {
		failure(w, http.StatusBadRequest, "検索条件が正しくありません")
		return
	}
	data, err := s.Store.ListVMs(r.Context(), query.Get("q"), query.Get("pool"), offset)
	respond(w, page(data), err)
}

func (s *Server) history(w http.ResponseWriter, r *http.Request, _ domain.Actor, _ []byte) {
	offset, valid := pageOffset(r.URL.Query().Get("page"))
	if !valid {
		failure(w, http.StatusBadRequest, "ページ番号が正しくありません")
		return
	}
	data, err := s.Store.ListHistory(r.Context(), offset)
	respond(w, page(data), err)
}

func pageOffset(raw string) (int, bool) {
	if raw == "" {
		return 0, true
	}
	value, err := strconv.Atoi(raw)
	return (value - 1) * store.PageSize, err == nil && value >= 1 && value <= 100000
}

type pageResult[T any] struct {
	Items   []T  `json:"items"`
	HasMore bool `json:"hasMore"`
}

func page[T any](data []T) pageResult[T] {
	if data == nil {
		data = []T{}
	}
	return pageResult[T]{data[:min(len(data), store.PageSize)], len(data) > store.PageSize}
}

func (s *Server) savePool(w http.ResponseWriter, r *http.Request, actor domain.Actor, body []byte) {
	var input struct {
		ID          string `json:"id"`
		ProxmoxUser string `json:"proxmoxUser"`
		Limit       struct {
			CPU       *int64 `json:"cpu"`
			MemoryMiB *int64 `json:"memoryMiB"`
			VMs       *int64 `json:"vms"`
		} `json:"limit"`
	}
	if !decode(body, &input) || input.Limit.CPU == nil || input.Limit.MemoryMiB == nil || input.Limit.VMs == nil {
		failure(w, http.StatusUnprocessableEntity, "CPU・メモリ・VM 台数に整数の上限を入力してください")
		return
	}
	pool := domain.PoolConfig{ID: input.ID, ProxmoxUser: input.ProxmoxUser,
		Limit: domain.Resources{CPU: *input.Limit.CPU, MemoryMiB: *input.Limit.MemoryMiB, VMs: *input.Limit.VMs}}
	if err := pool.Validate(); err != nil {
		failure(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	respond(w, nil, s.Store.SavePool(r.Context(), actor, pool, r.Method == http.MethodPost, time.Now()))
}

func (s *Server) removePool(w http.ResponseWriter, r *http.Request, actor domain.Actor, body []byte) {
	var input struct {
		ID string `json:"id"`
	}
	if !decode(body, &input) || !domain.ValidPoolID(input.ID) {
		failure(w, http.StatusUnprocessableEntity, "Pool ID の形式が正しくありません")
		return
	}
	respond(w, nil, s.Store.RemovePool(r.Context(), actor, input.ID, time.Now()))
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request, actor domain.Actor, body []byte) {
	var input struct {
		Enabled       *bool `json:"enabled"`
		ReminderHours int   `json:"reminderHours"`
	}
	if !decode(body, &input) || input.Enabled == nil || input.ReminderHours < 1 || input.ReminderHours > 8760 {
		failure(w, http.StatusUnprocessableEntity, "再通知間隔は 1～8760 時間で入力してください")
		return
	}
	respond(w, nil, s.Store.SaveSettings(r.Context(), actor, *input.Enabled, input.ReminderHours))
}

func decode(raw []byte, dst any) bool {
	if !json.Valid(raw) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst) == nil
}

func respond(w http.ResponseWriter, data any, err error) {
	switch {
	case err == nil && data == nil:
		w.WriteHeader(http.StatusNoContent)
	case err == nil:
		writeJSON(w, http.StatusOK, data)
	case errors.Is(err, domain.ErrNotFound):
		failure(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrReplay):
		failure(w, http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrUnknownPool) || errors.Is(err, domain.ErrWebhookUnavailable):
		failure(w, http.StatusUnprocessableEntity, err.Error())
	default:
		slog.Error("management API database operation failed", "error", err)
		failure(w, http.StatusInternalServerError, "データベース操作に失敗しました")
	}
}

func failure(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Debug("writing API response failed", "error", err)
	}
}
