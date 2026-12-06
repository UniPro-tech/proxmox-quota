package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

func TestStartHookHandler(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, header, decision string
		code                                 int
		excess                               []domain.Excess
		err                                  error
	}{
		{"within limit", "POST", "/v1/hooks/start/101", "Bearer hook", "allow", 200, nil, nil},
		{"exceeded", "POST", "/v1/hooks/start/101", "Bearer hook", "deny", 200, []domain.Excess{{Resource: "cpu", Usage: 5, Limit: 4}}, nil},
		{"unavailable", "POST", "/v1/hooks/start/101", "Bearer hook", "", 503, nil, errors.New("stale")},
		{"wrong VM", "POST", "/v1/hooks/start/102", "Bearer hook", "", 404, nil, nil},
		{"wrong token", "POST", "/v1/hooks/start/101", "Bearer admin", "", 401, nil, nil},
		{"admin not exposed", "GET", "/v1/dashboard", "Bearer hook", "", 404, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := StartHookHandler("hook", 101, func(_ context.Context, id int, _ time.Time) ([]domain.Excess, error) {
				calls++
				if id != 101 {
					t.Fatalf("wrong VM %d", id)
				}
				return tc.excess, tc.err
			})
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Header.Set("Authorization", tc.header)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatalf("HTTP %d, want %d", w.Code, tc.code)
			}
			if tc.code < 500 && tc.code != 200 && calls != 0 {
				t.Fatal("unexpected quota lookup")
			}
			if tc.decision != "" {
				var result struct {
					Decision string
					VMID     int
					Reason   string
				}
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Decision != tc.decision ||
					result.VMID != 101 || (result.Reason != "") != (tc.decision == "deny") {
					t.Fatalf("invalid decision %s", w.Body.String())
				}
			}
		})
	}
}
