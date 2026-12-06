package api

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

type startExcessLookup func(context.Context, int, time.Time) ([]domain.Excess, error)

// StartHookHandler exposes only the decision for one configured pilot VM.
// It must run on a separate TLS listener, not the administrative API mux.
func StartHookHandler(token string, pilotVM int, lookup startExcessLookup) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/hooks/start/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			failure(w, http.StatusUnauthorized, "hook authentication required")
			return
		}
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || id != pilotVM || r.PathValue("id") != strconv.Itoa(id) {
			failure(w, http.StatusNotFound, "VM not configured for the startup pilot")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		excess, err := lookup(ctx, id, time.Now())
		if err != nil {
			failure(w, http.StatusServiceUnavailable, "quota observation unavailable")
			return
		}
		result := struct {
			VMID     int    `json:"vmid"`
			Decision string `json:"decision"`
			Reason   string `json:"reason,omitempty"`
		}{VMID: id, Decision: "allow"}
		if len(excess) > 0 {
			result.Decision = "deny"
			details := make([]string, 0, len(excess))
			for _, item := range excess {
				label := map[string]string{"cpu": "vCPU", "memoryMiB": "memory MiB", "vms": "VMs"}[item.Resource]
				details = append(details, fmt.Sprintf("%s: %d / %d", label, item.Usage, item.Limit))
			}
			result.Reason = "Pool quota exceeded (" + strings.Join(details, ", ") + "). Reduce the allocation or remove a VM, then refresh quota collection."
		}
		writeJSON(w, http.StatusOK, result)
	})
	return mux
}
