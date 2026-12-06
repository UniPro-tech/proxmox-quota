package portal

import (
	"context"
	"net/url"
	"slices"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/pve"
)

type Migration struct {
	AllowedNodes   []string `json:"allowed_nodes"`
	LocalResources []string `json:"local_resources"`
	Dependencies   []string `json:"dependent-ha-resources"`
}

func (s *Server) migration(ctx context.Context, node string, id int64) (Migration, error) {
	var m Migration
	err := s.pve.Get(ctx, pve.VMPath(node, id, "migrate"), nil, &m)
	return m, err
}

func movableDiskStorage(state observation, slot string) string {
	value := state.Effective.Text(slot)
	volume := driveVolume(value)
	if !isDriveKey(slot) || volume != driveVolume(state.Current.Text(slot)) || state.Volumes[volume] == 0 ||
		slot == "vmstate" || property(value, "media") == "cdrom" || cloudDrive(value) {
		return ""
	}
	return volumeStorage(volume)
}

func nodeMigrationRequirements(target string, state observation) ([]requirement, error) {
	requirements := []requirement{requires("node", target, target, "")}
	for _, config := range []pve.Config{state.Current, state.Effective} {
		if err := safeConfig(config); err != nil {
			return nil, err
		}
		requirements = append(requirements, configRequirements(target, config, "")...)
	}
	return requirements, nil
}

func (s *Server) migrationPlan(ctx context.Context, input Input, guest pve.Guest, state observation, p *plan) error {
	node, id := guest.Node, guest.ID
	vmPath := func(parts ...string) string { return pve.VMPath(node, id, parts...) }
	p.Requirements = []requirement{requires("node", node, node, "")}
	switch input.Action {
	case "move-node":
		if input.Node == node || input.Node == "" {
			return bad("別の移動先ノードを選択してください")
		}
		requirements, err := nodeMigrationRequirements(input.Node, state)
		if err != nil {
			return err
		}
		m, err := s.migration(ctx, node, id)
		if err != nil || len(m.LocalResources) > 0 || len(m.Dependencies) > 0 || !slices.Contains(m.AllowedNodes, input.Node) {
			return bad("現在の構成では指定のノードに移動できません")
		}
		p.Requirements = requirements
		p.TargetNode, p.Path, p.Worker = input.Node, vmPath("migrate"), "qmigrate"
		p.Params.Set("target", input.Node)
		p.Params.Set("online", boolParam(guest.Status == "running"))
		if guest.Status == "running" {
			p.Params.Set("with-local-disks", "1")
		}
	case "move-disk":
		storage := movableDiskStorage(state, input.Slot)
		if storage == "" || storage == input.Storage {
			return bad("移動する仮想ディスクと別のストレージを選択してください")
		}
		p.Requirements = append(p.Requirements, requires("storage", node, input.Storage, "images"))
		p.Path, p.Worker = vmPath("move_disk"), "qmmove"
		p.Params = url.Values{"disk": {input.Slot}, "storage": {input.Storage}, "delete": {"1"}, "digest": {state.Effective.Text("digest")}}
	}
	return nil
}
