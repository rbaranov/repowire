package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// panelessAdoptPIDEnv names the agent process a SessionStart is run for by
// `repowire hook adopt`, which is not that agent's child.
const panelessAdoptPIDEnv = "REPOWIRE_PANELESS_ADOPT_PID"

// panelessAdoptPID is the agent pid this hook was started to adopt, or 0. It
// is honoured only together with that process's own inbox socket, which
// Claude Code names after the pid, so the override cannot point a session's
// socket at another process.
func panelessAdoptPID() int {
	pid, err := strconv.Atoi(os.Getenv(panelessAdoptPIDEnv))
	if err != nil || pid <= 0 {
		return 0
	}
	if socketPID(claudeMessagingSocket()) != pid {
		return 0
	}
	return pid
}

// socketPID is the process a Claude Code inbox socket belongs to: the socket
// file is named <pid>.sock.
func socketPID(socket string) int {
	base := filepath.Base(strings.TrimPrefix(socket, "uds:"))
	if !strings.HasSuffix(base, ".sock") {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSuffix(base, ".sock"))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// claudeInboxSockets lists the inbox sockets of this user's running Claude
// Code sessions: /tmp/cc-socks, or the per-user directory Claude Code falls
// back to.
func claudeInboxSockets() []string {
	var sockets []string
	for _, dir := range []string{"/tmp/cc-socks", "/tmp/cc-socks-" + strconv.Itoa(os.Getuid())} {
		matches, _ := filepath.Glob(filepath.Join(dir, "*.sock"))
		sockets = append(sockets, matches...)
	}
	return sockets
}

// processCWD is the working directory of pid, or "" when it cannot be read.
func processCWD(pid int) string {
	if target, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "cwd")); err == nil {
		return target
	}
	out, err := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "n/") {
			return strings.TrimPrefix(line, "n")
		}
	}
	return ""
}

// RunAdopt registers every running Claude Code session outside tmux that is
// not on the mesh yet (daemon.paneless_claude). A session normally joins from
// its own hooks, at start or at its next prompt; this brings in the idle ones
// now. An adopted session has no inbox token until its own hooks run, so
// Claude Code treats its mail as a message from another session.
func RunAdopt() int {
	if !panelessConfigured() {
		errf("adopt: daemon.paneless_claude is off")
		return 1
	}
	executable, err := os.Executable()
	if err != nil {
		errf("adopt: %v", err)
		return 1
	}
	adopted, present, skipped := 0, 0, 0
	for _, socket := range claudeInboxSockets() {
		pid := socketPID(socket)
		if pid <= 0 || !pidAlive(pid) {
			continue
		}
		key := panelessKey(pid)
		if peerID := keyPeerID(key); peerID != "" && pidFileAlive(wsHookPath(key, ".pid")) {
			present++
			continue
		}
		cwd := processCWD(pid)
		if cwd == "" || !panelessAdmits(cwd) {
			skipped++
			continue
		}
		input, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "cwd": cwd, "source": "adopt"})
		cmd := exec.Command(executable, "hook", "session")
		cmd.Dir = cwd
		cmd.Stdin = bytes.NewReader(input)
		cmd.Stderr = os.Stderr
		cmd.Env = append(adoptEnvironment(os.Environ()),
			claudeMessagingSocketEnv+"=uds:"+socket,
			panelessAdoptPIDEnv+"="+strconv.Itoa(pid),
		)
		_ = cmd.Run()
		if peerID := keyPeerID(key); peerID != "" {
			adopted++
			fmt.Printf("adopted %s pid=%d %s\n", peerID, pid, cwd)
		} else {
			skipped++
		}
	}
	fmt.Printf("adopted %d, already on the mesh %d, skipped %d\n", adopted, present, skipped)
	return 0
}

// adoptEnvironment drops what would tie the adopted session to the caller:
// the caller's tmux pane and the caller's own inbox socket and token.
func adoptEnvironment(env []string) []string {
	var out []string
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "TMUX", "TMUX_PANE", claudeMessagingSocketEnv, claudeMessagingTokenEnv, panelessAdoptPIDEnv, panelessSlotEnv:
			continue
		}
		out = append(out, entry)
	}
	return out
}

func pidFileAlive(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	return err == nil && pidAlive(pid)
}
