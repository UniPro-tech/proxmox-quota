package portal

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/pve"
)

var (
	resourceID  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	driveKey    = regexp.MustCompile(`^(?:(?:scsi|sata|ide|virtio)[0-9]{1,2}|efidisk0|tpmstate0|vmstate)$`)
	cloudVolume = regexp.MustCompile(`[:/](?:vm-[0-9]+-)?cloudinit(?:\.(?:raw|qcow|qcow2|qed|vmdk|cloop))?$`)
	nicKey      = regexp.MustCompile(`^net(?:[0-9]|[12][0-9]|3[01])$`)
	hostOption  = regexp.MustCompile(`^(?:args|hookscript|cicustom|ivshmem|rng0|(?:hostpci|usb|parallel|virtiofs)[0-9]+)$`)
)

func (s *Server) inventory(ctx context.Context) (Catalog, error) {
	var result Catalog
	var version struct{ Version string }
	var nodes []struct{ Node, Status string }
	if err := s.pve.Get(ctx, "/version", nil, &version); err != nil {
		return result, errUpstream
	}
	if err := s.pve.Get(ctx, "/nodes", nil, &nodes); err != nil {
		return result, errUpstream
	}
	guests, err := s.pve.Guests(ctx)
	if err != nil {
		return result, errUpstream
	}
	result = Catalog{Version: version.Version, Nodes: []Node{}}
	for _, host := range nodes {
		if host.Status != "online" || !resourceID.MatchString(host.Node) {
			continue
		}
		node := Node{ID: host.Node, Storage: []Storage{}, Networks: []string{}, ISOs: []string{}, Templates: []Template{}}
		var stores []pve.Storage
		if err := s.pve.Get(ctx, pve.Path("nodes", host.Node, "storage"), url.Values{"enabled": {"1"}}, &stores); err != nil {
			return result, errUpstream
		}
		for _, st := range stores {
			if !bool(st.Active) || !resourceID.MatchString(st.ID) {
				continue
			}
			var content []string
			for _, kind := range []string{"images", "iso"} {
				if st.Supports(kind) {
					content = append(content, kind)
				}
			}
			if len(content) == 0 {
				continue
			}
			node.Storage = append(node.Storage, Storage{ID: st.ID, Type: st.Type, Content: content, Shared: bool(st.Shared)})
			if !st.Supports("iso") {
				continue
			}
			vols, err := s.pve.Volumes(ctx, host.Node, st.ID, "iso", 0)
			if err != nil {
				continue
			}
			for _, vol := range vols {
				if volumeStorage(vol.ID) == st.ID && strings.HasPrefix(vol.ID, st.ID+":iso/") {
					node.ISOs = append(node.ISOs, vol.ID)
				}
			}
		}
		var networks []struct{ Iface string }
		if err := s.pve.Get(ctx, pve.Path("nodes", host.Node, "network"), url.Values{"type": {"any_bridge"}}, &networks); err == nil {
			for _, net := range networks {
				if resourceID.MatchString(net.Iface) {
					node.Networks = append(node.Networks, net.Iface)
				}
			}
		}
		for _, guest := range guests {
			if guest.Node == host.Node && guest.Type == "qemu" && guest.Template {
				node.Templates = append(node.Templates, Template{ID: guest.ID, Name: guest.Name})
			}
		}
		slices.Sort(node.Networks)
		slices.Sort(node.ISOs)
		slices.SortFunc(node.Storage, func(a, b Storage) int { return strings.Compare(a.ID, b.ID) })
		slices.SortFunc(node.Templates, func(a, b Template) int { return cmpInt(a.ID, b.ID) })
		result.Nodes = append(result.Nodes, node)
	}
	slices.SortFunc(result.Nodes, func(a, b Node) int { return strings.Compare(a.ID, b.ID) })
	return result, nil
}

func cmpInt(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func (c Catalog) node(name string) *Node {
	for i := range c.Nodes {
		if c.Nodes[i].ID == name {
			return &c.Nodes[i]
		}
	}
	return nil
}

func (c Catalog) permits(r Resource, content string) bool {
	node := c.node(r.Node)
	if node == nil {
		return false
	}
	switch r.Kind {
	case "node":
		return node.ID == r.ID
	case "storage":
		for _, st := range node.Storage {
			if st.ID == r.ID && (content == "" || slices.Contains(st.Content, content)) {
				return true
			}
		}
	case "network":
		return slices.Contains(node.Networks, r.ID)
	case "iso":
		return slices.Contains(node.ISOs, r.ID)
	case "template":
		return slices.ContainsFunc(node.Templates, func(t Template) bool { return strconv.FormatInt(t.ID, 10) == r.ID })
	}
	return false
}

func (c Catalog) filter(policy Policy) Catalog {
	out := Catalog{Version: c.Version, Nodes: []Node{}}
	published := make(map[Resource]bool, len(policy.Entries))
	for _, entry := range policy.Entries {
		published[entry] = true
	}
	for _, node := range c.Nodes {
		if !published[Resource{"node", node.ID, node.ID}] {
			continue
		}
		node.Storage = slices.DeleteFunc(slices.Clone(node.Storage), func(st Storage) bool {
			return !published[Resource{"storage", node.ID, st.ID}]
		})
		node.Networks = slices.DeleteFunc(slices.Clone(node.Networks), func(id string) bool {
			return !published[Resource{"network", node.ID, id}]
		})
		node.ISOs = slices.DeleteFunc(slices.Clone(node.ISOs), func(id string) bool {
			return !published[Resource{"iso", node.ID, id}]
		})
		node.Templates = slices.DeleteFunc(slices.Clone(node.Templates), func(t Template) bool {
			return !published[Resource{"template", node.ID, strconv.FormatInt(t.ID, 10)}]
		})
		out.Nodes = append(out.Nodes, node)
	}
	return out
}

func (s *Server) catalog(ctx context.Context, unrestricted bool) (Catalog, int64, error) {
	policy, err := s.db.policy(ctx)
	if err != nil {
		return Catalog{}, 0, err
	}
	catalog, err := s.inventory(ctx)
	if unrestricted {
		return catalog, 0, err
	}
	return catalog.filter(policy), policy.Revision, err
}

func (s *Server) nodeLacksKVM(ctx context.Context, node string) bool {
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var status struct {
		CPUInfo pve.Config `json:"cpuinfo"`
	}
	if err := s.pve.Get(check, pve.Path("nodes", node, "status"), nil, &status); err != nil {
		// A VM-scoped token may lack Sys.Audit on the node.
		return false
	}
	switch string(status.CPUInfo["hvm"]) {
	case `""`, "0", `"0"`, "false":
		return true
	default:
		return false
	}
}

func usesSoftwareEmulation(config pve.Config) bool {
	return config.Text("kvm") == "0" || config.Text("kvm") == "false"
}

func (s *Server) allocateVMID(ctx context.Context) (int64, error) {
	guests, err := s.pve.Guests(ctx)
	if err != nil {
		return 0, errUpstream
	}
	for range 100 {
		id, err := s.db.nextVMID(ctx)
		if err != nil {
			return 0, err
		}
		if !slices.ContainsFunc(guests, func(g pve.Guest) bool { return g.ID == id }) {
			return id, nil
		}
	}
	return 0, bad("VMID を割り当てられませんでした")
}

func guestNode(guests []pve.Guest, id int64, template bool) (pve.Guest, error) {
	for _, guest := range guests {
		if guest.ID == id && guest.Type == "qemu" && bool(guest.Template) == template && resourceID.MatchString(guest.Node) {
			return guest, nil
		}
	}
	return pve.Guest{}, errNoGuest
}

// Proxmox serializes a VM note as comment lines and appends a newline
// when it loads the configuration. Match the whole note after that suffix.
func ownsConfig(config pve.Config, marker string) bool {
	return marker != "" && strings.TrimRight(config.Text("description"), "\r\n") == marker
}

func (s *Server) liveVM(ctx context.Context, vm VM) (pve.Guest, pve.Config, error) {
	guests, err := s.pve.Guests(ctx)
	if err != nil {
		return pve.Guest{}, nil, errUpstream
	}
	guest, err := guestNode(guests, vm.ID, false)
	if err != nil {
		return guest, nil, err
	}
	config, err := s.pve.Config(ctx, guest.Node, vm.ID, false)
	if err != nil {
		return guest, nil, errUpstream
	}
	if !ownsConfig(config, vm.Marker) || config.Text("digest") == "" {
		return guest, nil, errNoGuest
	}
	return guest, config, nil
}

func (s *Server) observe(ctx context.Context, vm VM, guest pve.Guest, effective pve.Config) (observation, error) {
	current, err := s.pve.Config(ctx, guest.Node, guest.ID, true)
	if err != nil {
		return observation{}, errUpstream
	}
	if !ownsConfig(current, vm.Marker) ||
		current.Text("digest") != effective.Text("digest") {
		return observation{}, errChanged
	}
	result, err := s.measure(ctx, guest.Node, vm.ID, true, effective, current)
	result.Current, result.Effective = current, effective
	return result, err
}

func (s *Server) measureOwned(ctx context.Context, vms []VM) (map[int64]observation, error) {
	states := make(map[int64]observation, len(vms))
	if len(vms) == 0 {
		return states, nil
	}
	guests, err := s.pve.Guests(ctx)
	if err != nil {
		return nil, errUpstream
	}
	for _, vm := range vms {
		guest, err := guestNode(guests, vm.ID, false)
		if errors.Is(err, errNoGuest) {
			continue
		}
		if err != nil {
			return nil, errUpstream
		}
		effective, err := s.pve.Config(ctx, guest.Node, vm.ID, false)
		if err != nil {
			return nil, errUpstream
		}
		if !ownsConfig(effective, vm.Marker) {
			continue
		}
		state, err := s.observe(ctx, vm, guest, effective)
		if err != nil {
			return nil, unmeasurableVM(vm.ID)
		}
		states[vm.ID] = state
	}
	return states, nil
}

func unmeasurableVM(id int64) error {
	return &problem{409, "vm_unmeasurable", fmt.Sprintf("VM %d の割り当てを確認できません。管理者に確認してください", id)}
}

func property(value, key string) string {
	for _, field := range strings.Split(value, ",") {
		k, v, equal := strings.Cut(field, "=")
		if equal && k == key {
			return v
		}
	}
	return ""
}

func driveVolume(value string) string {
	first, _, _ := strings.Cut(value, ",")
	return strings.TrimPrefix(first, "file=")
}

func volumeStorage(value string) string {
	id, volume, ok := strings.Cut(value, ":")
	if !ok || !resourceID.MatchString(id) || volume == "" || strings.HasPrefix(volume, "/") ||
		strings.ContainsAny(volume, "\\,\r\n\t") {
		return ""
	}
	for _, part := range strings.Split(volume, "/") {
		if part == "" || part == "." || part == ".." {
			return ""
		}
	}
	return id
}

func cloudDrive(value string) bool {
	return cloudVolume.MatchString(driveVolume(value))
}

func isDriveKey(key string) bool {
	if slot, ok := strings.CutPrefix(key, "unused"); ok {
		n, err := strconv.Atoi(slot)
		return err == nil && n >= 0 && n <= 255 && strconv.Itoa(n) == slot
	}
	return driveKey.MatchString(key)
}

func sizeBytes(size string) int64 {
	if size == "" {
		return 0
	}
	unit := float64(1)
	switch size[len(size)-1] {
	case 'K':
		unit = 1 << 10
	case 'M':
		unit = 1 << 20
	case 'G':
		unit = 1 << 30
	case 'T':
		unit = 1 << 40
	}
	if unit != 1 {
		size = size[:len(size)-1]
	}
	n, err := strconv.ParseFloat(size, 64)
	// Bound arithmetic and reject missing, NaN and infinite values.
	if err != nil || !(n > 0 && n*unit < 1<<50) {
		return 0
	}
	return int64(n * unit)
}

func diskCapacity(volumes map[string]int64) int64 {
	var result int64
	for _, size := range volumes {
		result += size
	}
	return result
}

func compute(config pve.Config) (Allocation, error) {
	cores, coreErr := config.Number("cores", 1)
	sockets, socketErr := config.Number("sockets", 1)
	memory := int64(512)
	var memoryErr error
	if value := config.Text("memory"); value != "" {
		memory, memoryErr = strconv.ParseInt(strings.TrimPrefix(value, "current="), 10, 64)
	}
	if coreErr != nil || socketErr != nil || memoryErr != nil ||
		cores > 1024 || sockets > 1024 || memory < 1 || memory > 1<<32 {
		return Allocation{}, bad("VM の vCPU またはメモリの構成を確認できません")
	}
	return Allocation{VMs: 1, VCPU: cores * sockets, MemoryMiB: memory}, nil
}

// measure counts active and pending settings and every referenced virtual disk,
// including unused disks. Live volumes are checked through their storage plugin.
func (s *Server) measure(ctx context.Context, node string, vmID int64, live bool, configs ...pve.Config) (observation, error) {
	out := observation{Node: node, Volumes: map[string]int64{}}
	loaded := map[string]map[string]pve.Volume{}
	for _, config := range configs {
		amount, err := compute(config)
		if err != nil {
			return out, err
		}
		out.Allocation.VMs = 1
		out.Allocation.VCPU = max(out.Allocation.VCPU, amount.VCPU)
		out.Allocation.MemoryMiB = max(out.Allocation.MemoryMiB, amount.MemoryMiB)
		for key := range config {
			if !isDriveKey(key) {
				continue
			}
			value := config.Text(key)
			volume := driveVolume(value)
			if volume == "" || volume == "none" || (property(value, "media") == "cdrom" && !cloudDrive(value)) {
				continue
			}
			storage := volumeStorage(volume)
			if storage == "" {
				return out, bad("ホスト上のパスを参照する仮想ディスクは操作できません")
			}
			configSize := sizeBytes(property(value, "size"))
			if live {
				if loaded[storage] == nil {
					items, err := s.pve.Volumes(ctx, node, storage, "images", vmID)
					if err != nil {
						slog.Debug("Proxmox volume inventory", "vm", vmID, "error", err)
						return out, errUpstream
					}
					loaded[storage] = map[string]pve.Volume{}
					for _, item := range items {
						if item.VMID == vmID && volumeStorage(item.ID) == storage {
							loaded[storage][item.ID] = item
						}
					}
				}
				item, ok := loaded[storage][volume]
				if !ok {
					return out, bad("仮想ディスクの所有権を確認できません")
				}
				volumeSize := item.Size
				if volumeSize <= 0 {
					volumeSize = item.Approx
				}
				if volumeSize > 0 && volumeSize < 1<<50 {
					configSize = max(configSize, volumeSize)
				}
			}
			if configSize <= 0 {
				return out, bad("仮想ディスクの容量を確認できません")
			}
			out.Volumes[volume] = max(out.Volumes[volume], configSize)
		}
	}
	out.Allocation.DiskBytes = diskCapacity(out.Volumes)
	return out, nil
}

func safeConfig(config pve.Config) error {
	return safeConfigExceptNIC(config, "")
}

func safeConfigExceptNIC(config pve.Config, unchangedBridgeSlot string) error {
	for key := range config {
		value := config.Text(key)
		switch {
		case hostOption.MatchString(key):
			return bad("ホスト機器やスクリプトを参照する VM 構成は操作できません")
		case strings.HasPrefix(key, "serial") && value != "socket" && value != "none":
			return bad("ホストのシリアル機器を参照する VM 構成は操作できません")
		case isDriveKey(key):
			vol := driveVolume(value)
			if vol != "" && vol != "none" && volumeStorage(vol) == "" {
				return bad("ホスト上のパスを参照するドライブは操作できません")
			}
		case nicKey.MatchString(key):
			if property(value, "bridge") == "" || key != unchangedBridgeSlot && (property(value, "trunks") != "" || property(value, "tag") != "") {
				return bad("許可されたネットワークを確認できません")
			}
		}
	}
	return nil
}

func configRequirements(node string, config pve.Config, dataStorage string) []requirement {
	var requirements []requirement
	for key := range config {
		value := config.Text(key)
		switch {
		case nicKey.MatchString(key):
			requirements = append(requirements, requirement{Resource{"network", node, property(value, "bridge")}, ""})
		case isDriveKey(key):
			volume := driveVolume(value)
			if volume == "" || volume == "none" {
				continue
			}
			if property(value, "media") == "cdrom" && !cloudDrive(value) {
				requirements = append(requirements, requirement{Resource{"iso", node, volume}, ""})
				continue
			}
			storeID := dataStorage
			if storeID == "" {
				storeID = volumeStorage(volume)
			}
			requirements = append(requirements, requirement{Resource{"storage", node, storeID}, "images"})
		}
	}
	return requirements
}

func requireCatalog(catalog Catalog, reqs []requirement) error {
	for _, r := range reqs {
		if !catalog.permits(r.Resource, r.Content) {
			return &problem{403, "resource_forbidden", fmt.Sprintf("許可されていないか、利用できないリソースです (%s)", r.Resource.Kind)}
		}
	}
	return nil
}

func unavailableGuest(err error) error {
	if errors.Is(err, errNoGuest) {
		return errNotFound
	}
	return err
}
