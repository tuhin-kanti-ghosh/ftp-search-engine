package discovery

import (
	"context"
	"testing"
)

// TestExpandCIDRRefusesHugePrefixes covers the guard that keeps the scanner
// from walking the whole internet by accident.
func TestExpandCIDRRefusesHugePrefixes(t *testing.T) {
	for _, cidr := range []string{"0.0.0.0/8", "10.0.0.0/4", "192.168.0.0/15"} {
		if _, err := ExpandCIDR(cidr); err == nil {
			t.Errorf("ExpandCIDR(%q) succeeded, want an error", cidr)
		}
	}
}

// TestExpandCIDRSkipsNetworkAndBroadcast covers the usable-host calculation.
func TestExpandCIDRSkipsNetworkAndBroadcast(t *testing.T) {
	hosts, err := ExpandCIDR("192.0.2.0/29")
	if err != nil {
		t.Fatalf("ExpandCIDR: %v", err)
	}
	want := []string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4", "192.0.2.5", "192.0.2.6"}
	if len(hosts) != len(want) {
		t.Fatalf("hosts = %v, want %v", hosts, want)
	}
	for i := range want {
		if hosts[i] != want[i] {
			t.Fatalf("hosts = %v, want %v", hosts, want)
		}
	}
}

// TestExpandCIDRAcceptsSingleIP covers the non-CIDR input form.
func TestExpandCIDRAcceptsSingleIP(t *testing.T) {
	hosts, err := ExpandCIDR("192.0.2.7")
	if err != nil {
		t.Fatalf("ExpandCIDR: %v", err)
	}
	if len(hosts) != 1 || hosts[0] != "192.0.2.7" {
		t.Fatalf("hosts = %v, want [192.0.2.7]", hosts)
	}
}

// TestScanCIDRRejectsHugePrefix covers the error path of the scan itself.
func TestScanCIDRRejectsHugePrefix(t *testing.T) {
	s := New(nil, 1, 0, "anonymous", "anonymous@", 0, nil)
	if _, err := s.ScanCIDR(context.Background(), "10.0.0.0/8"); err == nil {
		t.Fatal("ScanCIDR succeeded, want an error")
	}
}
