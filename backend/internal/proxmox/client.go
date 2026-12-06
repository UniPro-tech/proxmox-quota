package proxmox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

// Client calls the Proxmox VE 9.3.1 API with an API token.
type Client struct {
	BaseURL  string
	Token    string
	HTTP     *http.Client
	Parallel int
}

var ErrNotConfigured = errors.New("Proxmox API connection is not configured")

type Bool bool

func (b *Bool) UnmarshalJSON(raw []byte) error {
	switch string(raw) {
	case "true", "1":
		*b = true
	case "false", "0":
		*b = false
	default:
		return fmt.Errorf("invalid Proxmox boolean")
	}
	return nil
}

type nodeInfo struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	Online    Bool   `json:"online"`
	Local     Bool   `json:"local"`
	Quorate   Bool   `json:"quorate"`
	Nodes     int    `json:"nodes"`
	ClusterID string `json:"cluster-id"`
}

type resource struct {
	ID     int    `json:"vmid"`
	Type   string `json:"type"`
	Node   string `json:"node"`
	PoolID string `json:"pool"`
	UID    string `json:"uid"`
	Status string `json:"status"`
}

type placement struct {
	Type   string
	Node   string
	PoolID string
	UID    string
}

type inventory struct {
	Cluster string
	Nodes   map[string]bool
	Pools   []string
	Entries map[int]resource
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.request(ctx, http.MethodGet, path, nil, out)
}

func (c *Client) request(ctx context.Context, method, path string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+"/api2/json"+path, body)
	if err != nil {
		return errors.New("invalid Proxmox request configuration")
	}
	req.Header.Set("Authorization", "PVEAPIToken="+c.Token)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s: Proxmox connection failed (%s)", path, connectionFailure(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: Proxmox HTTP %d", path, resp.StatusCode)
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20+1))
	if err != nil || len(raw) > 32<<20 || json.Unmarshal(raw, &envelope) != nil || len(envelope.Data) == 0 {
		return fmt.Errorf("%s: invalid or incomplete Proxmox response", path)
	}
	isNull := bytes.Equal(envelope.Data, []byte("null"))
	if (out == nil && !isNull) || (out != nil && (isNull || json.Unmarshal(envelope.Data, out) != nil)) {
		return fmt.Errorf("%s: unexpected Proxmox response data", path)
	}
	return nil
}

func connectionFailure(err error) string {
	var request *url.Error
	if errors.As(err, &request) && request.Timeout() {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return "transport error"
}

func (c *Client) permission(ctx context.Context, path string, needed ...string) error {
	var privileges map[string]map[string]Bool
	if err := c.get(ctx, "/access/permissions?path="+url.QueryEscape(path), &privileges); err != nil {
		return err
	}
	for _, name := range needed {
		propagates, permitted := privileges[path][name]
		if !permitted || path == "/" && !bool(propagates) {
			return fmt.Errorf("Proxmox permission %s missing at %s", name, path)
		}
	}
	return nil
}

func (c *Client) inventory(ctx context.Context) (inventory, error) {
	result := inventory{Nodes: make(map[string]bool), Entries: make(map[int]resource)}
	var nodes []nodeInfo
	if err := c.get(ctx, "/cluster/status", &nodes); err != nil {
		return result, err
	}
	expectedNodes := 0
	for _, node := range nodes {
		switch node.Type {
		case "cluster":
			if !bool(node.Quorate) || node.Nodes < 1 || node.Name == "" || result.Cluster != "" {
				return result, errors.New("Proxmox cluster status is incomplete or lacks quorum")
			}
			result.Cluster = node.ClusterID
			if result.Cluster == "" {
				result.Cluster = "name:" + node.Name
			}
			expectedNodes = node.Nodes
		case "node":
			if node.Name == "" || !bool(node.Online) || result.Nodes[node.Name] {
				return result, fmt.Errorf("Proxmox node unavailable or duplicated: %q", node.Name)
			}
			result.Nodes[node.Name] = true
			// With no cluster configured, Proxmox reports its ID on the local node entry.
			if len(nodes) == 1 && bool(node.Local) && node.ClusterID != "" {
				result.Cluster = node.ClusterID
				expectedNodes = 1
			}
		}
	}
	if expectedNodes == 0 || len(result.Nodes) != expectedNodes {
		return result, errors.New("Proxmox did not return every cluster node")
	}

	var pools []struct {
		ID string `json:"poolid"`
	}
	if err := c.get(ctx, "/pools", &pools); err != nil {
		return result, err
	}
	visible := make(map[string]bool)
	for _, pool := range pools {
		if !domain.ValidPoolID(pool.ID) || visible[pool.ID] {
			return result, errors.New("Proxmox returned an invalid or duplicated Pool ID")
		}
		visible[pool.ID] = true
	}
	result.Pools = slices.Sorted(maps.Keys(visible))

	var entries []resource
	if err := c.get(ctx, "/cluster/resources?type=vm", &entries); err != nil {
		return result, err
	}
	for _, vm := range entries {
		if vm.ID < 100 || !result.Nodes[vm.Node] ||
			(vm.Type != "qemu" && vm.Type != "lxc" && vm.Type != "openvz") ||
			(vm.PoolID != "" && !visible[vm.PoolID]) {
			return result, fmt.Errorf("Proxmox inventory is incomplete for VM %d", vm.ID)
		}
		if previous, seen := result.Entries[vm.ID]; seen && previous.placement() != vm.placement() {
			return result, fmt.Errorf("VM %d changed placement during inventory", vm.ID)
		}
		result.Entries[vm.ID] = vm
	}
	return result, nil
}

func (r resource) placement() placement {
	return placement{r.Type, r.Node, r.PoolID, r.UID}
}

type vmConfig struct {
	Digest   string          `json:"digest"`
	Name     string          `json:"name"`
	Cores    *int64          `json:"cores"`
	Sockets  *int64          `json:"sockets"`
	SMP      *int64          `json:"smp"`
	Memory   json.RawMessage `json:"memory"`
	Template Bool            `json:"template"`
}

func (c vmConfig) allocation() (int64, int64, error) {
	cores, sockets := int64(1), int64(1)
	if c.Cores != nil {
		cores = *c.Cores
	}
	switch {
	case c.Sockets != nil:
		sockets = *c.Sockets
	case c.SMP != nil:
		// Proxmox maps the legacy smp field to sockets and drops cores.
		sockets, cores = *c.SMP, 1
	}
	if c.Digest == "" || sockets < 1 || cores < 1 || cores > domain.MaxSafeInteger/sockets {
		return 0, 0, errors.New("invalid applied QEMU CPU configuration")
	}
	memory := int64(512)
	if len(c.Memory) > 0 {
		var value string
		if c.Memory[0] == '"' {
			if err := json.Unmarshal(c.Memory, &value); err != nil {
				return 0, 0, errors.New("invalid applied QEMU memory configuration")
			}
		} else {
			value = string(c.Memory)
		}
		var err error
		memory, err = strconv.ParseInt(strings.TrimPrefix(value, "current="), 10, 64)
		if err != nil || memory < 16 || memory > domain.MaxSafeInteger {
			return 0, 0, errors.New("invalid applied QEMU memory configuration")
		}
	}
	return cores * sockets, memory, nil
}

func (c *Client) vm(ctx context.Context, item resource) (domain.VM, error) {
	var config vmConfig
	path := "/nodes/" + url.PathEscape(item.Node) + "/qemu/" + strconv.Itoa(item.ID) + "/config?current=1"
	if err := c.get(ctx, path, &config); err != nil {
		return domain.VM{}, err
	}
	cpu, memory, err := config.allocation()
	if err != nil {
		return domain.VM{}, fmt.Errorf("VM %d: %w", item.ID, err)
	}
	return domain.VM{
		ID: item.ID, UID: item.UID, Name: config.Name, Node: item.Node, PoolID: item.PoolID,
		Status: item.Status, Template: bool(config.Template), CPU: cpu, MemoryMiB: memory,
	}, nil
}

func (c *Client) Collect(ctx context.Context, cluster string, knownIDs []int, knownPools []string) (domain.Snapshot, error) {
	if c.BaseURL == "" {
		return domain.Snapshot{}, ErrNotConfigured
	}
	if err := c.permission(ctx, "/", "Sys.Audit", "VM.Audit", "Pool.Audit"); err != nil {
		return domain.Snapshot{}, err
	}
	before, err := c.inventory(ctx)
	if err != nil {
		return domain.Snapshot{}, err
	}
	if cluster != "" && before.Cluster != cluster {
		return domain.Snapshot{}, errors.New("the configured Proxmox cluster differs from the stored inventory")
	}
	// Missing rows from ACL-filtered endpoints need a separate permission check.
	for _, pool := range knownPools {
		if !slices.Contains(before.Pools, pool) {
			if err := c.permission(ctx, "/pool/"+pool, "Pool.Audit"); err != nil {
				return domain.Snapshot{}, err
			}
		}
	}
	for _, id := range knownIDs {
		if _, ok := before.Entries[id]; !ok {
			if err := c.permission(ctx, "/vms/"+strconv.Itoa(id), "VM.Audit"); err != nil {
				return domain.Snapshot{}, err
			}
		}
	}
	ids := slices.Sorted(maps.Keys(before.Entries))
	vms := make([]domain.VM, len(ids))
	err = parallel(ctx, len(ids), c.Parallel, func(ctx context.Context, index int) error {
		item := before.Entries[ids[index]]
		if item.Type != "qemu" {
			return nil
		}
		var err error
		vms[index], err = c.vm(ctx, item)
		return err
	})
	if err != nil {
		return domain.Snapshot{}, err
	}
	after, err := c.inventory(ctx)
	if err != nil {
		return domain.Snapshot{}, err
	}
	if before.Cluster != after.Cluster || !maps.Equal(before.Nodes, after.Nodes) ||
		!slices.Equal(before.Pools, after.Pools) || !maps.EqualFunc(before.Entries, after.Entries, func(a, b resource) bool {
		return a.placement() == b.placement()
	}) {
		return domain.Snapshot{}, errors.New("Proxmox inventory changed during collection")
	}
	if err := c.permission(ctx, "/", "Sys.Audit", "VM.Audit", "Pool.Audit"); err != nil {
		return domain.Snapshot{}, err
	}
	vms = slices.DeleteFunc(vms, func(vm domain.VM) bool { return vm.ID == 0 })
	return domain.Snapshot{Cluster: before.Cluster, Pools: before.Pools, VMs: vms}, nil
}

func parallel(ctx context.Context, count, limit int, job func(context.Context, int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan int)
	var workers sync.WaitGroup
	var once sync.Once
	var failure error
	for range min(count, max(1, limit)) {
		workers.Go(func() {
			for index := range jobs {
				if err := job(ctx, index); err != nil {
					once.Do(func() {
						failure = err
						cancel()
					})
					return
				}
			}
		})
	}
dispatch:
	for index := range count {
		select {
		case <-ctx.Done():
			break dispatch
		case jobs <- index:
		}
	}
	close(jobs)
	workers.Wait()
	if failure != nil {
		return failure
	}
	return ctx.Err()
}
