package proxmox

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestPersonalAccountsUseTheConfiguredRealm(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responses := map[string]string{
			"/api2/json/access/domains":                             `[{"realm":"unique","type":"openid"}]`,
			"/api2/json/access/permissions?path=%2Faccess%2Fgroups": `{"/access/groups":{"Sys.Audit":1}}`,
			"/api2/json/access/users?enabled=1": `[
				{"userid":"subject1@unique","enable":1},
				{"userid":"name@example.invalid@unique","enable":1},
				{"userid":"comma,user@unique","enable":1},
				{"userid":"disabled@unique","enable":0},
				{"userid":"expired@unique","enable":1,"expire":1},
				{"userid":"monitor@unique","enable":1},
				{"userid":"provision@unique","enable":1},
				{"userid":"excluded@unique","enable":1},
				{"userid":"other@pve","enable":1}]`,
		}
		if payload, ok := responses[r.URL.RequestURI()]; ok && r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":` + payload + `}`))
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	provisioner := PoolProvisioner{Realm: "unique",
		Writer: &Client{Token: "provision@unique!write=fixture"}, Exclude: []string{"excluded@unique"}}
	reader := &Client{BaseURL: server.URL, Token: "monitor@unique!read=fixture", HTTP: server.Client()}
	accounts, err := provisioner.Accounts(t.Context(), reader, time.Now())
	want := []string{"subject1@unique", "name@example.invalid@unique"}
	if err == nil || !slices.Equal(accounts, want) {
		t.Fatalf("got %+v, %v; want %+v and report of the invalid account", accounts, err, want)
	}
}

func TestPoolProvisionRetriesACLWithoutRecreatingPool(t *testing.T) {
	var mu sync.Mutex
	var creations, grants int
	pools := map[string]string{"personal/unrelated": "external pool"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet && r.Header.Get("Authorization") != "PVEAPIToken=writer" {
			t.Error("write did not use the provisioning token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var data any
		switch r.Method + " " + r.URL.Path {
		case "GET /api2/json/access/roles":
			data = []map[string]string{{"roleid": "PVEVMAdmin"}, {"roleid": "PVEPoolUser"}}
		case "GET /api2/json/pools":
			var rows []map[string]string
			for id, comment := range pools {
				rows = append(rows, map[string]string{"poolid": id, "comment": comment})
			}
			data = rows
		case "POST /api2/json/pools":
			id := r.FormValue("poolid")
			if _, exists := pools[id]; exists || id == "" || r.FormValue("comment") == "" {
				t.Errorf("unexpected create for %q", id)
				w.WriteHeader(http.StatusConflict)
				return
			}
			pools[id] = r.FormValue("comment")
			creations++
		case "PUT /api2/json/access/acl":
			grants++
			if r.FormValue("path") != "/pool/personal/owner" || r.FormValue("users") != "owner@pve" ||
				r.FormValue("roles") != "PVEVMAdmin,PVEPoolUser" || r.FormValue("propagate") != "1" {
				t.Errorf("wrong owner ACL: %v", r.Form)
			}
			if grants == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()

	reader := &Client{BaseURL: server.URL, Token: "reader", HTTP: server.Client()}
	provisioner := PoolProvisioner{Writer: &Client{BaseURL: server.URL, Token: "writer", HTTP: server.Client()}, Parent: "personal"}
	roles := []string{"PVEVMAdmin", "PVEPoolUser"}
	available, err := reader.AvailableRoles(t.Context())
	if err != nil || !available["PVEVMAdmin"] || !available["PVEPoolUser"] || available["RemovedRole"] {
		t.Fatalf("unexpected available roles: %v, %v", available, err)
	}
	comments, err := provisioner.Prepare(t.Context(), reader)
	if err != nil {
		t.Fatal(err)
	}
	if err = provisioner.EnsurePool(t.Context(), "personal/owner", "owner@pve", "marker", roles, comments); err == nil {
		t.Fatal("expected ACL failure after creation")
	}
	comments, err = provisioner.Prepare(t.Context(), reader)
	if err != nil {
		t.Fatal(err)
	}
	if err = provisioner.EnsurePool(t.Context(), "personal/owner", "owner@pve", "marker", roles, comments); err != nil {
		t.Fatal(err)
	}
	if err = provisioner.EnsurePool(t.Context(), "personal/unrelated", "owner@pve", "marker", roles, comments); !errors.Is(err, ErrPoolNameInUse) {
		t.Fatalf("existing external pool was taken over: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if creations != 2 || grants != 2 {
		t.Fatalf("got %d creates and %d ACL requests; want one parent, one child, and two ACL attempts", creations, grants)
	}
}
