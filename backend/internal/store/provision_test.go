package store

import (
	"errors"
	"testing"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

func TestAutomaticPoolRegistrationPersistsAndSkipsExistingOwners(t *testing.T) {
	s, reconnect := testStore(t)
	s.PoolProvisioning = true
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	manual := domain.PoolConfig{ID: "existing", ProxmoxUser: "existing@pve"}
	limits := domain.Resources{CPU: 1, MemoryMiB: 1, VMs: 1}
	alice := PoolProvision{PoolConfig: domain.PoolConfig{ID: "personal/alice", ProxmoxUser: "alice@pve", Limit: limits}, Roles: []string{"PVEVMAdmin"}}
	existing := PoolProvision{PoolConfig: domain.PoolConfig{ID: "personal/existing", ProxmoxUser: "existing@pve", Limit: limits}, Roles: alice.Roles}
	apply(t, s, domain.Snapshot{Cluster: "test", Pools: []string{"existing", "personal/alice"}}, now)
	must(t, s.SavePool(ctx, settingsActor("existing"), manual, true, now))

	jobs, err := s.QueuePoolProvisions(ctx, s.Pool, []PoolProvision{alice, existing})
	must(t, err)
	if len(jobs) != 1 || jobs[0].ID != alice.ID || jobs[0].Marker == "" {
		t.Fatalf("unexpected work: %+v", jobs)
	}
	if err := s.SavePool(ctx, settingsActor("manual-race"), alice.PoolConfig, true, now); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("manual registration took a reserved pool: %v", err)
	}
	must(t, s.RecordPoolProvisionError(ctx, s.Pool, jobs[0], now, "fixture ACL failure"))
	dashboard, err := s.Dashboard(ctx, now)
	must(t, err)
	if len(dashboard.Pools) != 1 || dashboard.Provisioning.Pending != 1 || len(dashboard.Provisioning.Failures) != 1 {
		t.Fatalf("unexpected pending state: %+v", dashboard)
	}

	restarted := *s
	restarted.Pool = reconnect()
	afterRestart, err := restarted.QueuePoolProvisions(ctx, restarted.Pool, []PoolProvision{alice, existing})
	must(t, err)
	if len(afterRestart) != 1 || afterRestart[0].Marker != jobs[0].Marker {
		t.Fatalf("lost the provisioning marker after restart: %+v", afterRestart)
	}
	must(t, restarted.FinishPoolProvision(ctx, restarted.Pool, afterRestart[0], now))
	must(t, restarted.FinishPoolProvision(ctx, restarted.Pool, afterRestart[0], now))
	dashboard, err = restarted.Dashboard(ctx, now)
	must(t, err)
	if len(dashboard.Pools) != 2 || dashboard.Pools[1].PoolConfig != alice.PoolConfig || dashboard.Provisioning.Pending != 0 {
		t.Fatalf("unexpected finished state: %+v", dashboard)
	}

	must(t, restarted.RemovePool(ctx, settingsActor("manual-remove"), alice.ID, now))
	bob := PoolProvision{PoolConfig: domain.PoolConfig{ID: "personal/bob", ProxmoxUser: "bob@pve", Limit: limits}, Roles: alice.Roles}
	jobs, err = restarted.QueuePoolProvisions(ctx, restarted.Pool, []PoolProvision{alice, existing, bob})
	must(t, err)
	if len(jobs) != 1 || jobs[0].ID != bob.ID {
		t.Fatalf("expected only the newly discovered account: %+v", jobs)
	}
}
