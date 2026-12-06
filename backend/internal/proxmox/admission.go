package proxmox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

// CreationPool reads a fresh view for one exact pool. Unlike the monitoring
// snapshot, it counts pending increases and never credits pending decreases.
func (c *Client) CreationPool(ctx context.Context, clusterID, poolID string) (map[int]domain.VM, error) {
	if c.BaseURL == "" {
		return nil, ErrNotConfigured
	}
	if clusterID == "" || !domain.ValidPoolID(poolID) {
		return nil, errors.New("an identified cluster and exact Pool are required")
	}
	checkAccess := func() error { return c.permission(ctx, "/", "Sys.Audit", "VM.Audit", "Pool.Audit") }
	if err := checkAccess(); err != nil {
		return nil, err
	}
	before, err := c.inventory(ctx)
	if err != nil {
		return nil, err
	}
	if before.Cluster != clusterID || !slices.Contains(before.Pools, poolID) {
		return nil, errors.New("configured cluster or target Pool could not be confirmed")
	}
	if err := c.permission(ctx, "/pool/"+poolID, "VM.Audit", "Pool.Audit"); err != nil {
		return nil, err
	}
	poolVMs := func(i inventory) map[int]placement {
		p := make(map[int]placement)
		for id, vm := range i.Entries {
			if vm.Type == "qemu" && vm.PoolID == poolID {
				p[id] = vm.placement()
			}
		}
		return p
	}
	placement := poolVMs(before)
	ids := slices.Sorted(maps.Keys(placement))
	read := func() ([]domain.VM, error) {
		rows := make([]domain.VM, len(ids))
		err := parallel(ctx, len(ids), c.Parallel, func(ctx context.Context, i int) error {
			item := before.Entries[ids[i]]
			if err := c.permission(ctx, "/vms/"+strconv.Itoa(item.ID), "VM.Audit"); err != nil {
				return err
			}
			current, err := c.vm(ctx, item)
			if err != nil {
				return err
			}
			var pending vmConfig
			path := "/nodes/" + url.PathEscape(item.Node) + "/qemu/" + strconv.Itoa(item.ID) + "/config"
			if err := c.get(ctx, path, &pending); err != nil {
				return err
			}
			cpu, memory, err := pending.allocation()
			if err != nil {
				return fmt.Errorf("VM %d: %w", item.ID, err)
			}
			current.CPU, current.MemoryMiB = max(current.CPU, cpu), max(current.MemoryMiB, memory)
			rows[i] = current
			return nil
		})
		return rows, err
	}
	first, err := read()
	if err != nil {
		return nil, err
	}
	second, err := read()
	if err != nil {
		return nil, err
	}
	after, err := c.inventory(ctx)
	if err != nil {
		return nil, err
	}
	if after.Cluster != clusterID || !maps.Equal(before.Nodes, after.Nodes) ||
		!slices.Contains(after.Pools, poolID) || !maps.Equal(placement, poolVMs(after)) ||
		!slices.Equal(first, second) {
		return nil, errors.New("Proxmox Pool changed during quota validation")
	}
	if err := checkAccess(); err != nil {
		return nil, err
	}
	if err := c.permission(ctx, "/pool/"+poolID, "VM.Audit", "Pool.Audit"); err != nil {
		return nil, err
	}
	result := make(map[int]domain.VM, len(second))
	for _, vm := range second {
		result[vm.ID] = vm
	}
	return result, nil
}
