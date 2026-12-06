package proxmox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

func TestVMConfigAllocation(t *testing.T) {
	cases := []struct {
		name        string
		data        string
		cpu, memory int64
	}{
		{"defaults", `{"digest":"fixture"}`, 1, 512},
		{"configured maximum", `{"digest":"fixture","cores":4,"sockets":2,"vcpus":3,"memory":"current=3072","balloon":512}`, 8, 3072},
		{"legacy configuration", `{"digest":"fixture","smp":3,"cores":2,"memory":2048}`, 3, 2048},
		{"invalid config cannot replace old values", `{"digest":"fixture","memory":null}`, 0, 0},
		{"missing digest", `{}`, 0, 0},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var config vmConfig
			if err := json.Unmarshal([]byte(test.data), &config); err != nil {
				t.Fatal(err)
			}
			cpu, memory, err := config.allocation()
			if test.cpu == 0 {
				if err == nil {
					t.Fatal("accepted invalid QEMU configuration")
				}
			} else if err != nil || cpu != test.cpu || memory != test.memory {
				t.Fatalf("got (%d, %d, %v), want (%d, %d)", cpu, memory, err, test.cpu, test.memory)
			}
		})
	}
}

func TestClusterCollection(t *testing.T) {
	for _, scenario := range []string{"stable", "changed node", "timeout response", "offline node", "incomplete visibility"} {
		t.Run(scenario, func(t *testing.T) {
			var lists, qemuRequests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Header.Get("Authorization") != "PVEAPIToken=fixture" {
					t.Error("wrong Proxmox API authentication or method")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				var payload string
				switch strings.TrimPrefix(r.URL.Path, "/api2/json") {
				case "/access/permissions":
					switch r.URL.Query().Get("path") {
					case "/":
						payload = `{"/":{"Pool.Audit":1,"VM.Audit":true,"Sys.Audit":1}}`
					case "/vms/103":
						payload = `{}`
					default:
						t.Error("unexpected permission lookup")
					}
				case "/cluster/status":
					on := "true"
					if scenario == "offline node" {
						on = "false"
					}
					payload = `[{"type":"cluster","name":"fixture","cluster-id":"cluster1","nodes":2,"quorate":1},
						{"type":"node","name":"node1","online":1},{"type":"node","name":"node2","online":` + on + `}]`
				case "/pools":
					payload = `[{"poolid":"personal/a"},{"poolid":"shared"}]`
				case "/cluster/resources":
					if r.URL.Query().Get("type") != "vm" {
						t.Error("expected cluster VM inventory")
					}
					node := "node1"
					if lists.Add(1) == 2 && scenario == "changed node" {
						node = "node2"
					}
					payload = `[
						{"vmid":101,"type":"qemu","node":"` + node + `","pool":"personal/a","status":"stopped","maxcpu":99,"maxmem":1},
						{"vmid":101,"type":"qemu","node":"` + node + `","pool":"personal/a","status":"stopped"},
						{"vmid":102,"type":"qemu","node":"node2","pool":"personal/a","status":"stopped"},
						{"vmid":150,"type":"lxc","node":"node1","pool":"personal/a"}
					]`
				case "/nodes/node1/qemu/101/config", "/nodes/node2/qemu/102/config":
					qemuRequests.Add(1)
					if r.URL.Query().Get("current") != "1" {
						t.Error("QEMU request did not exclude pending values")
						payload = `{"digest":"fixture","cores":99,"memory":10000}`
					} else if strings.Contains(r.URL.Path, "/101/") {
						payload = `{"digest":"fixture","name":"stopped","cores":3,"memory":"1536"}`
					} else if scenario == "timeout response" {
						w.WriteHeader(http.StatusGatewayTimeout)
						return
					} else {
						payload = `{"digest":"fixture","name":"template","sockets":2,"cores":2,"memory":"current=2048","template":1}`
					}
				default:
					t.Errorf("unexpected endpoint: %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = w.Write([]byte(`{"data":` + payload + `}`))
			}))
			defer server.Close()

			known := []int{101, 102}
			if scenario == "incomplete visibility" {
				known = append(known, 103)
			}
			client := Client{BaseURL: server.URL, Token: "fixture", HTTP: server.Client(), Parallel: 2}
			snapshot, err := client.Collect(context.Background(), "cluster1", known, []string{"personal/a"})
			if scenario != "stable" {
				if err == nil {
					t.Fatal("expected incomplete collection to fail")
				}
				return
			}
			if err != nil || len(snapshot.VMs) != 2 || qemuRequests.Load() != 2 {
				t.Fatalf("unexpected collection %+v, requests %d, error %v", snapshot, qemuRequests.Load(), err)
			}
			if !snapshot.VMs[1].Template || snapshot.VMs[0].Status != "stopped" || !slices.Contains(snapshot.Pools, "shared") {
				t.Fatalf("invalid snapshot: %+v", snapshot)
			}
			usage, err := domain.Aggregate(snapshot.VMs)
			want := domain.Resources{CPU: 7, MemoryMiB: 3584, VMs: 2}
			if err != nil || usage["personal/a"] != want {
				t.Fatalf("got %+v, %v; want %+v", usage, err, want)
			}
		})
	}
}

func TestStandaloneCollection(t *testing.T) {
	const standalone = `[{"type":"node","name":"node1","local":1,"online":1,"nodeid":0,"cluster-id":"standalone-id"}]`
	for _, test := range []struct {
		name, status, knownCluster, wantError string
	}{
		{name: "identified local node", status: standalone},
		{
			name:      "missing identity",
			status:    `[{"type":"node","name":"node1","local":1,"online":1}]`,
			wantError: "Proxmox did not return every cluster node",
		},
		{
			name:      "non-local node",
			status:    `[{"type":"node","name":"node1","local":0,"online":1,"cluster-id":"standalone-id"}]`,
			wantError: "Proxmox did not return every cluster node",
		},
		{
			name: "incomplete cluster", status: `[
				{"type":"cluster","name":"fixture","cluster-id":"cluster1","nodes":2,"quorate":1},
				{"type":"node","name":"node1","local":1,"online":1}]`,
			wantError: "Proxmox did not return every cluster node",
		},
		{
			name:         "different node from stored inventory",
			status:       standalone,
			knownCluster: "other-id",
			wantError:    "the configured Proxmox cluster differs from the stored inventory",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload string
				switch strings.TrimPrefix(r.URL.Path, "/api2/json") {
				case "/access/permissions":
					payload = `{"/":{"Pool.Audit":1,"VM.Audit":1,"Sys.Audit":1}}`
				case "/cluster/status":
					payload = test.status
				case "/pools":
					payload = `[{"poolid":"personal/a"}]`
				case "/cluster/resources":
					payload = `[{"vmid":101,"type":"qemu","node":"node1","pool":"personal/a"}]`
				case "/nodes/node1/qemu/101/config":
					payload = `{"digest":"fixture","cores":2,"memory":1024}`
				default:
					t.Errorf("unexpected endpoint: %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = w.Write([]byte(`{"data":` + payload + `}`))
			}))
			defer server.Close()

			client := Client{BaseURL: server.URL, Token: "fixture", HTTP: server.Client(), Parallel: 2}
			snapshot, err := client.Collect(context.Background(), test.knownCluster, nil, nil)
			if test.wantError != "" {
				if err == nil || err.Error() != test.wantError {
					t.Fatalf("got %v, want %q", err, test.wantError)
				}
				return
			}
			if err != nil || snapshot.Cluster != "standalone-id" || len(snapshot.VMs) != 1 ||
				snapshot.VMs[0].PoolID != "personal/a" || snapshot.VMs[0].CPU != 2 || snapshot.VMs[0].MemoryMiB != 1024 {
				t.Fatalf("unexpected collection %+v, error %v", snapshot, err)
			}
		})
	}
}
