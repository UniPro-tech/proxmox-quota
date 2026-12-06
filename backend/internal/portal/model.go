package portal

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/pve"
)

const (
	mib = 1024 * 1024
	gib = 1024 * mib
)

type problem struct {
	Status int    `json:"-"`
	Code   string `json:"code"`
	Text   string `json:"error"`
}

func (p *problem) Error() string { return p.Text }

func bad(text string) error { return &problem{400, "invalid", text} }

var (
	errLogin     = &problem{401, "login", "UniQUE でログインしてください"}
	errForbidden = &problem{403, "forbidden", "この操作に必要な権限がありません"}
	errNotFound  = &problem{404, "not_found", "対象が見つかりません"}
	errBusy      = &problem{409, "busy", "対象 VM で別の操作が進行中です"}
	errChanged   = &problem{409, "changed", "構成または公開範囲が更新されました。画面を更新してやり直してください"}
	errUpstream  = &problem{502, "proxmox", "Proxmox VE の応答を確認できません"}
	errAuth      = &problem{503, "auth_unavailable", "UniQUE の権限を確認できません"}
)

type Allocation struct {
	VMs       int64 `json:"vms"`
	VCPU      int64 `json:"vcpu"`
	MemoryMiB int64 `json:"memoryMiB"`
	DiskBytes int64 `json:"diskBytes"`
}

func (a Allocation) add(b Allocation) Allocation {
	return Allocation{a.VMs + b.VMs, a.VCPU + b.VCPU, a.MemoryMiB + b.MemoryMiB, a.DiskBytes + b.DiskBytes}
}
func (a Allocation) remaining(b Allocation) Allocation {
	return Allocation{max(0, a.VMs-b.VMs), max(0, a.VCPU-b.VCPU), max(0, a.MemoryMiB-b.MemoryMiB), max(0, a.DiskBytes-b.DiskBytes)}
}
func (a Allocation) permits(used, increase Allocation) error {
	for _, value := range []struct {
		name                string
		limit, used, amount int64
	}{
		{"VM 台数", a.VMs, used.VMs, increase.VMs},
		{"vCPU", a.VCPU, used.VCPU, increase.VCPU},
		{"メモリ", a.MemoryMiB, used.MemoryMiB, increase.MemoryMiB},
		{"仮想ディスク", a.DiskBytes, used.DiskBytes, increase.DiskBytes},
	} {
		if value.amount > 0 && (value.used > value.limit || value.amount > value.limit-value.used) {
			return &problem{http.StatusConflict, "quota", fmt.Sprintf("%s の上限を超えます", value.name)}
		}
	}
	return nil
}

type Quota struct {
	Limit     Allocation `json:"limit"`
	Used      Allocation `json:"used"`
	Reserved  Allocation `json:"reserved"`
	Remaining Allocation `json:"remaining"`
}

type identity struct {
	Issuer    string    `json:"issuer"`
	Subject   string    `json:"subject"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	SessionID string    `json:"sessionId"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type User struct {
	ID       int64     `json:"id"`
	Issuer   string    `json:"issuer"`
	Subject  string    `json:"subject"`
	Name     string    `json:"name"`
	Role     string    `json:"role"`
	LastSeen time.Time `json:"lastSeen"`
	Quota    Quota     `json:"quota"`
}

type actor struct {
	identity
	ID int64
}

func (a actor) admin() bool { return a.Role == "admin" }

type VM struct {
	ID                 int64      `json:"id"`
	OwnerID            int64      `json:"ownerId"`
	Owner              string     `json:"owner"`
	Node               string     `json:"node"`
	Name               string     `json:"name"`
	State              string     `json:"state"`
	Power              string     `json:"power"`
	Allocation         Allocation `json:"allocation"`
	Busy               bool       `json:"busy"`
	Marker             string     `json:"-"`
	Revision           int64      `json:"-"`
	AllocationRevision int64      `json:"-"`
}

type Resource struct {
	Kind string `json:"kind"`
	Node string `json:"node"`
	ID   string `json:"id"`
}

type Policy struct {
	Revision int64      `json:"revision"`
	Entries  []Resource `json:"entries"`
}

type Storage struct {
	ID      string   `json:"id"`
	Type    string   `json:"type"`
	Content []string `json:"content"`
	Shared  bool     `json:"shared"`
}

type Template struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type Node struct {
	KVMUnavailable bool       `json:"kvmUnavailable"`
	ID             string     `json:"id"`
	Storage        []Storage  `json:"storage"`
	Networks       []string   `json:"networks"`
	ISOs           []string   `json:"isos"`
	Templates      []Template `json:"templates"`
}

type Catalog struct {
	Version string `json:"version"`
	Nodes   []Node `json:"nodes"`
}

type Reference struct {
	ID       int64
	Node     string
	Marker   string
	Digest   string
	Template bool
	Revision int64
}

type Operation struct {
	ID        int64     `json:"id"`
	VMID      int64     `json:"vmId,omitempty"`
	OwnerID   int64     `json:"ownerId"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	State     string    `json:"state"`
	Message   string    `json:"message"`
	UPID      string    `json:"upid,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type plan struct {
	Method       string
	Path         string
	Params       url.Values
	Worker       string
	TaskNode     string
	TaskVM       int64
	TargetNode   string
	Source       *Reference
	PolicyRev    int64
	NewVM        bool
	DeleteVM     bool
	Noop         bool `json:",omitempty"`
	Minimum      Allocation
	Reserve      Allocation
	Requirements []requirement
	TaskBaseline *taskBaseline `json:",omitempty"`
}

type taskBaseline struct {
	Since int64
	UPIDs []string
}

type requirement struct {
	Resource Resource
	Content  string
}

type job struct {
	Operation
	Plan    plan
	VM      VM
	Outcome string
}

type observation struct {
	Node       string
	Effective  pve.Config
	Current    pve.Config
	Allocation Allocation
	Volumes    map[string]int64
}

func token() string {
	var data [20]byte
	if _, err := rand.Read(data[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(data[:])
}

var errNoGuest = errors.New("guest missing from cluster inventory")
