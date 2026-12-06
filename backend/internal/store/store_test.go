package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testStore(t *testing.T) (*Store, func() *pgxpool.Pool) {
	t.Helper()
	address := os.Getenv("TEST_DATABASE_URL")
	if address == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := t.Context()
	root, err := pgxpool.New(ctx, address)
	must(t, err)
	schema := pgx.Identifier{"quota_test_" + strconv.FormatInt(time.Now().UnixNano(), 10)}.Sanitize()
	_, err = root.Exec(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	t.Cleanup(func() {
		defer root.Close()
		_, err := root.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		if err != nil {
			t.Error(err)
		}
	})
	connect := func() *pgxpool.Pool {
		cfg, err := pgxpool.ParseConfig(address)
		must(t, err)
		cfg.ConnConfig.RuntimeParams["search_path"] = schema
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		must(t, err)
		t.Cleanup(pool.Close)
		return pool
	}
	db := connect()
	must(t, Migrate(ctx, db))
	must(t, Migrate(ctx, db))
	return &Store{Pool: db, StaleAfter: 14 * 24 * time.Hour, CollectInterval: 15 * time.Minute,
		WebhookKey: "test-webhook"}, connect
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func settingsActor(n string) domain.Actor {
	return domain.Actor{
		Issuer: "https://fixture.invalid", Subject: "fixture-admin", Caller: "quota-web", SessionID: "fixture-session", RequestID: n,
	}
}

func apply(t *testing.T, s *Store, snapshot domain.Snapshot, at time.Time) {
	t.Helper()
	ctx := t.Context()
	previous, err := s.Inventory(ctx, s.Pool)
	must(t, err)
	must(t, s.ApplySnapshot(ctx, s.Pool, snapshot, previous, CollectionAttempt{StartedAt: at}, at))
}

func TestCollectionKeepsLastKnownValuesAndMovesUsage(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second)
	vm := domain.VM{ID: 100, Node: "node1", PoolID: "a", Status: "stopped", CPU: 4, MemoryMiB: 2048}
	snapshot := domain.Snapshot{Cluster: "test", Pools: []string{"a", "b", "shared"}, VMs: []domain.VM{vm}}
	apply(t, s, snapshot, at)
	must(t, s.SavePool(ctx, settingsActor("register-a"), domain.PoolConfig{
		ID: "a", ProxmoxUser: "alice@oidc", Limit: domain.Resources{CPU: 4, MemoryMiB: 2048, VMs: 1},
	}, true, at))
	must(t, s.SavePool(ctx, settingsActor("register-b"), domain.PoolConfig{
		ID: "b", ProxmoxUser: "bob@oidc", Limit: domain.Resources{CPU: 3, MemoryMiB: 2048, VMs: 1},
	}, true, at))

	check := func(label, status string, first, second int64, over bool) {
		t.Helper()
		result, err := s.Dashboard(ctx, at)
		must(t, err)
		if len(result.Pools) != 2 || result.Collection.Status != status || result.Pools[0].Usage.CPU != first ||
			result.Pools[1].Usage.CPU != second || (result.Pools[1].BreachSince != nil) != over {
			t.Fatalf("%s: %+v / %+v", label, result.Collection, result.Pools)
		}
	}
	check("equality is within limits", "ok", 4, 0, false)

	at = at.Add(15 * time.Minute)
	snapshot.VMs[0].Node = "node2"
	snapshot.VMs[0].PoolID = "b"
	apply(t, s, snapshot, at)
	check("move between personal pools", "ok", 0, 4, true)
	firstHealthy := at

	at = at.Add(15 * time.Minute)
	must(t, s.CollectionFailed(ctx, s.Pool, CollectionAttempt{StartedAt: at}, "error", "node unavailable"))
	check("error cannot resolve a breach", "error", 0, 4, true)
	result, err := s.Dashboard(ctx, at)
	must(t, err)
	if !result.Collection.LastSuccess.Equal(firstHealthy) || !result.Collection.LastAttempt.Equal(at) || result.Collection.Error != "node unavailable" {
		t.Fatalf("collection timestamps differ: %+v", result.Collection)
	}
	snapshot.VMs[0].PoolID = "shared"
	at = at.Add(15 * time.Minute)
	apply(t, s, snapshot, at)
	check("move to shared pool", "ok", 0, 0, false)

	// A missing inventory entry must survive one more successful scan, with
	// interrupted confirmations restarted from scratch.
	snapshot.VMs = nil
	at = at.Add(15 * time.Minute)
	apply(t, s, snapshot, at)
	check("first missing scan", "confirming", 0, 0, false)
	vms, err := s.ListVMs(ctx, "", "", 0)
	must(t, err)
	if len(vms) != 1 || vms[0].PoolID != "shared" {
		t.Fatalf("last known VM discarded: %v", vms)
	}
	must(t, s.CollectionFailed(ctx, s.Pool, CollectionAttempt{StartedAt: at.Add(time.Minute)}, "error", "timeout"))
	at = at.Add(15 * time.Minute)
	apply(t, s, snapshot, at)
	check("confirmation restarted", "confirming", 0, 0, false)
	at = at.Add(15 * time.Minute)
	apply(t, s, snapshot, at)
	check("deletion confirmed", "ok", 0, 0, false)
	vms, err = s.ListVMs(ctx, "", "", 0)
	must(t, err)
	if len(vms) != 0 {
		t.Fatalf("confirmed deletion retained: %v", vms)
	}
}

func TestNotificationLifecycleAcrossDatabaseSessions(t *testing.T) {
	s, connect := testStore(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second)
	snapshot := domain.Snapshot{
		Cluster: "test", Pools: []string{"personal/alice"},
		VMs: []domain.VM{{ID: 101, Node: "node1", PoolID: "personal/alice", Template: true, CPU: 2, MemoryMiB: 1024}},
	}
	apply(t, s, snapshot, at)
	must(t, s.SaveSettings(ctx, settingsActor("settings"), true, 72))
	p := domain.PoolConfig{ID: "personal/alice", ProxmoxUser: "alice@oidc",
		Limit: domain.Resources{CPU: 1, MemoryMiB: 1024, VMs: 1}}
	must(t, s.SavePool(ctx, settingsActor("register-pool"), p, true, at))
	get := func(at time.Time, kind string) *domain.Delivery {
		t.Helper()
		d, err := s.Claim(ctx, s.Pool, at)
		must(t, err)
		if kind == "" && d != nil || kind != "" && (d == nil || d.Kind != kind) {
			t.Fatalf("expected %q, got %+v", kind, d)
		}
		return d
	}
	initial := get(at, "initial")
	if initial.Attempt != 1 || initial.ProxmoxUser != p.ProxmoxUser || len(initial.Exceeded) != 1 || initial.Exceeded[0].Resource != "cpu" {
		t.Fatalf("invalid initial notification: %+v", initial)
	}
	must(t, s.Finish(ctx, s.Pool, *initial, at, domain.SendResult{Status: "retry", Reason: "DNS failed"}))
	state, err := s.Dashboard(ctx, at)
	must(t, err)
	if state.Pools[0].NextReminder != nil || !state.Pools[0].NextAttempt.Equal(at.Add(time.Minute)) {
		t.Fatalf("retry and reminder were conflated: %+v", state.Pools[0])
	}
	get(at.Add(59*time.Second), "")
	at = at.Add(time.Minute)
	retry := get(at, "initial")
	if retry.ID != initial.ID || retry.Attempt != 2 {
		t.Fatalf("retry changed job: %+v", retry)
	}
	must(t, s.Finish(ctx, s.Pool, *retry, at, domain.SendResult{Status: "sent", MessageID: "123456789012345679"}))

	s.Pool.Close()
	s.Pool = connect()
	must(t, Migrate(ctx, s.Pool))
	get(at, "")
	get(at.Add(72*time.Hour-time.Second), "")
	at = at.Add(72 * time.Hour)
	apply(t, s, snapshot, at)
	reminder := get(at, "reminder")
	must(t, s.Finish(ctx, s.Pool, *reminder, at, domain.SendResult{Status: "retry", Reason: "rate limit", RetryAfter: 2 * time.Minute}))
	state, err = s.Dashboard(ctx, at)
	must(t, err)
	if !state.Pools[0].NextReminder.Equal(at) || !state.Pools[0].NextAttempt.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("reminder and retry should be separate: %+v", state.Pools[0])
	}
	at = at.Add(2 * time.Minute)
	secondAttempt := get(at, "reminder")
	if secondAttempt.ID != reminder.ID {
		t.Fatal("a failed reminder produced an extra reminder")
	}

	// Lose the process after committing the attempt and before storing a result.
	s.Pool.Close()
	s.Pool = connect()
	must(t, s.WithLock(ctx, DeliveryLock, func(db DB) error { return s.RecoverSending(ctx, db, at) }))
	get(at, "")
	history, err := s.ListHistory(ctx, 0)
	must(t, err)
	if len(history) != 4 || history[0].Status != "unknown" || history[1].RetryAt == nil ||
		history[2].MessageID != "123456789012345679" || history[3].Reason != "DNS failed" {
		t.Fatalf("unexpected durable history: %+v", history)
	}

	// Recovery cancels future reminders; a new breach starts a new episode.
	at = at.Add(time.Minute)
	snapshot.VMs[0].CPU = 1
	apply(t, s, snapshot, at)
	resolution := get(at, "resolution")
	if resolution.EpisodeID != initial.EpisodeID || resolution.ProxmoxUser != p.ProxmoxUser || !resolution.CollectedAt.Equal(at) {
		t.Fatalf("unexpected resolution: %+v", resolution)
	}
	must(t, s.Finish(ctx, s.Pool, *resolution, at, domain.SendResult{Status: "sent"}))
	get(at.Add(3*24*time.Hour), "")
	snapshot.VMs[0].CPU = 2
	at = at.Add(time.Minute)
	apply(t, s, snapshot, at)
	newBreach := get(at, "initial")
	if newBreach.EpisodeID == initial.EpisodeID || newBreach.Attempt != 1 {
		t.Fatalf("new breach did not open a new episode: %+v", newBreach)
	}
	must(t, s.Finish(ctx, s.Pool, *newBreach, at, domain.SendResult{Status: "retry", Reason: "prior to dispatch"}))
	snapshot.VMs[0].CPU = 1
	at = at.Add(time.Minute)
	apply(t, s, snapshot, at)
	secondResolution := get(at, "resolution")
	if secondResolution.EpisodeID != newBreach.EpisodeID {
		t.Fatalf("expected resolution for the new breach: %+v", secondResolution)
	}
	must(t, s.Finish(ctx, s.Pool, *secondResolution, at, domain.SendResult{Status: "sent"}))
	apply(t, s, snapshot, at.Add(time.Second))
	get(at.Add(time.Second), "")
}

func TestResolutionNotificationRetriesAfterClosingAnInFlightBreach(t *testing.T) {
	s, connect := testStore(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second)
	snapshot := domain.Snapshot{Cluster: "test", Pools: []string{"personal/alice"},
		VMs: []domain.VM{{ID: 101, Node: "node1", PoolID: "personal/alice", CPU: 2, MemoryMiB: 1024}}}
	apply(t, s, snapshot, at)
	must(t, s.SaveSettings(ctx, settingsActor("enable"), true, 72))
	p := domain.PoolConfig{ID: "personal/alice", ProxmoxUser: "alice@oidc", Limit: domain.Resources{CPU: 1, MemoryMiB: 1024, VMs: 1}}
	must(t, s.SavePool(ctx, settingsActor("register"), p, true, at))

	initial, err := s.Claim(ctx, s.Pool, at)
	must(t, err)
	if initial == nil || initial.Kind != "initial" {
		t.Fatalf("expected initial notification: %+v", initial)
	}
	at = at.Add(time.Minute)
	snapshot.VMs[0].CPU = 1
	apply(t, s, snapshot, at)
	must(t, s.Finish(ctx, s.Pool, *initial, at, domain.SendResult{Status: "retry", Reason: "connection failed"}))

	resolution, err := s.Claim(ctx, s.Pool, at)
	must(t, err)
	if resolution == nil || resolution.Kind != "resolution" || resolution.EpisodeID != initial.EpisodeID {
		t.Fatalf("expected resolution after the in-flight alert: %+v", resolution)
	}
	must(t, s.Finish(ctx, s.Pool, *resolution, at, domain.SendResult{Status: "retry", Reason: "connection failed"}))
	must(t, s.RemovePool(ctx, settingsActor("remove"), p.ID, at))
	s.Pool.Close()
	s.Pool = connect()
	retry, err := s.Claim(ctx, s.Pool, at.Add(time.Minute))
	must(t, err)
	if retry == nil || retry.ID != resolution.ID || retry.Attempt != 2 || retry.ProxmoxUser != p.ProxmoxUser || !retry.CollectedAt.Equal(at) {
		t.Fatalf("resolution retry did not use the saved closure data: %+v", retry)
	}
	must(t, s.Finish(ctx, s.Pool, *retry, at.Add(time.Minute), domain.SendResult{Status: "sent"}))
	remaining, err := s.Claim(ctx, s.Pool, at.Add(2*time.Minute))
	must(t, err)
	if remaining != nil {
		t.Fatalf("unexpected delivery after resolution: %+v", remaining)
	}
}

func TestWorkersShareAnExclusiveDatabaseLock(t *testing.T) {
	first, connect := testStore(t)
	second := *first
	second.Pool = connect()
	ctx := t.Context()
	must(t, first.WithLock(ctx, CollectionLock, func(DB) error {
		return second.WithLock(ctx, CollectionLock, func(DB) error {
			return errors.New("another worker acquired the held collection lock")
		})
	}))
	entered := false
	must(t, second.WithLock(ctx, CollectionLock, func(DB) error { entered = true; return nil }))
	if !entered {
		t.Fatal("collection lock was not released")
	}
}

func TestAdminUpdatesAuditTheAuthenticatedActor(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	actor := settingsActor("settings-replay")
	must(t, s.SaveSettings(ctx, actor, true, 42))
	err := s.SaveSettings(ctx, actor, false, 52)
	if !errors.Is(err, domain.ErrReplay) {
		t.Fatalf("expected replay rejection, got %v", err)
	}
	var identity string
	var hours int
	err = s.Pool.QueryRow(ctx, `SELECT a.oidc_subject||':'||a.caller, q.reminder_hours
		FROM quota_admin_audit a CROSS JOIN quota_settings q WHERE a.request_id=$1`, actor.RequestID).Scan(&identity, &hours)
	must(t, err)
	if identity != fmt.Sprintf("%s:%s", actor.Subject, actor.Caller) || hours != 42 {
		t.Fatalf("unexpected audit or settings: %s / %d", identity, hours)
	}
}

func TestDiscordDeploymentSettingsPreserveUnsetValues(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	must(t, s.SaveSettings(ctx, settingsActor("previous-settings"), true, 36))
	must(t, s.ApplyDiscordSettings(ctx, nil, 0))
	settings, err := s.settings(ctx, s.Pool)
	must(t, err)
	if !settings.Enabled || settings.ReminderHours != 36 {
		t.Fatalf("saved settings were reset: %+v", settings)
	}
	disabled := false
	must(t, s.ApplyDiscordSettings(ctx, &disabled, 0))
	settings, err = s.settings(ctx, s.Pool)
	must(t, err)
	if settings.Enabled || settings.ReminderHours != 36 {
		t.Fatalf("enablement override affected the interval: %+v", settings)
	}
	must(t, s.ApplyDiscordSettings(ctx, nil, 72))
	settings, err = s.settings(ctx, s.Pool)
	must(t, err)
	if settings.Enabled || settings.ReminderHours != 72 {
		t.Fatalf("interval override affected enablement: %+v", settings)
	}
}
