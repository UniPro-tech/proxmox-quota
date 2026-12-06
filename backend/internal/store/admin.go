package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/jackc/pgx/v5"
)

type Dashboard struct {
	Collection     domain.Collection    `json:"collection"`
	Pools          []domain.Pool        `json:"pools"`
	AvailablePools []string             `json:"availablePools"`
	Settings       domain.Settings      `json:"settings"`
	Provisioning   *PoolProvisionStatus `json:"provisioning,omitempty"`
}

func (s *Store) Dashboard(ctx context.Context, now time.Time) (Dashboard, error) {
	result := Dashboard{}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	result.Collection, err = s.collection(ctx, tx, now)
	if err != nil {
		return result, err
	}
	result.Settings, err = s.settings(ctx, tx)
	if err != nil {
		return result, err
	}
	if s.PoolProvisioning {
		result.Provisioning, err = s.poolProvisionStatus(ctx, tx)
		if err != nil {
			return result, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT o.id FROM quota_observed_pools o
		WHERE NOT EXISTS (SELECT 1 FROM quota_pools p WHERE p.id=o.id)
		AND NOT EXISTS (SELECT 1 FROM quota_pool_provisions j WHERE j.pool_id=o.id AND NOT j.completed)
		ORDER BY o.id`)
	if err != nil {
		return result, err
	}
	result.AvailablePools, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return result, err
	}
	rows, err = tx.Query(ctx, `
		SELECT p.id,p.proxmox_user,p.cpu_limit,p.memory_limit,p.vm_limit,
			p.cpu_used,p.memory_used,p.vms_used,p.collected_at,p.exceeded,o.id IS NOT NULL,
			e.opened_at,e.next_reminder_at,
			CASE WHEN j.status IN ('queued','retry') THEN j.next_attempt_at END,COALESCE(j.status,'')
		FROM quota_pools p
		LEFT JOIN quota_observed_pools o ON o.id=p.id
		LEFT JOIN quota_episodes e ON e.pool_id=p.id AND e.closed_at IS NULL
		LEFT JOIN LATERAL (SELECT status,next_attempt_at FROM quota_deliveries
			WHERE episode_id=e.id ORDER BY id DESC LIMIT 1) j ON true
		ORDER BY p.id`)
	if err != nil {
		return result, err
	}
	result.Pools, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Pool, error) {
		var p domain.Pool
		var usage domain.Resources
		err := row.Scan(&p.ID, &p.ProxmoxUser, &p.Limit.CPU, &p.Limit.MemoryMiB, &p.Limit.VMs,
			&usage.CPU, &usage.MemoryMiB, &usage.VMs, &p.CollectedAt, &p.Exceeded, &p.Present,
			&p.BreachSince, &p.NextReminder, &p.NextAttempt, &p.NotificationStatus)
		if p.CollectedAt != nil {
			p.Usage = &usage
		}
		return p, err
	})
	if err != nil {
		return result, err
	}
	return result, tx.Commit(ctx)
}

func (s *Store) SavePool(ctx context.Context, actor domain.Actor, p domain.PoolConfig, create bool, now time.Time) error {
	if err := p.Validate(); err != nil {
		return err
	}
	err := transaction(ctx, s.Pool, stateLock, func(tx pgx.Tx) error {
		var pending bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM quota_pool_provisions WHERE NOT completed
			AND (pool_id=$1 OR proxmox_user=$2))`, p.ID, p.ProxmoxUser).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return fmt.Errorf("%w。Pool または所有者の自動登録が進行中です", domain.ErrConflict)
		}
		var present bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM quota_observed_pools WHERE id=$1)`, p.ID).Scan(&present); err != nil {
			return err
		}
		c, err := s.collection(ctx, tx, now)
		if err != nil {
			return err
		}
		usable := present && c.Usable(now, s.StaleAfter)
		action := "update_pool"
		if create {
			if !usable {
				return domain.ErrUnknownPool
			}
			action = "register_pool"
			err = insertPool(ctx, tx, p)
		} else {
			var previousOwner string
			err = tx.QueryRow(ctx, `SELECT proxmox_user FROM quota_pools WHERE id=$1`, p.ID).Scan(&previousOwner)
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE quota_pools SET proxmox_user=$2,cpu_limit=$3,memory_limit=$4,vm_limit=$5
				WHERE id=$1`, p.ID, p.ProxmoxUser, p.Limit.CPU, p.Limit.MemoryMiB, p.Limit.VMs)
			if err == nil && previousOwner != p.ProxmoxUser {
				_, err = closeEpisode(ctx, tx, p.ID, now)
			}
		}
		if err != nil {
			return err
		}
		if usable {
			var usage domain.Resources
			if err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(cpu),0)::bigint,COALESCE(SUM(memory_mib),0)::bigint,COUNT(*)
				FROM quota_vms WHERE pool_id=$1`, p.ID).Scan(&usage.CPU, &usage.MemoryMiB, &usage.VMs); err != nil {
				return err
			}
			if err := evaluatePool(ctx, tx, p, usage, *c.LastSuccess, now); err != nil {
				return err
			}
		}
		return audit(ctx, tx, actor, action, p.ID)
	})
	return databaseError(err)
}

func insertPool(ctx context.Context, tx pgx.Tx, p domain.PoolConfig) error {
	_, err := tx.Exec(ctx, `INSERT INTO quota_pools(id,proxmox_user,cpu_limit,memory_limit,vm_limit)
		VALUES ($1,$2,$3,$4,$5)`, p.ID, p.ProxmoxUser, p.Limit.CPU, p.Limit.MemoryMiB, p.Limit.VMs)
	return err
}

func (s *Store) RemovePool(ctx context.Context, actor domain.Actor, poolID string, now time.Time) error {
	err := transaction(ctx, s.Pool, stateLock, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM quota_pools WHERE id=$1`, poolID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		if _, err := closeEpisode(ctx, tx, poolID, now); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "remove_pool", poolID)
	})
	return databaseError(err)
}

func (s *Store) settings(ctx context.Context, db DB) (domain.Settings, error) {
	result := domain.Settings{WebhookConfigured: s.WebhookKey != ""}
	err := db.QueryRow(ctx, `SELECT enabled,reminder_hours,
		CASE WHEN webhook_key=$1 THEN webhook_error ELSE '' END,
		CASE WHEN webhook_key=$1 THEN webhook_pause_until END FROM quota_settings`, s.WebhookKey).
		Scan(&result.Enabled, &result.ReminderHours, &result.WebhookError, &result.WebhookPauseUntil)
	return result, err
}

func (s *Store) SaveSettings(ctx context.Context, actor domain.Actor, enabled bool, hours int) error {
	if hours < 1 || hours > 8760 {
		return errors.New("再通知間隔は 1～8760 時間で入力してください")
	}
	if enabled && s.WebhookKey == "" {
		return domain.ErrWebhookUnavailable
	}
	err := transaction(ctx, s.Pool, stateLock, func(tx pgx.Tx) error {
		if err := updateDiscordSettings(ctx, tx, &enabled, hours); err != nil {
			return err
		}
		return audit(ctx, tx, actor, "update_discord_settings", "discord")
	})
	return databaseError(err)
}

func (s *Store) ApplyDiscordSettings(ctx context.Context, enabled *bool, hours int) error {
	if enabled == nil && hours == 0 {
		return nil
	}
	return transaction(ctx, s.Pool, stateLock, func(tx pgx.Tx) error {
		return updateDiscordSettings(ctx, tx, enabled, hours)
	})
}

func updateDiscordSettings(ctx context.Context, tx pgx.Tx, enabled *bool, hours int) error {
	if _, err := tx.Exec(ctx, `UPDATE quota_settings SET enabled=COALESCE($1,enabled),
		reminder_hours=COALESCE(NULLIF($2,0),reminder_hours)`, enabled, hours); err != nil {
		return err
	}
	if hours == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE quota_episodes SET next_reminder_at=last_terminal_at+make_interval(hours=>$1)
		WHERE closed_at IS NULL AND last_terminal_at IS NOT NULL
		AND next_reminder_at IS DISTINCT FROM last_terminal_at+make_interval(hours=>$1)`, hours)
	return err
}

const PageSize = 50

func (s *Store) ListVMs(ctx context.Context, query, pool string, offset int) ([]domain.VM, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id,uid,name,node,pool_id,status,template,cpu,memory_mib FROM quota_vms
		WHERE ($1='' OR strpos(lower(id::text||' '||name||' '||node||' '||pool_id),lower($1))>0)
			AND ($2='' OR pool_id=$2)
		ORDER BY id LIMIT $4 OFFSET $3`, query, pool, offset, PageSize+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.VM, error) {
		var v domain.VM
		err := row.Scan(&v.ID, &v.UID, &v.Name, &v.Node, &v.PoolID, &v.Status, &v.Template, &v.CPU, &v.MemoryMiB)
		return v, err
	})
}

func (s *Store) ListHistory(ctx context.Context, offset int) ([]domain.History, error) {
	rows, err := s.Pool.Query(ctx, `SELECT a.id, a.delivery_id, a.pool_id,a.proxmox_user,d.kind,a.attempt,
		a.status,a.started_at,a.finished_at,a.retry_at,a.reason,a.message_id,a.collected_at,a.exceeded
		FROM quota_delivery_attempts a JOIN quota_deliveries d ON d.id=a.delivery_id
		ORDER BY a.id DESC LIMIT $2 OFFSET $1`, offset, PageSize+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.History, error) {
		var h domain.History
		err := row.Scan(&h.ID, &h.DeliveryID, &h.PoolID, &h.ProxmoxUser, &h.Kind, &h.Attempt, &h.Status,
			&h.StartedAt, &h.FinishedAt, &h.RetryAt, &h.Reason, &h.MessageID, &h.CollectedAt, &h.Exceeded)
		return h, err
	})
}
