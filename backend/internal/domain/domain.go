package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

const MaxSafeInteger = 1<<53 - 1

var (
	ErrReplay             = errors.New("この操作はすでに処理されています")
	ErrNotFound           = errors.New("登録が見つかりません")
	ErrConflict           = errors.New("Pool または所有者はすでに登録されています")
	ErrUnknownPool        = errors.New("正常に取得できた Proxmox の Pool を選択してください")
	ErrWebhookUnavailable = errors.New("サーバーで Discord Webhook URL を設定してください")
	poolPattern           = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+){0,2}$`)
	userPattern           = regexp.MustCompile(`^[^![:space:][:cntrl:]]+@[A-Za-z0-9._-]+$`)
)

type Resources struct {
	CPU       int64 `json:"cpu"`
	MemoryMiB int64 `json:"memoryMiB"`
	VMs       int64 `json:"vms"`
}

type Excess struct {
	Resource string `json:"resource"`
	Usage    int64  `json:"usage"`
	Limit    int64  `json:"limit"`
}

func Exceeded(usage, limit Resources) []Excess {
	result := []Excess{}
	for _, resource := range []Excess{
		{"cpu", usage.CPU, limit.CPU},
		{"memoryMiB", usage.MemoryMiB, limit.MemoryMiB},
		{"vms", usage.VMs, limit.VMs},
	} {
		if resource.Usage > resource.Limit {
			result = append(result, resource)
		}
	}
	return result
}

type VM struct {
	ID        int    `json:"id"`
	UID       string `json:"uid,omitempty"`
	Name      string `json:"name"`
	Node      string `json:"node"`
	PoolID    string `json:"poolId"`
	Status    string `json:"status"`
	Template  bool   `json:"template"`
	CPU       int64  `json:"cpu"`
	MemoryMiB int64  `json:"memoryMiB"`
}

func Aggregate(vms []VM) (map[string]Resources, error) {
	totals := make(map[string]Resources)
	seen := make(map[int]VM, len(vms))
	for _, vm := range vms {
		if prior, ok := seen[vm.ID]; ok {
			if prior != vm {
				return nil, fmt.Errorf("VM %d has conflicting observations", vm.ID)
			}
			continue
		}
		seen[vm.ID] = vm
		if vm.PoolID == "" {
			continue
		}
		usage := totals[vm.PoolID]
		if vm.CPU < 1 || vm.CPU > MaxSafeInteger-usage.CPU || vm.MemoryMiB < 1 || vm.MemoryMiB > MaxSafeInteger-usage.MemoryMiB {
			return nil, fmt.Errorf("VM %d has out-of-range resources", vm.ID)
		}
		usage.CPU += vm.CPU
		usage.MemoryMiB += vm.MemoryMiB
		usage.VMs++
		totals[vm.PoolID] = usage
	}
	return totals, nil
}

type Snapshot struct {
	Cluster string
	Pools   []string
	VMs     []VM
}

type Collection struct {
	Status          string     `json:"status"`
	LastAttempt     *time.Time `json:"lastAttempt"`
	LastSuccess     *time.Time `json:"lastSuccess"`
	Error           string     `json:"error"`
	Stale           bool       `json:"stale"`
	IntervalSeconds int64      `json:"intervalSeconds"`
}

func (c Collection) Usable(now time.Time, maxAge time.Duration) bool {
	return c.Status == "ok" && !c.IsStale(now, maxAge)
}

func (c Collection) IsStale(now time.Time, maxAge time.Duration) bool {
	return c.LastSuccess == nil || !now.Before(c.LastSuccess.Add(maxAge))
}

func MissingIDs(previous, absent []int) (confirmed bool) {
	return len(absent) == 0 || slices.Equal(previous, absent)
}

type PoolConfig struct {
	ID          string    `json:"id"`
	ProxmoxUser string    `json:"proxmoxUser"`
	Limit       Resources `json:"limit"`
}

func ValidPoolID(id string) bool {
	return len(id) <= 255 && poolPattern.MatchString(id)
}

func (p PoolConfig) Validate() error {
	switch {
	case !ValidPoolID(p.ID):
		return errors.New("Pool ID の形式が正しくありません")
	case len(p.ProxmoxUser) > 255 || !userPattern.MatchString(p.ProxmoxUser):
		return errors.New("Proxmox ユーザーを user@realm 形式で入力してください")
	}
	for _, value := range []int64{p.Limit.CPU, p.Limit.MemoryMiB, p.Limit.VMs} {
		if value < 0 || value > MaxSafeInteger {
			return errors.New("上限は 0～9007199254740991 の整数で入力してください")
		}
	}
	return nil
}

type Pool struct {
	PoolConfig
	Usage              *Resources `json:"usage"`
	CollectedAt        *time.Time `json:"collectedAt"`
	Present            bool       `json:"present"`
	BreachSince        *time.Time `json:"breachSince"`
	Exceeded           []Excess   `json:"exceeded"`
	NextReminder       *time.Time `json:"nextReminder"`
	NextAttempt        *time.Time `json:"nextAttempt"`
	NotificationStatus string     `json:"notificationStatus"`
}

type Settings struct {
	Enabled           bool       `json:"enabled"`
	ReminderHours     int        `json:"reminderHours"`
	WebhookConfigured bool       `json:"webhookConfigured"`
	WebhookError      string     `json:"webhookError"`
	WebhookPauseUntil *time.Time `json:"webhookPauseUntil"`
}

type Actor struct {
	Issuer    string `json:"issuer"`
	Subject   string `json:"subject"`
	SessionID string `json:"sessionId"`
	Caller    string `json:"caller"`
	RequestID string `json:"requestId"`
}

type Delivery struct {
	ID          int64
	EpisodeID   int64
	Attempt     int
	Kind        string
	PoolID      string
	ProxmoxUser string
	Exceeded    []Excess
	CollectedAt time.Time
}

type SendResult struct {
	// retry means that the message is known not to have been delivered.
	Status       string
	Reason       string
	MessageID    string
	RetryAfter   time.Duration
	WebhookPause time.Duration
}

func RetryDelay(attempt int) time.Duration {
	// 1, 2, 4, ... up to 60 minutes, independently of the reminder interval.
	return min(time.Hour, time.Minute*(1<<max(0, min(attempt-1, 6))))
}

type History struct {
	ID          int64      `json:"id"`
	DeliveryID  int64      `json:"deliveryId"`
	PoolID      string     `json:"poolId"`
	ProxmoxUser string     `json:"proxmoxUser"`
	Kind        string     `json:"kind"`
	Attempt     int        `json:"attempt"`
	Status      string     `json:"status"`
	StartedAt   time.Time  `json:"startedAt"`
	FinishedAt  *time.Time `json:"finishedAt"`
	RetryAt     *time.Time `json:"retryAt"`
	Reason      string     `json:"reason"`
	MessageID   string     `json:"messageId"`
	CollectedAt time.Time  `json:"collectedAt"`
	Exceeded    []Excess   `json:"exceeded"`
}
