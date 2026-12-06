package discord

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

type Webhook struct {
	address string
	client  *http.Client
	Key     string
}

var webhookPath = regexp.MustCompile(`^/api/(v10/)?webhooks/[0-9]+/[A-Za-z0-9._-]+$`)
var escapeText = strings.NewReplacer(`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "~", `\~`, "|", `\|`, "<", `\<`, "[", `\[`, "]", `\]`)

func New(address string, client *http.Client, allowHTTP bool) (*Webhook, error) {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.Fragment != "" || !webhookPath.MatchString(u.Path) ||
		(u.Scheme != "https" || u.Host != "discord.com") && !(allowHTTP && u.Scheme == "http" && u.Hostname() != "") {
		return nil, errors.New("DISCORD_WEBHOOK_URL must be a Discord channel webhook HTTPS URL")
	}
	u.Path = strings.Replace(u.Path, "/api/webhooks/", "/api/v10/webhooks/", 1)
	u.RawQuery = "wait=true"
	hash := sha256.Sum256([]byte(u.String()))
	return &Webhook{address: u.String(), client: client, Key: hex.EncodeToString(hash[:])}, nil
}

type mentionPolicy struct {
	Parse []string `json:"parse"`
}

type message struct {
	Content         string        `json:"content"`
	AllowedMentions mentionPolicy `json:"allowed_mentions"`
}

func format(delivery domain.Delivery) message {
	var resourceNames = map[string]string{"cpu": "CPU (vCPU)", "memoryMiB": "メモリ (MiB)", "vms": "VM (台)"}
	heading := "個人 Pool の割当量が上限を超過しています。"
	if delivery.Kind == "resolution" {
		heading = "個人 Pool の割当量が上限内に戻りました。"
	}
	content := fmt.Sprintf("%s\n所有者 %s\nPool %s\n集計時刻 %s",
		heading, escapeText.Replace(delivery.ProxmoxUser), escapeText.Replace(delivery.PoolID), delivery.CollectedAt.UTC().Format(time.RFC3339))
	for _, metric := range delivery.Exceeded {
		content += fmt.Sprintf("\n%s  割当 %d / 上限 %d", resourceNames[metric.Resource], metric.Usage, metric.Limit)
	}
	return message{content, mentionPolicy{Parse: []string{}}}
}

func (w *Webhook) Send(ctx context.Context, delivery domain.Delivery) domain.SendResult {
	body, err := json.Marshal(format(delivery))
	if err != nil {
		return domain.SendResult{Status: "failed", Reason: "Discord payload could not be encoded"}
	}
	var connected atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, w.address, bytes.NewReader(body))
	if err != nil {
		return domain.SendResult{Status: "failed", Reason: "Discord Webhook request is invalid"}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		if !connected.Load() {
			return domain.SendResult{Status: "retry", Reason: "Discord connection failed before a request could be sent"}
		}
		return domain.SendResult{Status: "unknown", Reason: "Discord request timed out or the connection closed before confirmation"}
	}
	defer resp.Body.Close()
	var pause time.Duration
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		pause = seconds(resp.Header.Get("X-RateLimit-Reset-After"))
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		retry := seconds(resp.Header.Get("Retry-After"))
		var rate struct {
			RetryAfter json.Number `json:"retry_after"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 32<<10)).Decode(&rate) == nil {
			retry = max(retry, seconds(rate.RetryAfter.String()))
		}
		pause = max(pause, retry, time.Second)
		return domain.SendResult{Status: "retry", Reason: "Discord HTTP 429 (rate limit)", RetryAfter: retry, WebhookPause: pause}
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		var confirmation struct {
			ID string `json:"id"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&confirmation) == nil {
			id, err := strconv.ParseUint(confirmation.ID, 10, 64)
			if err == nil && id > 0 && strconv.FormatUint(id, 10) == confirmation.ID {
				return domain.SendResult{Status: "sent", MessageID: confirmation.ID, WebhookPause: pause}
			}
		}
		return domain.SendResult{Status: "unknown", Reason: "Discord response did not include a confirmed message ID", WebhookPause: pause}
	case resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 404:
		return domain.SendResult{Status: "blocked", Reason: fmt.Sprintf("Discord HTTP %d; replace or correct the Webhook URL", resp.StatusCode)}
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout:
		return domain.SendResult{Status: "failed", Reason: fmt.Sprintf("Discord rejected the message (HTTP %d)", resp.StatusCode), WebhookPause: pause}
	default:
		return domain.SendResult{Status: "unknown", Reason: fmt.Sprintf("Discord HTTP %d without a delivery confirmation", resp.StatusCode), WebhookPause: pause}
	}
}

func seconds(raw string) time.Duration {
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return time.Duration(min(v, 86400) * float64(time.Second))
}
