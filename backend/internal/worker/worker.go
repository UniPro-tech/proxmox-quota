package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/discord"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/proxmox"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/store"
)

type Workers struct {
	Store           *store.Store
	Proxmox         *proxmox.Client
	CollectTimeout  time.Duration
	PoolProvisioner *proxmox.PoolProvisioner
	Webhook         *discord.Webhook
}

func (w Workers) Run(ctx context.Context) {
	var running sync.WaitGroup
	running.Go(func() {
		run(ctx, "collection", min(w.Store.CollectInterval, 2*time.Second), w.collect)
	})
	if w.Webhook != nil {
		running.Go(func() { run(ctx, "delivery", 5*time.Second, w.deliver) })
	}
	running.Wait()
}

func run(ctx context.Context, name string, interval time.Duration, step func(context.Context) error) {
	timer := time.NewTicker(interval)
	defer timer.Stop()
	for ctx.Err() == nil {
		if err := step(ctx); err != nil && ctx.Err() == nil {
			slog.Error("worker failed", "worker", name, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func (w Workers) collect(ctx context.Context) error {
	return w.Store.WithLock(ctx, store.CollectionLock, func(db store.DB) error {
		attempt, due, err := w.Store.CollectionDue(ctx, db, time.Now(), w.Proxmox.BaseURL != "")
		if err != nil || !due {
			return err
		}
		previous, err := w.Store.Inventory(ctx, db)
		if err != nil {
			return err
		}
		collectCtx, cancel := context.WithTimeout(ctx, w.CollectTimeout)
		snapshot, err := w.Proxmox.Collect(collectCtx, previous.Cluster, previous.VMIDs, previous.Pools)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		saveCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err != nil {
			status := "error"
			if errors.Is(err, proxmox.ErrNotConfigured) {
				status = "not_configured"
			} else {
				slog.Warn("Proxmox collection failed", "reason", err.Error())
			}
			return w.Store.CollectionFailed(saveCtx, db, attempt, status, err.Error())
		}
		if err := w.Store.ApplySnapshot(saveCtx, db, snapshot, previous, attempt, time.Now()); err != nil {
			// A validation failure should also stop notification dispatch from the older totals.
			failureCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			recordErr := w.Store.CollectionFailed(failureCtx, db, attempt, "error", "スナップショットを保存できませんでした")
			return errors.Join(err, recordErr)
		}
		if w.PoolProvisioner != nil {
			return w.syncPoolProvisions(ctx, db)
		}
		return nil
	})
}

func (w Workers) deliver(ctx context.Context) error {
	return w.Store.WithLock(ctx, store.DeliveryLock, func(db store.DB) error {
		deadline := time.Now().Add(30 * time.Second)
		if err := w.Store.RecoverSending(ctx, db, time.Now()); err != nil {
			return err
		}
		for range 20 {
			if ctx.Err() != nil || time.Now().After(deadline) {
				return ctx.Err()
			}
			claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			delivery, err := w.Store.Claim(claimCtx, db, time.Now())
			cancel()
			if err != nil || delivery == nil {
				return err
			}
			result := w.Webhook.Send(ctx, *delivery)
			saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err = w.Store.Finish(saveCtx, db, *delivery, time.Now(), result)
			cancel()
			if err != nil {
				return err
			}
		}
		return nil
	})
}
