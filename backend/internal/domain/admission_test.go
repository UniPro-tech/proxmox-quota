package domain

import (
	"reflect"
	"testing"
)

func TestProjectCreation(t *testing.T) {
	usage := Resources{CPU: 4, MemoryMiB: 4096, VMs: 2}
	reserved := Resources{CPU: 2, MemoryMiB: 1024, VMs: 1}
	request := Resources{CPU: 2, MemoryMiB: 1024, VMs: 1}
	want := Resources{CPU: 8, MemoryMiB: 6144, VMs: 4}
	for _, tc := range []struct {
		name   string
		limit  Resources
		excess []Excess
	}{
		{"exactly at limit", want, []Excess{}},
		{"CPU", Resources{7, 6144, 4}, []Excess{{"cpu", 8, 7}}},
		{"memory", Resources{8, 6143, 4}, []Excess{{"memoryMiB", 6144, 6143}}},
		{"VM count", Resources{8, 6144, 3}, []Excess{{"vms", 4, 3}}},
		{"zero means no allocation", Resources{}, []Excess{{"cpu", 8, 0}, {"memoryMiB", 6144, 0}, {"vms", 4, 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			projected, excess, err := ProjectCreation(usage, reserved, request, tc.limit)
			if err != nil || projected != want || !reflect.DeepEqual(excess, tc.excess) {
				t.Fatalf("got %+v, %+v, %v", projected, excess, err)
			}
		})
	}
}

func TestProjectCreationRejectsInvalidResources(t *testing.T) {
	valid := Resources{CPU: 1, MemoryMiB: 512, VMs: 1}
	for _, args := range [][4]Resources{
		{{CPU: -1}, {}, valid, valid},
		{{}, {MemoryMiB: -1}, valid, valid},
		{{}, {}, {CPU: 1, MemoryMiB: 512}, valid},
		{{}, {}, {CPU: 1, MemoryMiB: 15, VMs: 1}, valid},
		{{}, {}, valid, {CPU: MaxSafeInteger + 1}},
	} {
		if _, _, err := ProjectCreation(args[0], args[1], args[2], args[3]); err == nil {
			t.Fatalf("accepted invalid resource set %+v", args)
		}
	}
}
