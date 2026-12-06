package store

import (
	"context"
	"errors"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/jackc/pgx/v5"
)

var ErrStartQuotaUnavailable = errors.New("no current quota observation for this VM")

// StartExcess uses one consistent view of the last successful collection and
// the current pool limits. A stopped QEMU VM already counts toward allocation.
func (s *Store) StartExcess(ctx context.Context, vmID int, now time.Time) ([]domain.Excess, error) {
	var usage, limit domain.Resources
	var observed time.Time
	err := s.Pool.QueryRow(ctx, `
		SELECT p.cpu_used,p.memory_used,p.vms_used,p.cpu_limit,p.memory_limit,p.vm_limit,c.last_success_at
		FROM quota_vms v
		JOIN quota_pools p ON p.id=v.pool_id
		JOIN quota_observed_pools o ON o.id=p.id
		JOIN quota_collection c ON c.singleton
		WHERE v.id=$1 AND NOT v.template AND c.status='ok' AND c.cluster_id<>''
			AND p.collected_at=c.last_success_at`, vmID).
		Scan(&usage.CPU, &usage.MemoryMiB, &usage.VMs, &limit.CPU, &limit.MemoryMiB, &limit.VMs, &observed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrStartQuotaUnavailable
	}
	if err != nil {
		return nil, err
	}
	if observed.After(now) || !now.Before(observed.Add(s.StaleAfter)) {
		return nil, ErrStartQuotaUnavailable
	}
	return domain.Exceeded(usage, limit), nil
}
