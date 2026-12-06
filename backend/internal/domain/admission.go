package domain

import "errors"

// ProjectCreation checks an explicit QEMU request against the pool's measured
// usage and resources committed to requests that are not yet visible.
func ProjectCreation(usage, reserved, request, limit Resources) (Resources, []Excess, error) {
	if request.CPU < 1 || request.MemoryMiB < 16 || request.VMs != 1 {
		return Resources{}, nil, errors.New("invalid QEMU creation resources")
	}
	for _, r := range []Resources{usage, reserved, request, limit} {
		if r.CPU < 0 || r.CPU > MaxSafeInteger || r.MemoryMiB < 0 ||
			r.MemoryMiB > MaxSafeInteger || r.VMs < 0 || r.VMs > MaxSafeInteger {
			return Resources{}, nil, errors.New("invalid quota resources")
		}
	}
	// Each field is at most 2^53-1, so three fields cannot overflow int64.
	projected := Resources{
		CPU:       usage.CPU + reserved.CPU + request.CPU,
		MemoryMiB: usage.MemoryMiB + reserved.MemoryMiB + request.MemoryMiB,
		VMs:       usage.VMs + reserved.VMs + request.VMs,
	}
	return projected, Exceeded(projected, limit), nil
}
