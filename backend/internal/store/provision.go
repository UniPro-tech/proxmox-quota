package store

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/jackc/pgx/v5"
)

type PoolProvision struct {
	domain.PoolConfig
	Roles    []string
	Marker   string
	Conflict bool
}

type ProvisionAttempt struct {
	PoolID      string `json:"poolId"`
	ProxmoxUser string `json:"proxmoxUser"`
	Error       string `json:"error"`
}

type PoolProvisionStatus struct {
	LastAttempt *time.Time         `json:"lastAttempt"`
	Error       string             `json:"error"`
	Pending     int                `json:"pending"`
	Failures    []ProvisionAttempt `json:"failures"`
}

func (s *Store) QueuePoolProvisions(ctx context.Context, db DB, candidates []PoolProvision) ([]PoolProvision, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	users := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		users = append(users, candidate.ProxmoxUser)
	}
	var pending []PoolProvision
	err := transaction(ctx, db, stateLock, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT proxmox_user FROM quota_pool_provisions WHERE proxmox_user=ANY($1)`, users)
		if err != nil {
			return err
		}
		known, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		seen := make(map[string]bool, len(known))
		for _, id := range known {
			seen[id] = true
		}
		for _, p := range candidates {
			if seen[p.ProxmoxUser] {
				continue
			}
			if err := p.PoolConfig.Validate(); err != nil {
				return err
			}
			// The durable marker distinguishes retries from pools created outside this service.
			_, err := tx.Exec(ctx, `INSERT INTO quota_pool_provisions
				(proxmox_user,pool_id,roles,marker,cpu_limit,memory_limit,vm_limit,completed)
				VALUES ($1,$2,$3,$4,$5,$6,$7,EXISTS(SELECT 1 FROM quota_pools WHERE proxmox_user=$1))`,
				p.ProxmoxUser, p.ID, p.Roles, "Proxmox Quota Monitor "+rand.Text(),
				p.Limit.CPU, p.Limit.MemoryMiB, p.Limit.VMs)
			if err != nil {
				return err
			}
			seen[p.ProxmoxUser] = true
		}
		rows, err = tx.Query(ctx, `SELECT j.pool_id,j.proxmox_user,j.roles,j.marker,
			j.cpu_limit,j.memory_limit,j.vm_limit,
			EXISTS(SELECT 1 FROM quota_pools p WHERE p.id=j.pool_id OR p.proxmox_user=j.proxmox_user)
			FROM quota_pool_provisions j WHERE j.proxmox_user=ANY($1) AND NOT j.completed
			ORDER BY j.last_attempt_at NULLS FIRST, j.proxmox_user`, users)
		if err != nil {
			return err
		}
		pending, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PoolProvision, error) {
			var p PoolProvision
			err := row.Scan(&p.ID, &p.ProxmoxUser, &p.Roles, &p.Marker,
				&p.Limit.CPU, &p.Limit.MemoryMiB, &p.Limit.VMs, &p.Conflict)
			return p, err
		})
		return err
	})
	return pending, databaseError(err)
}

func (s *Store) FinishPoolProvision(ctx context.Context, db DB, p PoolProvision, now time.Time) error {
	return databaseError(transaction(ctx, db, stateLock, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE quota_pool_provisions SET completed=true,last_attempt_at=$3,error=''
			WHERE proxmox_user=$1 AND marker=$2 AND NOT completed`, p.ProxmoxUser, p.Marker, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return insertPool(ctx, tx, p.PoolConfig)
	}))
}

func (s *Store) RecordPoolProvisionError(ctx context.Context, db DB, p PoolProvision, now time.Time, message string) error {
	_, err := db.Exec(ctx, `UPDATE quota_pool_provisions SET last_attempt_at=$3,error=$4
		WHERE proxmox_user=$1 AND marker=$2 AND NOT completed`, p.ProxmoxUser, p.Marker, now, message)
	return err
}

func (s *Store) RecordPoolProvisionPass(ctx context.Context, db DB, now time.Time, message string) error {
	_, err := db.Exec(ctx, `UPDATE quota_pool_provision_status SET last_attempt_at=$1,error=$2`, now, message)
	return err
}

func (s *Store) poolProvisionStatus(ctx context.Context, db DB) (*PoolProvisionStatus, error) {
	status := PoolProvisionStatus{}
	if err := db.QueryRow(ctx, `SELECT last_attempt_at,error,
		(SELECT COUNT(*) FROM quota_pool_provisions WHERE NOT completed) FROM quota_pool_provision_status`).
		Scan(&status.LastAttempt, &status.Error, &status.Pending); err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT pool_id,proxmox_user,error FROM quota_pool_provisions
		WHERE NOT completed AND error <> '' ORDER BY last_attempt_at DESC, proxmox_user LIMIT 20`)
	if err != nil {
		return nil, err
	}
	status.Failures, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ProvisionAttempt, error) {
		var p ProvisionAttempt
		err := row.Scan(&p.PoolID, &p.ProxmoxUser, &p.Error)
		return p, err
	})
	return &status, err
}
