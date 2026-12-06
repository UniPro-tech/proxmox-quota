package portal

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/pve"
)

type Disk struct {
	Slot    string `json:"slot"`
	Volume  string `json:"volume"`
	Storage string `json:"storage"`
	Kind    string `json:"kind"`
	Bytes   int64  `json:"bytes"`
	Movable bool   `json:"movable"`
}

type NIC struct {
	Slot     string `json:"slot"`
	Bridge   string `json:"bridge"`
	Model    string `json:"model"`
	MAC      string `json:"mac"`
	Firewall bool   `json:"firewall"`
}

type CloudInit struct {
	Drive    string `json:"drive"`
	Username string `json:"username"`
	SSHKeys  string `json:"sshKeys"`
	IP       string `json:"ip"`
	Gateway  string `json:"gateway"`
	DNS      string `json:"dns"`
}

type Capabilities struct {
	Clone     bool     `json:"clone"`
	MoveDisk  bool     `json:"moveDisk"`
	Console   bool     `json:"console"`
	Firewall  bool     `json:"firewall"`
	Migration []string `json:"migration"`
}

type Detail struct {
	VM
	SoftwareEmulation bool       `json:"softwareEmulation"`
	Status            pve.Status `json:"status"`
	BIOS              string     `json:"bios"`
	Boot              []string   `json:"boot"`
	Desired           Allocation `json:"desired"`
	Pending           bool       `json:"pending"`
	Disks             []Disk     `json:"disks"`
	NICs              []NIC      `json:"nics"`
	Cloud             CloudInit  `json:"cloud"`
	Firewall          struct {
		Enabled   bool           `json:"enabled"`
		PolicyIn  string         `json:"policyIn"`
		PolicyOut string         `json:"policyOut"`
		Rules     []firewallRule `json:"rules"`
	} `json:"firewall"`
	Capabilities Capabilities `json:"capabilities"`
}

func (s *Server) vmDetail(w http.ResponseWriter, r *http.Request) {
	ctx, a := r.Context(), requestActor(r)
	id, err := pathID(r, "id")
	if err != nil {
		writeProblem(w, err)
		return
	}
	vm, err := s.db.vm(ctx, id, ownerScope(a))
	if err != nil || vm.State == "deleted" {
		if err == nil {
			err = errNotFound
		}
		writeProblem(w, err)
		return
	}
	data := Detail{VM: vm, Boot: []string{}, Disks: []Disk{}, NICs: []NIC{},
		Capabilities: Capabilities{Migration: []string{}}}
	data.Firewall.Rules = []firewallRule{}
	if vm.State == "pending" {
		data.Power = "pending"
		respond(w, data, nil)
		return
	}
	guest, conf, err := s.liveVM(ctx, vm)
	if err != nil {
		if errors.Is(err, errNoGuest) {
			data.Power = "unavailable"
			respond(w, data, nil)
			return
		}
		writeProblem(w, err)
		return
	}
	state, measureErr := s.observe(ctx, vm, guest, conf)
	data.Node, data.Power = guest.Node, guest.Status
	if measureErr == nil && !vm.Busy {
		data.Allocation = state.Allocation
	}
	if status, err := s.pve.Status(ctx, guest.Node, vm.ID); err == nil {
		data.Status, data.Power = status, status.Power()
	}
	data.Desired, _ = compute(conf)
	data.SoftwareEmulation = usesSoftwareEmulation(conf)
	data.BIOS = conf.Text("bios")
	if data.BIOS == "" {
		data.BIOS = "seabios"
	}
	type pendingSetting struct {
		Pending any
		Delete  int
	}
	var configPending []pendingSetting
	if s.pve.Get(ctx, pve.VMPath(guest.Node, vm.ID, "pending"), nil, &configPending) == nil {
		data.Pending = slices.ContainsFunc(configPending, func(item pendingSetting) bool {
			return item.Pending != nil || item.Delete != 0
		})
	}
	if order := property(conf.Text("boot"), "order"); order != "" {
		data.Boot = strings.Split(order, ";")
	}
	for key := range conf {
		value := conf.Text(key)
		switch {
		case isDriveKey(key) && key != "vmstate":
			vol, kind := driveVolume(value), "disk"
			switch {
			case strings.HasPrefix(key, "unused"):
				kind = "unused"
			case cloudDrive(value):
				kind, data.Cloud.Drive = "cloud-init", key
			case property(value, "media") == "cdrom":
				kind = "iso"
			case key == "efidisk0" || key == "tpmstate0":
				kind = "firmware"
			}
			data.Disks = append(data.Disks, Disk{Slot: key, Volume: vol, Storage: volumeStorage(vol), Kind: kind, Bytes: state.Volumes[vol]})
		case nicKey.MatchString(key):
			initial, _, _ := strings.Cut(value, ",")
			model, mac, _ := strings.Cut(initial, "=")
			data.NICs = append(data.NICs, NIC{key, property(value, "bridge"), model, mac, property(value, "firewall") == "1"})
		}
	}
	slices.SortFunc(data.Disks, func(a, b Disk) int { return strings.Compare(a.Slot, b.Slot) })
	slices.SortFunc(data.NICs, func(a, b NIC) int { return strings.Compare(a.Slot, b.Slot) })
	data.Cloud.Username = conf.Text("ciuser")
	data.Cloud.SSHKeys, _ = url.PathUnescape(conf.Text("sshkeys"))
	data.Cloud.DNS = conf.Text("nameserver")
	data.Cloud.IP = property(conf.Text("ipconfig0"), "ip")
	data.Cloud.Gateway = property(conf.Text("ipconfig0"), "gw")

	path := func(parts ...string) string { return pve.VMPath(guest.Node, vm.ID, parts...) }
	var fw pve.Config
	if s.pve.Get(ctx, path("firewall", "options"), nil, &fw) == nil &&
		s.pve.Get(ctx, path("firewall", "rules"), nil, &data.Firewall.Rules) == nil {
		data.Capabilities.Firewall = true
		for index := range data.Firewall.Rules {
			rule := &data.Firewall.Rules[index]
			rule.Editable = rule.Digest != "" && editableFirewallRule(*rule)
		}
		data.Firewall.Enabled = fw.Text("enable") == "1" || fw.Text("enable") == "true"
		data.Firewall.PolicyIn, data.Firewall.PolicyOut = fw.Text("policy_in"), fw.Text("policy_out")
		if data.Firewall.PolicyIn == "" {
			data.Firewall.PolicyIn = "DROP"
		}
		if data.Firewall.PolicyOut == "" {
			data.Firewall.PolicyOut = "ACCEPT"
		}
	}
	catalog, _, err := s.catalog(ctx, a.admin())
	if err == nil {
		data.Capabilities.Console = catalog.node(guest.Node) != nil && (data.Power == "running" || data.Power == "paused") && graphDisplay(conf)
		if measureErr == nil {
			s.movementCapabilities(r, guest, state, catalog, &data)
		}
	}
	respond(w, data, nil)
}

func (s *Server) movementCapabilities(r *http.Request, guest pve.Guest, state observation, c Catalog, data *Detail) {
	ctx := r.Context()
	node := c.node(guest.Node)
	if node == nil {
		return
	}
	caps := &data.Capabilities
	if feat, err := s.pve.Feature(ctx, guest.Node, guest.ID, "copy"); err == nil {
		caps.Clone = bool(feat.Available)
	}
	for i := range data.Disks {
		disk := &data.Disks[i]
		source := movableDiskStorage(state, disk.Slot)
		disk.Movable = source != "" && slices.ContainsFunc(node.Storage, func(storage Storage) bool {
			return storage.ID != source && slices.Contains(storage.Content, "images")
		})
		caps.MoveDisk = caps.MoveDisk || disk.Movable
	}
	if len(c.Nodes) <= 1 {
		return
	}
	m, err := s.migration(ctx, guest.Node, guest.ID)
	if err != nil || len(m.LocalResources) > 0 || len(m.Dependencies) > 0 {
		return
	}
	for _, target := range c.Nodes {
		if target.ID == guest.Node || !slices.Contains(m.AllowedNodes, target.ID) {
			continue
		}
		if requirements, err := nodeMigrationRequirements(target.ID, state); err == nil && requireCatalog(c, requirements) == nil {
			caps.Migration = append(caps.Migration, target.ID)
		}
	}
}

type point struct {
	Time   int64    `json:"time"`
	CPU    *float64 `json:"cpu"`
	Memory *float64 `json:"mem"`
	NetIn  *float64 `json:"netin"`
	NetOut *float64 `json:"netout"`
	Read   *float64 `json:"diskread"`
	Write  *float64 `json:"diskwrite"`
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeProblem(w, err)
		return
	}
	vm, err := s.db.vm(r.Context(), id, ownerScope(requestActor(r)))
	if err != nil || vm.State != "active" {
		if err == nil {
			err = errNotFound
		}
		writeProblem(w, err)
		return
	}
	guest, _, err := s.liveVM(r.Context(), vm)
	if err != nil {
		writeProblem(w, unavailableGuest(err))
		return
	}
	data := []point{}
	err = s.pve.Get(r.Context(), pve.VMPath(guest.Node, id, "rrddata"),
		url.Values{"timeframe": {"hour"}, "cf": {"AVERAGE"}}, &data)
	if err != nil {
		err = errUpstream
	}
	respond(w, data, err)
}
