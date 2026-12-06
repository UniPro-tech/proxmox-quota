package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/proxmox"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/store"
)

func (w Workers) syncPoolProvisions(ctx context.Context, db store.DB) error {
	started := time.Now()
	passCtx, cancel := context.WithTimeout(ctx, w.CollectTimeout)
	err := w.provisionPools(passCtx, db, started)
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	message := ""
	if err != nil {
		message = err.Error()
		slog.Warn("Proxmox automatic pool registration failed", "reason", message)
	}
	saveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return w.Store.RecordPoolProvisionPass(saveCtx, db, started, message)
}

func (w Workers) provisionPools(ctx context.Context, db store.DB, now time.Time) error {
	p := w.PoolProvisioner
	accounts, discoveryErr := p.Accounts(ctx, w.Proxmox, now)
	if len(accounts) == 0 {
		return discoveryErr
	}
	candidates := make([]store.PoolProvision, 0, len(accounts))
	for _, account := range accounts {
		candidates = append(candidates, store.PoolProvision{
			PoolConfig: domain.PoolConfig{ID: p.PoolID(account), ProxmoxUser: account, Limit: p.Limits},
			Roles:      p.Roles,
		})
	}
	jobs, err := w.Store.QueuePoolProvisions(ctx, db, candidates)
	if err != nil || len(jobs) == 0 {
		return errors.Join(discoveryErr, err)
	}
	eligible := jobs[:0]
	for _, job := range jobs {
		if job.Conflict {
			if err := w.Store.RecordPoolProvisionError(ctx, db, job, time.Now(), "同じ Pool または所有者が登録されています。"); err != nil {
				return err
			}
			continue
		}
		eligible = append(eligible, job)
	}
	if len(eligible) == 0 {
		return discoveryErr
	}
	availableRoles, err := w.Proxmox.AvailableRoles(ctx)
	if err != nil {
		return err
	}
	valid := eligible[:0]
	for _, job := range eligible {
		missing := slices.IndexFunc(job.Roles, func(role string) bool { return !availableRoles[role] })
		if missing >= 0 {
			message := fmt.Sprintf("所有者に付与する Proxmox ロール %s が存在しません。", job.Roles[missing])
			if err := w.Store.RecordPoolProvisionError(ctx, db, job, time.Now(), message); err != nil {
				return err
			}
			continue
		}
		valid = append(valid, job)
	}
	if len(valid) == 0 {
		return discoveryErr
	}
	comments, err := p.Prepare(ctx, w.Proxmox)
	if err != nil {
		return err
	}
	for _, job := range valid {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := p.EnsurePool(ctx, job.ID, job.ProxmoxUser, job.Marker, job.Roles, comments)
		if err == nil {
			if err := w.Store.FinishPoolProvision(ctx, db, job, time.Now()); err != nil {
				return err
			}
			continue
		}
		if saveErr := w.Store.RecordPoolProvisionError(ctx, db, job, time.Now(), err.Error()); saveErr != nil {
			return errors.Join(err, saveErr)
		}
		if !errors.Is(err, proxmox.ErrPoolNameInUse) {
			return err
		}
	}
	return discoveryErr
}
