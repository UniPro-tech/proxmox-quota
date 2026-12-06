package discord

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

func TestDiscordWebhookResults(t *testing.T) {
	for _, test := range []struct {
		code             int
		response, status string
	}{
		{200, `{"id":"123456789012345678"}`, "sent"},
		{200, `{}`, "unknown"},
		{429, `{"retry_after":2.5}`, "retry"},
		{404, `{}`, "blocked"},
		{504, `{}`, "unknown"},
	} {
		t.Run(test.status, func(t *testing.T) {
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var m message
				err := json.NewDecoder(r.Body).Decode(&m)
				if r.URL.Path != "/api/v10/webhooks/12/test" || r.URL.Query().Get("wait") != "true" ||
					err != nil || len(m.AllowedMentions.Parse) != 0 || m.AllowedMentions.Parse == nil ||
					!strings.Contains(m.Content, "所有者 person@oidc") || strings.Contains(m.Content, "<@") ||
					!strings.Contains(m.Content, "割当 2048 / 上限 1024") {
					t.Errorf("unexpected Discord request: %+v %+v (%v)", r.URL, m, err)
				}
				w.WriteHeader(test.code)
				_, _ = w.Write([]byte(test.response))
			}))
			defer fake.Close()
			webhook, err := New(fake.URL+"/api/webhooks/12/test", fake.Client(), true)
			if err != nil {
				t.Fatal(err)
			}
			result := webhook.Send(context.Background(), domain.Delivery{
				PoolID: "personal/a", ProxmoxUser: "person@oidc",
				Exceeded: []domain.Excess{{Resource: "memoryMiB", Usage: 2048, Limit: 1024}}, CollectedAt: time.Now(),
			})
			if result.Status != test.status || test.code == 429 && result.RetryAfter != 2500*time.Millisecond {
				t.Fatalf("Discord result: %+v", result)
			}
		})
	}
}

func TestTimeoutAfterDispatchIsUnknown(t *testing.T) {
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	defer close(release)
	client := server.Client()
	client.Timeout = 150 * time.Millisecond
	webhook, err := New(server.URL+"/api/webhooks/12/test", client, true)
	if err != nil {
		t.Fatal(err)
	}
	result := webhook.Send(context.Background(), domain.Delivery{ProxmoxUser: "person@oidc"})
	select {
	case <-arrived:
	default:
		t.Fatal("Discord fixture did not receive the request before timeout")
	}
	if result.Status != "unknown" {
		t.Fatalf("unexpected timeout result: %+v", result)
	}
}
