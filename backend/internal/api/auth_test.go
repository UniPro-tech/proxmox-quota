package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

func TestSignedAdminRequest(t *testing.T) {
	now := time.Unix(1800000000, 0)
	issuer := "https://fixture.invalid"
	key := []byte("an-isolated-test-key-with-at-least-32-bytes")
	path := "/v1/settings"
	body := []byte(`{"enabled":true,"reminderHours":72}`)
	r := httptest.NewRequest("PUT", path, nil)
	actor := domain.Actor{Caller: "quota-web", Issuer: issuer, Subject: "admin-subject", SessionID: "session-from-database", RequestID: "f4d133e3-3103-4410-b600-cc1b60d285cf"}
	for _, test := range []string{"valid", "unsigned", "wrong caller", "wrong role", "wrong issuer", "expired", "tampered body", "wrong path"} {
		t.Run(test, func(t *testing.T) {
			hash := sha256.Sum256(body)
			c := assertion{Actor: actor, Audience: "quota-api", Scope: "administrator", Method: "PUT", Path: path,
				BodyHash: hex.EncodeToString(hash[:]), IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 20}
			bytes := body
			switch test {
			case "wrong caller":
				c.Caller = "browser"
			case "wrong role":
				c.Scope = "viewer"
			case "wrong issuer":
				c.Issuer = "https://other.invalid"
			case "expired":
				c.IssuedAt, c.ExpiresAt = now.Unix()-21, now.Unix()-1
			case "tampered body":
				bytes = []byte("{}")
			case "wrong path":
				c.Path += "?extra=1"
			}
			raw, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			encoded := base64.RawURLEncoding.EncodeToString(raw)
			mac := hmac.New(sha256.New, key)
			mac.Write([]byte("quota-internal-v1." + encoded))
			r.Header.Set(AssertionHeader, encoded+"."+base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
			r.Header.Set("X-Admin-ID", "browser-supplied")
			r.Header.Set("X-Role", "administrator")
			if test == "unsigned" {
				r.Header.Del(AssertionHeader)
			}
			received, valid := authenticate(key, issuer, r, bytes, now)
			if valid != (test == "valid") || valid && received != actor {
				t.Fatalf("unexpected authenticated actor %v, valid=%v", received, valid)
			}
		})
	}
}
