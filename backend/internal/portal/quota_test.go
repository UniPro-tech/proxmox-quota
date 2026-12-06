package portal

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/pve"
)

func TestLimitBelowExistingAllocationAllowsOtherDimensions(t *testing.T) {
	limit := Allocation{VMs: 2, VCPU: 2, MemoryMiB: 4096, DiskBytes: 10 * gib}
	used := Allocation{VMs: 1, VCPU: 4, MemoryMiB: 1024, DiskBytes: 2 * gib}
	if err := limit.permits(used, Allocation{MemoryMiB: 512}); err != nil {
		t.Fatalf("unrelated increase rejected: %v", err)
	}
	var issue *problem
	if err := limit.permits(used, Allocation{VCPU: 1}); !errors.As(err, &issue) || issue.Code != "quota" {
		t.Fatalf("over-limit increase was not denied: %v", err)
	}
}

func TestMeasureCountsPendingAndDetachedVolumesOnce(t *testing.T) {
	config := func(data string) pve.Config {
		t.Helper()
		result := pve.Config{}
		if err := json.Unmarshal([]byte(data), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	current := config(`{"cores":4,"memory":2048,"scsi0":"local:100/vm-100-disk-0,size=2G","ide2":"iso:iso/linux.iso,media=cdrom"}`)
	pending := config(`{"cores":2,"memory":4096,"unused0":"local:100/vm-100-disk-0,size=3G","scsi1":"local:100/vm-100-disk-1,size=1G"}`)
	out, err := new(Server).measure(context.Background(), "node", 100, false, current, pending)
	want := Allocation{1, 4, 4096, 4 * gib}
	if err != nil || out.Allocation != want {
		t.Fatalf("allocation=%+v want=%+v error=%v", out.Allocation, want, err)
	}
}

func TestUnsafeConfiguration(t *testing.T) {
	for _, key := range []string{"hookscript", "args", "hostpci0", "usb1", "virtiofs0", "cicustom"} {
		if safeConfig(pve.Config{key: json.RawMessage(`"assigned"`)}) == nil {
			t.Errorf("accepted %s", key)
		}
	}
}
