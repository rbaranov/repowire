package hub

import (
	"os"
	"strings"
	"sync"
)

// The id this daemon is known by: on the relay, in the machine of every peer
// it registers, and in every same-host check. It is the hostname unless
// daemon.machine_id pins another. A host whose name follows the network (a Mac
// with no HostName set takes whatever its DHCP or DNS answers) changes id
// between restarts, and can come up with the id of another machine on the same
// relay, which then refuses it with machine_id_taken.
var (
	machineIDMu  sync.RWMutex
	machineIDPin string
)

// SetMachineID pins the daemon's machine id; empty goes back to the hostname.
// Called once at startup, before the daemon serves.
func SetMachineID(id string) {
	machineIDMu.Lock()
	machineIDPin = strings.TrimSpace(id)
	machineIDMu.Unlock()
}

// MachineID is the pinned id, else the hostname, else empty. Every place that
// names this machine reads it here, so they cannot disagree.
func MachineID() string {
	machineIDMu.RLock()
	pin := machineIDPin
	machineIDMu.RUnlock()
	if pin != "" {
		return pin
	}
	hn, err := os.Hostname()
	if err != nil {
		return ""
	}
	return hn
}
