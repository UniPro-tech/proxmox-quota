package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/jackc/pgx/v5"
)

type Inventory struct {
	Cluster string
	VMIDs   []int
	Pools   []string
}

type CollectionAttempt struct {
	StartedAt time.Time
	RequestID int64
}

func (s *Store) Inventory(ctx context.Context, db DB) (Inventory, error) {
	var result Inventory
	err := db.QueryRow(ctx, `SELECT cluster_id FROM quota_collection`).Scan(&result.Cluster)
	if err != nil {
		return result, err
	}
	rows, err := db.Query(ctx, `SELECT id FROM quota_vms ORDER BY id`)
	if err != nil {
		return result, err
	}
	result.VMIDs, err = pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return result, err
	}
	rows, err = db.Query(ctx, `SELECT id FROM quota_observed_pools ORDER BY id`)
	if err != nil {
		return result, err
	}
	result.Pools, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return result, err
}

func (s *Store) CollectionFailed(ctx context.Context, db DB, attempt CollectionAttempt, status, reason string) error {
	return transaction(ctx, db, stateLock, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE quota_collection SET last_attempt_at=$1, status=$2, error=$3, missing_ids='{}'`,
			attempt.StartedAt, status, reason); err != nil {
			return err
		}
		return completeCollectionRequest(ctx, tx, attempt.RequestID, status, reason)
	})
}

func (s *Store) ApplySnapshot(ctx context.Context, db DB, snapshot domain.Snapshot, previous Inventory, attempt CollectionAttempt, at time.Time) error {
	totals, err := domain.Aggregate(snapshot.VMs)
	if err != nil {
		return err
	}
	seen := make(map[int]domain.VM, len(snapshot.VMs))
	for _, vm := range snapshot.VMs {
		seen[vm.ID] = vm
	}
	missing := []int{}
	for _, id := range previous.VMIDs {
		if _, ok := seen[id]; !ok {
			missing = append(missing, id)
		}
	}
	slices.Sort(missing)
	return transaction(ctx, db, stateLock, func(tx pgx.Tx) error {
		var priorMissing []int
		if err := tx.QueryRow(ctx, `SELECT missing_ids FROM quota_collection`).Scan(&priorMissing); err != nil {
			return err
		}
		if !domain.MissingIDs(priorMissing, missing) {
			reason := fmt.Sprintf("%d 台の VM が一覧から消えました。次の正常収集で削除を確認します。", len(missing))
			if _, err := tx.Exec(ctx, `UPDATE quota_collection SET last_attempt_at=$1, status='confirming', error=$2, missing_ids=$3`,
				attempt.StartedAt, reason, missing); err != nil {
				return err
			}
			return completeCollectionRequest(ctx, tx, attempt.RequestID, "confirming", reason)
		}
		if err := replaceInventory(ctx, tx, snapshot.Pools, seen); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE quota_collection SET cluster_id=$1, last_attempt_at=$2,
			last_success_at=$3, status='ok', error='', missing_ids='{}'`, snapshot.Cluster, attempt.StartedAt, at); err != nil {
			return err
		}
		if err := evaluateObservedPools(ctx, tx, totals, at); err != nil {
			return err
		}
		return completeCollectionRequest(ctx, tx, attempt.RequestID, "ok", "")
	})
}

func replaceInventory(ctx context.Context, tx pgx.Tx, pools []string, vms map[int]domain.VM) error {
	// Keep the old inventory visible to readers until the transaction commits.
	if _, err := tx.Exec(ctx, `DELETE FROM quota_vms; DELETE FROM quota_observed_pools`); err != nil {
		return err
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"quota_observed_pools"}, []string{"id"}, pgx.CopyFromSlice(len(pools), func(i int) ([]any, error) {
		return []any{pools[i]}, nil
	})); err != nil {
		return err
	}
	rows := make([][]any, 0, len(vms))
	for _, vm := range vms {
		rows = append(rows, []any{vm.ID, vm.UID, vm.Name, vm.Node, vm.PoolID, vm.Status, vm.Template, vm.CPU, vm.MemoryMiB})
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"quota_vms"},
		[]string{"id", "uid", "name", "node", "pool_id", "status", "template", "cpu", "memory_mib"}, pgx.CopyFromRows(rows))
	return err
}

func evaluateObservedPools(ctx context.Context, tx pgx.Tx, totals map[string]domain.Resources, at time.Time) error {
	rows, err := tx.Query(ctx, `SELECT p.id, p.proxmox_user, p.cpu_limit, p.memory_limit, p.vm_limit
		FROM quota_pools p JOIN quota_observed_pools o USING(id) ORDER BY p.id`)
	if err != nil {
		return err
	}
	pools, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.PoolConfig, error) {
		var p domain.PoolConfig
		err := row.Scan(&p.ID, &p.ProxmoxUser, &p.Limit.CPU, &p.Limit.MemoryMiB, &p.Limit.VMs)
		return p, err
	})
	if err != nil {
		return err
	}
	for _, pool := range pools {
		if err := evaluatePool(ctx, tx, pool, totals[pool.ID], at, at); err != nil {
			return err
		}
	}
	return nil
}

func evaluatePool(ctx context.Context, tx pgx.Tx, pool domain.PoolConfig, usage domain.Resources, observed, now time.Time) error {
	exceeded := domain.Exceeded(usage, pool.Limit)
	if _, err := tx.Exec(ctx, `UPDATE quota_pools SET cpu_used=$2, memory_used=$3, vms_used=$4,
		exceeded=$5, collected_at=$6 WHERE id=$1`, pool.ID, usage.CPU, usage.MemoryMiB, usage.VMs, exceeded, observed); err != nil {
		return err
	}
	if len(exceeded) == 0 {
		episode, err := closeEpisode(ctx, tx, pool.ID, now)
		if err != nil || episode == 0 {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO quota_deliveries
			(episode_id,kind,status,next_attempt_at,resolution_owner,resolution_collected_at)
			VALUES ($1,'resolution','queued',$2,$3,$4)`, episode, now, pool.ProxmoxUser, observed)
		return err
	}
	_, err := tx.Exec(ctx, `WITH opened AS (
		INSERT INTO quota_episodes(pool_id, opened_at) VALUES ($1,$2)
		ON CONFLICT (pool_id) WHERE closed_at IS NULL DO NOTHING RETURNING id
	)
	INSERT INTO quota_deliveries(episode_id, kind, status, next_attempt_at)
	SELECT id, 'initial', 'queued', $2 FROM opened`, pool.ID, now)
	return err
}

func closeEpisode(ctx context.Context, tx pgx.Tx, poolID string, now time.Time) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `WITH closed AS (
		UPDATE quota_episodes SET closed_at=$2, next_reminder_at=NULL WHERE pool_id=$1 AND closed_at IS NULL RETURNING id
	), canceled AS (
		UPDATE quota_deliveries SET status='canceled', next_attempt_at=NULL
		WHERE episode_id IN (SELECT id FROM closed) AND kind <> 'resolution' AND status IN ('queued', 'retry')
	)
	SELECT id FROM closed`, poolID, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (s *Store) collection(ctx context.Context, db DB, now time.Time) (domain.Collection, error) {
	c := domain.Collection{IntervalSeconds: int64(s.CollectInterval / time.Second)}
	err := db.QueryRow(ctx, `SELECT status,last_attempt_at,last_success_at,error FROM quota_collection`).
		Scan(&c.Status, &c.LastAttempt, &c.LastSuccess, &c.Error)
	c.Stale = c.LastSuccess != nil && c.IsStale(now, s.StaleAfter)
	return c, err
}

func (s *Store) CollectionDue(ctx context.Context, db DB, now time.Time, configured bool) (CollectionAttempt, bool, error) {
	attempt := CollectionAttempt{StartedAt: now}
	var lastAttempt *time.Time
	var status string
	err := db.QueryRow(ctx, `SELECT status,last_attempt_at,
		COALESCE((SELECT id FROM quota_collection_requests WHERE status='pending'),0) FROM quota_collection`).
		Scan(&status, &lastAttempt, &attempt.RequestID)
	due := attempt.RequestID != 0 || lastAttempt == nil || !now.Before(lastAttempt.Add(s.CollectInterval)) ||
		(configured && status == "not_configured") || (!configured && status != "not_configured")
	return attempt, due, err
}
