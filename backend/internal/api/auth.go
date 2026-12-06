package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

const AssertionHeader = "X-Quota-Assertion"

var requestIDPattern = regexp.MustCompile(`^[a-zA-Z0-9-]{16,80}$`)

type assertion struct {
	domain.Actor
	Audience  string `json:"aud"`
	Scope     string `json:"scope"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	BodyHash  string `json:"bodyHash"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

func authenticate(key []byte, issuer string, r *http.Request, body []byte, now time.Time) (domain.Actor, bool) {
	var claims assertion
	raw := r.Header.Get(AssertionHeader)
	encoded, signed, split := strings.Cut(raw, ".")
	if !split || len(raw) > 8192 || len(key) < 32 || issuer == "" {
		return domain.Actor{}, false
	}
	signature, err := base64.RawURLEncoding.DecodeString(signed)
	if err != nil {
		return domain.Actor{}, false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("quota-internal-v1." + encoded))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return domain.Actor{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		return domain.Actor{}, false
	}
	hash := sha256.Sum256(body)
	valid := claims.Issuer == issuer && claims.Caller == "quota-web" &&
		claims.Audience == "quota-api" && claims.Scope == "administrator" &&
		claims.Subject != "" && len(claims.Subject) <= 255 && claims.SessionID != "" && len(claims.SessionID) <= 255 &&
		requestIDPattern.MatchString(claims.RequestID) &&
		claims.Method == r.Method && claims.Path == r.URL.RequestURI() && claims.BodyHash == hex.EncodeToString(hash[:]) &&
		claims.IssuedAt <= now.Add(5*time.Second).Unix() && claims.ExpiresAt > now.Unix() &&
		claims.ExpiresAt > claims.IssuedAt && claims.ExpiresAt-claims.IssuedAt <= 30
	if !valid {
		return domain.Actor{}, false
	}
	return claims.Actor, true
}
