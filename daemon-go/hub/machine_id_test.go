package hub

import (
	"os"
	"testing"
)

func TestMachineIDIsHostnameUntilPinned(t *testing.T) {
	t.Cleanup(func() { SetMachineID("") })
	hostname, _ := os.Hostname()

	SetMachineID("")
	if got := MachineID(); got != hostname {
		t.Fatalf("unpinned id = %q, want the hostname %q", got, hostname)
	}

	SetMachineID("  build-box  ")
	if got := MachineID(); got != "build-box" {
		t.Fatalf("pinned id = %q, want build-box", got)
	}
	if got := selfHostname(); got != "build-box" {
		t.Fatalf("selfHostname = %q, want the pinned id", got)
	}

	SetMachineID("")
	if got := MachineID(); got != hostname {
		t.Fatalf("after unpinning id = %q, want the hostname %q", got, hostname)
	}
}
