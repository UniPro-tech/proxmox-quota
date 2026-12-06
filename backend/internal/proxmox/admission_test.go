package proxmox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCreationPool(t *testing.T) {
	for _, scenario := range []string{"stable", "pool moved", "config changed", "permission lost", "wrong cluster"} {
		t.Run(scenario, func(t *testing.T) {
			var inventories, pending atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("quota read unexpectedly sent %s", r.Method)
				}
				var data string
				switch strings.TrimPrefix(r.URL.Path, "/api2/json") {
				case "/access/permissions":
					path := r.URL.Query().Get("path")
					if path == "/vms/101" && scenario == "permission lost" {
						data = "{}"
					} else {
						data = fmt.Sprintf("{%q:{\"Sys.Audit\":1,\"VM.Audit\":1,\"Pool.Audit\":1}}", path)
					}
				case "/cluster/status":
					data = `[{"type":"node","name":"pve","local":1,"online":1,"cluster-id":"demo"}]`
				case "/pools":
					data = `[{"poolid":"personal/a"},{"poolid":"shared"}]`
				case "/cluster/resources":
					pool := "personal/a"
					if inventories.Add(1) == 2 && scenario == "pool moved" {
						pool = "shared"
					}
					data = fmt.Sprintf(`[
						{"vmid":101,"node":"pve","type":"qemu","pool":%q,"status":"stopped"},
						{"vmid":102,"node":"pve","type":"qemu","pool":"shared"},
						{"vmid":103,"node":"pve","type":"lxc","pool":"personal/a"}
					]`, pool)
				case "/nodes/pve/qemu/101/config":
					if r.URL.Query().Get("current") == "1" {
						data = `{"digest":"d","cores":2,"sockets":2,"memory":"current=2048","template":1}`
					} else {
						memory := 4096
						if pending.Add(1) == 2 && scenario == "config changed" {
							memory *= 2
						}
						data = fmt.Sprintf(`{"digest":"d","cores":2,"memory":"current=%d","template":1}`, memory)
					}
				default:
					t.Errorf("unexpected request %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = fmt.Fprintf(w, `{"data":%s}`, data)
			}))
			defer server.Close()
			client := &Client{BaseURL: server.URL, Token: "fake", HTTP: server.Client(), Parallel: 2}
			cluster := "demo"
			if scenario == "wrong cluster" {
				cluster = "other"
			}
			rows, err := client.CreationPool(context.Background(), cluster, "personal/a")
			if scenario != "stable" {
				if err == nil {
					t.Fatal("expected quota validation to fail closed")
				}
				return
			}
			if err != nil || len(rows) != 1 || rows[101].CPU != 4 ||
				rows[101].MemoryMiB != 4096 || !rows[101].Template || rows[101].Status != "stopped" {
				t.Fatalf("unexpected quota data: %+v, %v", rows, err)
			}
		})
	}
}
