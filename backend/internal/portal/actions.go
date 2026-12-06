package portal

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/pve"
	"golang.org/x/crypto/ssh"
)

type Input struct {
	Action            string   `json:"action"`
	Confirm           bool     `json:"confirm"`
	Name              string   `json:"name"`
	Node              string   `json:"node"`
	SourceNode        string   `json:"sourceNode"`
	TemplateID        int64    `json:"templateId"`
	BackupID          int64    `json:"backupId"` // Retained in request fingerprints from earlier releases.
	Storage           string   `json:"storage"`
	Network           string   `json:"network"`
	ISO               string   `json:"iso"`
	Slot              string   `json:"slot"`
	VCPU              int64    `json:"vcpu"`
	MemoryMiB         int64    `json:"memoryMiB"`
	SoftwareEmulation bool     `json:"softwareEmulation,omitempty"`
	DiskGiB           int64    `json:"diskGiB"`
	Model             string   `json:"model"`
	BIOS              string   `json:"bios"`
	Boot              []string `json:"boot"`
	Snapshot          string   `json:"snapshot"` // Retained in request fingerprints from earlier releases.
	Description       string   `json:"description"`
	Username          string   `json:"username"`
	SSHKeys           string   `json:"sshKeys"`
	IP                string   `json:"ip"`
	Gateway           string   `json:"gateway"`
	DNS               string   `json:"dns"`
	Enabled           bool     `json:"enabled"`
	PolicyIn          string   `json:"policyIn"`
	PolicyOut         string   `json:"policyOut"`
	Direction         string   `json:"direction"`
	RuleAction        string   `json:"ruleAction"`
	Protocol          string   `json:"protocol"`
	Address           string   `json:"address"`
	Port              int      `json:"port"`
	Position          int      `json:"position"`
	Digest            string   `json:"digest,omitempty"`
}

var (
	vmName     = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	ciName     = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	macAddress = regexp.MustCompile(`^(?:[a-fA-F0-9]{2}:){5}[a-fA-F0-9]{2}$`)
	nicField   = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	isoSlot    = regexp.MustCompile(`^(?:ide[0-3]|sata[0-5]|scsi(?:[0-9]|[12][0-9]|30))$`)
)

func nicValue(current, model, bridge string, enabled bool) (string, error) {
	if !resourceID.MatchString(bridge) {
		return "", bad("NIC のネットワークが無効です")
	}
	updated := []string{model, "bridge=" + bridge, "firewall=" + boolParam(enabled)}
	if current == "" {
		return strings.Join(updated, ","), nil
	}
	fields := strings.Split(current, ",")
	originalModel, mac, hasMAC := strings.Cut(fields[0], "=")
	if !nicField.MatchString(originalModel) || hasMAC && !macAddress.MatchString(mac) {
		return "", bad("既存 NIC のモデルまたは MAC アドレスが無効です")
	}
	if hasMAC {
		updated[0] += "=" + mac
	}
	seen := make(map[string]bool)
	for _, field := range fields[1:] {
		key, value, ok := strings.Cut(field, "=")
		if !ok || !nicField.MatchString(key) || value == "" || strings.ContainsAny(value, "=\r\n\x00") || seen[key] {
			return "", bad("既存 NIC の設定形式が無効です")
		}
		seen[key] = true
		if key != "bridge" && key != "firewall" {
			updated = append(updated, field)
		}
	}
	return strings.Join(updated, ","), nil
}

func ownerScope(a actor) int64 {
	if a.admin() {
		return 0
	}
	return a.ID
}

func confirmRequired(action string) bool {
	switch action {
	case "delete", "shutdown", "reboot", "suspend", "stop", "disk-detach", "disk-remove",
		"move-node", "move-disk", "firmware", "firewall-options", "firewall-rule-delete":
		return true
	}
	return false
}

func retiredAction(action string) bool {
	switch action {
	case "snapshot-create", "snapshot-revert", "snapshot-delete", "backup", "restore":
		return true
	default:
		return false
	}
}

func checkSizing(cores, memory int64) error {
	if cores < 1 || cores > 256 || memory < 128 || memory > 4*1024*1024 {
		return bad("vCPU は 1〜256、メモリは 128〜4194304 MiB で指定してください")
	}
	return nil
}

func checkDiskSize(size int64) error {
	if size < 1 || size > 65536 {
		return bad("ディスク容量は 1〜65536 GiB で指定してください")
	}
	return nil
}

func requires(kind, node, id, content string) requirement {
	return requirement{Resource{kind, node, id}, content}
}

func storageFormat(catalog Catalog, node, storage string) string {
	host := catalog.node(node)
	if host == nil {
		return ""
	}
	for _, st := range host.Storage {
		if st.ID == storage && slices.Contains([]string{"dir", "nfs", "cifs", "cephfs", "glusterfs"}, st.Type) {
			return ",format=qcow2"
		}
	}
	return ""
}

func (s *Server) newVM(ctx context.Context, a actor, input Input) (VM, plan, error) {
	var vm VM
	if input.Action != "create" && input.Action != "template" {
		return vm, plan{}, bad("作成方法を指定してください")
	}
	if !vmName.MatchString(input.Name) {
		return vm, plan{}, bad("VM 名には半角英数字とハイフンを使用してください (最大 63 文字)")
	}
	catalog, rev, err := s.catalog(ctx, a.admin())
	if err != nil {
		return vm, plan{}, err
	}
	vm = VM{OwnerID: a.ID, Node: input.Node, Name: input.Name, Marker: "proxmox-webui:" + token()}
	vm.ID, err = s.allocateVMID(ctx)
	if err != nil {
		return vm, plan{}, err
	}
	p := plan{
		Method: http.MethodPost, Path: pve.Path("nodes", vm.Node, "qemu"), NewVM: true,
		TaskVM: vm.ID, TaskNode: vm.Node, TargetNode: vm.Node, PolicyRev: rev,
		Params:       url.Values{"vmid": {strconv.FormatInt(vm.ID, 10)}, "name": {vm.Name}, "description": {vm.Marker}, "pool": {s.pool}},
		Requirements: []requirement{requires("node", vm.Node, vm.Node, ""), requires("storage", vm.Node, input.Storage, "images")},
	}
	if err := requireCatalog(catalog, p.Requirements); err != nil {
		return vm, p, err
	}
	switch input.Action {
	case "create":
		if err := checkSizing(input.VCPU, input.MemoryMiB); err != nil {
			return vm, p, err
		}
		if err := checkDiskSize(input.DiskGiB); err != nil {
			return vm, p, err
		}
		p.Worker = "qmcreate"
		p.Reserve = Allocation{1, input.VCPU, input.MemoryMiB, input.DiskGiB * gib}
		p.Params.Set("cores", strconv.FormatInt(input.VCPU, 10))
		p.Params.Set("sockets", "1")
		p.Params.Set("memory", strconv.FormatInt(input.MemoryMiB, 10))
		p.Params.Set("balloon", "0")
		if input.SoftwareEmulation || s.nodeLacksKVM(ctx, vm.Node) {
			p.Params.Set("kvm", "0")
		}
		p.Params.Set("scsihw", "virtio-scsi-single")
		p.Params.Set("scsi0", fmt.Sprintf("%s:%d%s", input.Storage, input.DiskGiB, storageFormat(catalog, vm.Node, input.Storage)))
		p.Params.Set("ostype", "l26")
		p.Params.Set("boot", "order=ide2;scsi0")
		p.Params.Set("ide2", input.ISO+",media=cdrom")
		p.Requirements = append(p.Requirements, requires("iso", vm.Node, input.ISO, ""))
		if input.Network != "" {
			p.Params.Set("net0", "virtio,bridge="+input.Network+",firewall=1")
			p.Requirements = append(p.Requirements, requires("network", vm.Node, input.Network, ""))
		}
	case "template":
		p.Requirements = append(p.Requirements, requires("template", input.SourceNode, strconv.FormatInt(input.TemplateID, 10), ""))
		if err := requireCatalog(catalog, p.Requirements); err != nil {
			return vm, p, err
		}
		config, err := s.pve.Config(ctx, input.SourceNode, input.TemplateID, true)
		if err != nil || config.Text("digest") == "" {
			return vm, p, errUpstream
		}
		template := VM{ID: input.TemplateID, Node: input.SourceNode}
		ref := Reference{ID: template.ID, Node: template.Node, Template: true, Digest: config.Text("digest")}
		p, err = s.clonePlan(ctx, vm, ref, config, input.Storage, catalog, p)
		if err != nil {
			return vm, p, err
		}
	}
	return vm, p, requireCatalog(catalog, p.Requirements)
}

func (s *Server) clonePlan(ctx context.Context, target VM, source Reference, config pve.Config, storage string,
	catalog Catalog, p plan) (plan, error) {
	config = maps.Clone(config)
	for key := range config {
		if strings.HasPrefix(key, "unused") || key == "vmstate" {
			delete(config, key)
		}
	}
	if err := safeConfig(config); err != nil {
		return p, err
	}
	feature, err := s.pve.Feature(ctx, source.Node, source.ID, "copy")
	if err != nil || !feature.Available {
		return p, bad("この構成はフルクローンに対応していません")
	}
	if target.Node != source.Node {
		if !slices.Contains(feature.Nodes, target.Node) {
			return p, bad("共有ストレージを使用している場合に限り、別ノードへクローンできます")
		}
		host := catalog.node(target.Node)
		if host == nil || !slices.ContainsFunc(host.Storage, func(st Storage) bool { return st.ID == storage && st.Shared }) {
			return p, bad("別ノードへのクローンには共有ストレージを選択してください")
		}
	}
	copied, err := s.measure(ctx, source.Node, source.ID, true, config)
	if err != nil {
		return p, err
	}
	// Proxmox also checks that the target storage is available on the source node.
	p.Requirements = append(p.Requirements, requires("storage", source.Node, storage, "images"))
	p.Requirements = append(p.Requirements, configRequirements(target.Node, config, storage)...)
	p.Source, p.Worker, p.TaskVM, p.TaskNode = &source, "qmclone", source.ID, source.Node
	p.Path = pve.VMPath(source.Node, source.ID, "clone")
	p.Reserve = copied.Allocation
	p.Params.Del("vmid")
	p.Params.Set("newid", strconv.FormatInt(target.ID, 10))
	p.Params.Set("full", "1")
	p.Params.Set("storage", storage)
	if target.Node != source.Node {
		p.Params.Set("target", target.Node)
	}
	return p, nil
}

func (s *Server) existingVM(ctx context.Context, a actor, id int64, input Input) (VM, plan, error) {
	vm, err := s.db.vm(ctx, id, ownerScope(a))
	if err != nil || vm.State == "deleted" {
		if err == nil {
			err = errNotFound
		}
		return vm, plan{}, err
	}
	if vm.Busy || vm.State != "active" {
		return vm, plan{}, errBusy
	}
	guest, config, err := s.liveVM(ctx, vm)
	if err != nil {
		return vm, plan{}, unavailableGuest(err)
	}
	state, err := s.observe(ctx, vm, guest, config)
	if err != nil {
		return vm, plan{}, err
	}
	if config.Text("lock") != "" {
		return vm, plan{}, errBusy
	}
	if input.Action == "delete" || input.Action == "firmware" || input.Action == "move-node" || input.Action == "virtualization" {
		power, err := s.pve.Status(ctx, guest.Node, vm.ID)
		if err != nil {
			return vm, plan{}, errUpstream
		}
		guest.Status = power.Status
	}
	source := Reference{ID: vm.ID, Node: guest.Node, Marker: vm.Marker, Digest: config.Text("digest"), Revision: vm.Revision}
	p := plan{
		Method: http.MethodPost, Params: url.Values{}, Source: &source,
		TaskNode: guest.Node, TaskVM: vm.ID, TargetNode: guest.Node,
	}
	if input.Action == "clone" {
		if !vmName.MatchString(input.Name) {
			return vm, p, bad("クローン名を半角英数字とハイフンで入力してください")
		}
		catalog, rev, err := s.catalog(ctx, a.admin())
		if err != nil {
			return vm, p, err
		}
		target := VM{OwnerID: vm.OwnerID, Node: input.Node, Name: input.Name, Marker: "proxmox-webui:" + token()}
		target.ID, err = s.allocateVMID(ctx)
		if err != nil {
			return vm, p, err
		}
		p.NewVM, p.TargetNode, p.PolicyRev = true, target.Node, rev
		p.Params = url.Values{"pool": {s.pool}, "name": {target.Name}, "description": {target.Marker}}
		p.Requirements = []requirement{requires("node", target.Node, target.Node, ""), requires("storage", target.Node, input.Storage, "images")}
		p, err = s.clonePlan(ctx, target, source, state.Current, input.Storage, catalog, p)
		if err != nil {
			return target, p, err
		}
		return target, p, requireCatalog(catalog, p.Requirements)
	}
	if worker, ok := map[string]string{"start": "qmstart", "stop": "qmstop", "shutdown": "qmshutdown",
		"reboot": "qmreboot", "suspend": "qmpause", "resume": "qmresume"}[input.Action]; ok {
		p.Worker, p.Path = worker, pve.VMPath(guest.Node, id, "status", input.Action)
		switch input.Action {
		case "start", "resume", "reboot":
			if err := safeConfig(config); err != nil {
				return vm, p, err
			}
			if err := safeConfig(state.Current); err != nil {
				return vm, p, err
			}
			p.Requirements = []requirement{requires("node", guest.Node, guest.Node, "")}
			p.Requirements = append(p.Requirements, configRequirements(guest.Node, config, "")...)
			p.Requirements = append(p.Requirements, configRequirements(guest.Node, state.Current, "")...)
		case "shutdown":
			p.Params.Set("forceStop", "0")
		}
	} else {
		switch input.Action {
		case "delete":
			if guest.Status != "stopped" {
				return vm, p, bad("停止してから VM を削除してください")
			}
			p.Method, p.Worker, p.Path, p.DeleteVM = http.MethodDelete, "qmdestroy", pve.VMPath(guest.Node, id), true
		case "move-node", "move-disk":
			if err := s.migrationPlan(ctx, input, guest, state, &p); err != nil {
				return vm, p, err
			}
		case "firewall-options", "firewall-rule-add", "firewall-rule-edit", "firewall-rule-delete":
			if err := s.firewallPlan(ctx, input, guest, &p); err != nil {
				return vm, p, err
			}
		default:
			if err := s.hardwarePlan(ctx, a, input, guest, state, &p); err != nil {
				return vm, p, err
			}
		}
	}
	if len(p.Requirements) > 0 && p.PolicyRev == 0 {
		catalog, rev, err := s.catalog(ctx, a.admin())
		if err != nil {
			return vm, p, err
		}
		p.PolicyRev = rev
		return vm, p, requireCatalog(catalog, p.Requirements)
	}
	return vm, p, nil
}

func nextSlot(config pve.Config, prefix string, count int) string {
	for i := 0; i < count; i++ {
		slot := prefix + strconv.Itoa(i)
		if config.Text(slot) == "" {
			return slot
		}
	}
	return ""
}

func boolParam(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

func (s *Server) hardwarePlan(ctx context.Context, a actor, input Input, guest pve.Guest, state observation, p *plan) error {
	config := state.Effective
	unchangedBridgeSlot := ""
	if input.Action == "nic-set" && input.Network != "" && input.Network == property(config.Text(input.Slot), "bridge") {
		unchangedBridgeSlot = input.Slot
	}
	if err := safeConfigExceptNIC(config, unchangedBridgeSlot); err != nil {
		return err
	}
	node := guest.Node
	path := func(parts ...string) string { return pve.VMPath(node, guest.ID, parts...) }
	p.Path, p.Worker = path("config"), "qmconfig"
	p.Params.Set("digest", config.Text("digest"))
	value := config.Text(input.Slot)
	volume := driveVolume(value)
	size, owned := state.Volumes[volume]
	switch input.Action {
	case "compute":
		if err := checkSizing(input.VCPU, input.MemoryMiB); err != nil {
			return err
		}
		p.Minimum = Allocation{VCPU: input.VCPU, MemoryMiB: input.MemoryMiB}
		p.Reserve = p.Minimum.remaining(state.Allocation)
		// Pending memory and CPU changes are included in the allocated totals.
		p.Params.Set("sockets", "1")
		p.Params.Set("cores", strconv.FormatInt(input.VCPU, 10))
		p.Params.Set("memory", strconv.FormatInt(input.MemoryMiB, 10))
		p.Params.Set("balloon", "0")
		if config.Text("vcpus") != "" {
			p.Params.Set("delete", "vcpus")
		}
	case "virtualization":
		if guest.Status != "stopped" {
			return bad("VM を停止してから実行方式を変更してください")
		}
		if !input.SoftwareEmulation && s.nodeLacksKVM(ctx, node) {
			return bad("このノードでは KVM を利用できません")
		}
		p.Params.Set("kvm", boolParam(!input.SoftwareEmulation))
	case "disk-add":
		if err := checkDiskSize(input.DiskGiB); err != nil {
			return err
		}
		slot := nextSlot(config, "scsi", 31)
		if slot == "" {
			return bad("空いている SCSI スロットがありません")
		}
		catalog, rev, err := s.catalog(ctx, a.admin())
		if err != nil {
			return err
		}
		p.Requirements = []requirement{requires("storage", node, input.Storage, "images")}
		if err := requireCatalog(catalog, p.Requirements); err != nil {
			return err
		}
		p.PolicyRev = rev
		p.Reserve = Allocation{DiskBytes: input.DiskGiB * gib}
		p.Minimum.DiskBytes = state.Allocation.DiskBytes + p.Reserve.DiskBytes
		p.Params.Set(slot, fmt.Sprintf("%s:%d%s", input.Storage, input.DiskGiB, storageFormat(catalog, node, input.Storage)))
	case "disk-grow":
		if volume != driveVolume(state.Current.Text(input.Slot)) {
			return bad("ディスクの構成変更を適用してから拡張してください")
		}
		if !isDriveKey(input.Slot) || !owned || !isoSlot.MatchString(input.Slot) && !strings.HasPrefix(input.Slot, "virtio") ||
			property(value, "media") == "cdrom" || cloudDrive(value) {
			return bad("拡張する仮想ディスクを選択してください")
		}
		if err := checkDiskSize(input.DiskGiB); err != nil || input.DiskGiB*gib <= size {
			return bad("現在より大きいディスク容量 (GiB) を指定してください")
		}
		p.Method, p.Path, p.Worker = http.MethodPut, path("resize"), "resize"
		p.Params.Set("disk", input.Slot)
		p.Params.Set("size", strconv.FormatInt(input.DiskGiB, 10)+"G")
		p.Requirements = []requirement{requires("storage", node, volumeStorage(volume), "images")}
		p.Reserve.DiskBytes = input.DiskGiB*gib - size
		p.Minimum.DiskBytes = state.Allocation.DiskBytes + p.Reserve.DiskBytes
	case "disk-detach", "disk-remove", "disk-attach":
		if !isDriveKey(input.Slot) || !owned || input.Slot == "vmstate" || cloudDrive(value) || property(value, "media") == "cdrom" {
			return bad("対象の仮想ディスクを確認できません")
		}
		unused := strings.HasPrefix(input.Slot, "unused")
		if input.Action == "disk-attach" {
			slot := nextSlot(config, "scsi", 31)
			if !unused || slot == "" {
				return bad("空きスロットと取り外し済みディスクが必要です")
			}
			p.Requirements = []requirement{requires("storage", node, volumeStorage(volume), "images")}
			p.Params.Set(slot, volume)
		} else {
			if unused != (input.Action == "disk-remove") {
				return bad("完全削除の前にディスクを取り外してください")
			}
			p.Params.Set("delete", input.Slot)
		}
	case "nic-set":
		slot := input.Slot
		if slot == "" {
			slot = nextSlot(config, "net", 32)
		} else if value == "" {
			return bad("変更する NIC を選択してください")
		}
		if !nicKey.MatchString(slot) || !slices.Contains([]string{"virtio", "e1000", "e1000e", "rtl8139", "vmxnet3"}, input.Model) {
			return bad("NIC のスロットまたはモデルが無効です")
		}
		updated, err := nicValue(value, input.Model, input.Network, input.Enabled)
		if err != nil {
			return err
		}
		p.Params.Set(slot, updated)
		p.Requirements = []requirement{requires("network", node, input.Network, "")}
	case "nic-remove":
		if !nicKey.MatchString(input.Slot) || value == "" {
			return bad("取り外す NIC を選択してください")
		}
		p.Params.Set("delete", input.Slot)
	case "iso-set":
		slot := input.Slot
		if slot == "" {
			slot = nextSlot(config, "ide", 4)
		}
		if !isoSlot.MatchString(slot) || (value != "" && (cloudDrive(value) || property(value, "media") != "cdrom")) {
			return bad("空いている CD/DVD スロットを選択してください")
		}
		if input.ISO == "" {
			p.Params.Set(slot, "none,media=cdrom")
		} else {
			p.Params.Set(slot, input.ISO+",media=cdrom")
			p.Requirements = []requirement{requires("iso", node, input.ISO, "")}
		}
	case "boot":
		seen := map[string]bool{}
		if len(input.Boot) == 0 || len(input.Boot) > 32 {
			return bad("起動デバイスを順に指定してください")
		}
		for _, slot := range input.Boot {
			if seen[slot] || config.Text(slot) == "" ||
				!(isoSlot.MatchString(slot) || strings.HasPrefix(slot, "virtio") && driveKey.MatchString(slot) || nicKey.MatchString(slot)) ||
				cloudDrive(config.Text(slot)) {
				return bad("起動順に無効なデバイスが含まれています")
			}
			seen[slot] = true
		}
		p.Params.Set("boot", "order="+strings.Join(input.Boot, ";"))
	case "firmware":
		if guest.Status != "stopped" || input.BIOS != "seabios" && input.BIOS != "ovmf" {
			return bad("停止中の VM で BIOS または UEFI を指定してください")
		}
		p.Params.Set("bios", input.BIOS)
		if input.BIOS == "ovmf" && config.Text("efidisk0") == "" {
			p.Params.Set("efidisk0", input.Storage+":0,efitype=4m")
			p.Requirements = []requirement{requires("storage", node, input.Storage, "images")}
			// The Proxmox 4M EFI disk may be rounded up by the storage backend.
			p.Reserve.DiskBytes = 4 * mib
		}
	case "cloud-init":
		if err := cloudInit(config, node, input, p); err != nil {
			return err
		}
	default:
		return bad("未対応の VM 操作です")
	}
	return nil
}

func cloudInit(config pve.Config, node string, input Input, p *plan) error {
	if input.Username != "" && !ciName.MatchString(input.Username) {
		return bad("Cloud-Init のユーザー名が無効です")
	}
	if len(input.SSHKeys) > 8192 {
		return bad("SSH 公開鍵が長すぎます")
	}
	for raw := []byte(strings.TrimSpace(input.SSHKeys)); len(raw) > 0; {
		_, _, opts, rest, err := ssh.ParseAuthorizedKey(raw)
		if err != nil || len(opts) != 0 {
			return bad("OpenSSH 形式の公開鍵を指定してください")
		}
		raw = rest
	}
	existing := false
	for key := range config {
		if isDriveKey(key) && cloudDrive(config.Text(key)) {
			existing = true
		}
	}
	if !existing {
		slot := nextSlot(config, "ide", 4)
		if slot == "" {
			return bad("Cloud-Init 用の空き IDE スロットがありません")
		}
		p.Params.Set(slot, input.Storage+":cloudinit")
		p.Requirements = append(p.Requirements, requires("storage", node, input.Storage, "images"))
		p.Reserve.DiskBytes = 4 * mib
	}
	var deleteKeys []string
	for _, pair := range [][2]string{{"ciuser", input.Username}, {"sshkeys", strings.ReplaceAll(url.QueryEscape(strings.TrimSpace(input.SSHKeys)), "+", "%20")}, {"nameserver", input.DNS}} {
		if pair[1] != "" {
			p.Params.Set(pair[0], pair[1])
		} else if config.Text(pair[0]) != "" {
			deleteKeys = append(deleteKeys, pair[0])
		}
	}
	if input.DNS != "" {
		if _, err := netip.ParseAddr(input.DNS); err != nil {
			return bad("DNS サーバーの IP アドレスが無効です")
		}
	}
	var ipConfig []string
	for _, key := range []string{"ip6", "gw6"} {
		if value := property(config.Text("ipconfig0"), key); value != "" {
			ipConfig = append(ipConfig, key+"="+value)
		}
	}
	if input.IP != "" {
		if config.Text("net0") == "" {
			return bad("IP 設定には net0 が必要です")
		}
		address := input.IP
		if address != "dhcp" {
			network, err := netip.ParsePrefix(address)
			if err != nil || !network.Addr().Is4() {
				return bad("IPv4 アドレスは CIDR 形式で指定してください")
			}
		}
		ipConfig = append(ipConfig, "ip="+address)
		if input.Gateway != "" {
			addr, err := netip.ParseAddr(input.Gateway)
			if err != nil || !addr.Is4() || address == "dhcp" {
				return bad("静的 IPv4 のゲートウェイを指定してください")
			}
			ipConfig = append(ipConfig, "gw="+addr.String())
		}
	}
	if len(ipConfig) > 0 {
		if value := strings.Join(ipConfig, ","); input.IP != "" || value != config.Text("ipconfig0") {
			p.Params.Set("ipconfig0", value)
		}
	} else if config.Text("ipconfig0") != "" {
		deleteKeys = append(deleteKeys, "ipconfig0")
	}
	if len(deleteKeys) > 0 {
		p.Params.Set("delete", strings.Join(deleteKeys, ","))
	}
	p.Noop = existing && len(p.Params) == 1 && p.Params.Has("digest")
	return nil
}

type firewallRule struct {
	Position int      `json:"pos"`
	Type     string   `json:"type"`
	Action   string   `json:"action"`
	Protocol string   `json:"proto"`
	Source   string   `json:"source"`
	Dest     string   `json:"dest"`
	Port     string   `json:"dport"`
	Enabled  pve.Bool `json:"enable"`
	Digest   string   `json:"digest"`
	Editable bool     `json:"editable"`
}

func editableFirewallRule(rule firewallRule) bool {
	if rule.Type == "in" && rule.Dest != "" || rule.Type == "out" && rule.Source != "" {
		return false
	}
	if !slices.Contains([]string{"", "tcp", "udp"}, rule.Protocol) {
		return false
	}
	if rule.Port == "" {
		return true
	}
	port, err := strconv.Atoi(rule.Port)
	return err == nil && port > 0 && port <= 65535 && rule.Protocol != ""
}

func (s *Server) firewallPlan(ctx context.Context, input Input, guest pve.Guest, p *plan) error {
	policyOK := func(value string) bool { return slices.Contains([]string{"ACCEPT", "DROP", "REJECT"}, value) }
	p.Path = pve.VMPath(guest.Node, guest.ID, "firewall", "options")
	if input.Action == "firewall-options" {
		if !policyOK(input.PolicyIn) || !policyOK(input.PolicyOut) {
			return bad("ファイアウォールの既定ポリシーが無効です")
		}
		p.Method = http.MethodPut
		p.Params = url.Values{"enable": {boolParam(input.Enabled)}, "policy_in": {input.PolicyIn}, "policy_out": {input.PolicyOut}}
		return nil
	}
	p.Path = pve.VMPath(guest.Node, guest.ID, "firewall", "rules")
	if input.Action != "firewall-rule-add" {
		var rules []firewallRule
		if err := s.pve.Get(ctx, p.Path, nil, &rules); err != nil {
			return errUpstream
		}
		i := slices.IndexFunc(rules, func(r firewallRule) bool { return r.Position == input.Position })
		if i < 0 || rules[i].Digest == "" {
			return errNotFound
		}
		if input.Digest == "" || input.Digest != rules[i].Digest {
			return &problem{http.StatusConflict, "stale_firewall_rules", "一覧を更新してからやり直してください"}
		}
		p.Path = pve.VMPath(guest.Node, guest.ID, "firewall", "rules", strconv.Itoa(input.Position))
		p.Params.Set("digest", input.Digest)
		if input.Action == "firewall-rule-delete" {
			p.Method = http.MethodDelete
			return nil
		}
		if !editableFirewallRule(rules[i]) {
			return bad("このルールのアドレス、プロトコルまたはポート形式は編集できません")
		}
		p.Method = http.MethodPut
	}
	if input.Direction != "in" && input.Direction != "out" || !policyOK(input.RuleAction) ||
		!slices.Contains([]string{"", "tcp", "udp"}, input.Protocol) || input.Port < 0 || input.Port > 65535 ||
		input.Port > 0 && input.Protocol == "" || len(input.Description) > 120 {
		return bad("ファイアウォールルールが無効です")
	}
	for key, value := range map[string]string{"type": input.Direction, "action": input.RuleAction,
		"enable": boolParam(input.Enabled), "comment": input.Description} {
		p.Params.Set(key, value)
	}
	optional := map[string]string{"proto": input.Protocol, "source": "", "dest": "", "dport": ""}
	if input.Port > 0 {
		optional["dport"] = strconv.Itoa(input.Port)
	}
	if input.Address != "" {
		if _, err := netip.ParsePrefix(input.Address); err != nil {
			if _, ipErr := netip.ParseAddr(input.Address); ipErr != nil {
				return bad("ファイアウォールの IP アドレスまたは CIDR が無効です")
			}
		}
		if input.Direction == "in" {
			optional["source"] = input.Address
		} else {
			optional["dest"] = input.Address
		}
	}
	var deleteKeys []string
	for key, value := range optional {
		if value != "" {
			p.Params.Set(key, value)
		} else if input.Action == "firewall-rule-edit" {
			deleteKeys = append(deleteKeys, key)
		}
	}
	if len(deleteKeys) > 0 {
		p.Params.Set("delete", strings.Join(deleteKeys, ","))
	}
	return nil
}
