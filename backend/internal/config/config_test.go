package config

import "testing"

func TestOriginDelimiters(t *testing.T) {
	for _, tc := range []struct {
		origin string
		valid  bool
	}{
		{"https://pve.example.invalid", true},
		{"https://pve.example.invalid/", true},
		{"https://pve.example.invalid?", false},
		{"https://pve.example.invalid/#", false},
		{"https://pve.example.invalid/?#", false},
	} {
		if got := validEndpoint(tc.origin, false, true); got != tc.valid {
			t.Errorf("validEndpoint(%q) = %v, want %v", tc.origin, got, tc.valid)
		}
	}
}
