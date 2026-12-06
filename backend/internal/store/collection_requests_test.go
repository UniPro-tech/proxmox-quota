package store

import (
	"errors"
	"testing"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

func TestManualCollectionCoalescesRequestsAndRecordsTheResult(t *testing.T) {
	s, connect := testStore(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second)
	initial := domain.Snapshot{Cluster: "test", VMs: []domain.VM{{ID: 100, Node: "node1", CPU: 1, MemoryMiB: 512}}}
	apply(t, s, initial, at)
	previous, err := s.Inventory(ctx, s.Pool)
	must(t, err)

	// Schedule a normal collection before an administrator requests a fresh snapshot.
	normal, due, err := s.CollectionDue(ctx, s.Pool, at.Add(s.CollectInterval), true)
	must(t, err)
	if !due || normal.RequestID != 0 {
		t.Fatalf("unexpected scheduled attempt: %+v, due %t", normal, due)
	}
	actor := settingsActor("refresh-first")
	first, err := s.RequestCollection(ctx, actor)
	must(t, err)
	secondStore := *s
	secondStore.Pool = connect()
	second, err := secondStore.RequestCollection(ctx, settingsActor("refresh-second"))
	must(t, err)
	if first.ID == 0 || first != second || first.Status != "pending" {
		t.Fatalf("requests did not share one collection: %+v, %+v", first, second)
	}
	if _, err = s.RequestCollection(ctx, actor); !errors.Is(err, domain.ErrReplay) {
		t.Fatalf("expected replay rejection, got %v", err)
	}

	must(t, s.ApplySnapshot(ctx, s.Pool, initial, previous, normal, normal.StartedAt))
	result, err := secondStore.CollectionRequest(ctx, first.ID)
	must(t, err)
	if result.Status != "pending" {
		t.Fatalf("a collection started before the request satisfied it: %+v", result)
	}
	now := normal.StartedAt.Add(time.Second)
	manual, due, err := secondStore.CollectionDue(ctx, secondStore.Pool, now, true)
	must(t, err)
	if !due || manual.RequestID != first.ID {
		t.Fatalf("manual collection did not bypass the interval: %+v, due %t", manual, due)
	}
	initial.VMs[0].MemoryMiB = 1536
	must(t, secondStore.ApplySnapshot(ctx, secondStore.Pool, initial, previous, manual, now))
	result, err = s.CollectionRequest(ctx, first.ID)
	must(t, err)
	if result.Status != "ok" || result.Error != "" {
		t.Fatalf("unexpected successful request: %+v", result)
	}

	failed, err := s.RequestCollection(ctx, settingsActor("refresh-failure"))
	must(t, err)
	if failed.ID == first.ID {
		t.Fatal("a new request reused a completed attempt")
	}
	must(t, s.CollectionFailed(ctx, s.Pool, CollectionAttempt{StartedAt: now.Add(time.Second), RequestID: failed.ID}, "error", "Proxmox unavailable"))
	result, err = s.CollectionRequest(ctx, failed.ID)
	must(t, err)
	vms, err := s.ListVMs(ctx, "", "", 0)
	must(t, err)
	if result.Status != "error" || result.Error != "Proxmox unavailable" || len(vms) != 1 || vms[0].MemoryMiB != 1536 {
		t.Fatalf("failed request or last known inventory was lost: %+v, %+v", result, vms)
	}
}
