package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
	_, _, parents, _ := processSnapshot()
	panes := tmuxPanePIDs()
	for _, socket := range claudeInboxSockets() {
		pid := socketPID(socket)
		if pid <= 0 || !pidAlive(pid) {
			continue
		}
		if descendsFrom(pid, parents, panes) {
			// A session in a tmux pane joins through its pane; a second,
			// pane-less registration would give it two hooks.
			present++
			continue
		}
		key := panelessKey(pid)
		record := claudeSessionRecord(pid)
		if peerID := keyPeerID(key); peerID != "" {
			if pidFileAlive(wsHookPath(key, ".pid")) && peerOnline(peerID) {
				// On the mesh already; give it the name its session has now.
				if record.Name != "" {
					daemonPost("/session/update", map[string]any{"peer_name": peerID, "native_name": record.Name})
				}
				present++
				continue
			}
			// The hook kept state the daemon no longer honours: start over.
			retireStaleHook(key)
		}
		cwd := firstNonempty(record.CWD, processCWD(pid))
		if cwd == "" || !panelessAdmits(cwd) {
			skipped++
			continue
		}
		event := map[string]any{"hook_event_name": "SessionStart", "cwd": cwd, "source": "adopt"}
		if record.SessionID != "" {
			event["session_id"] = record.SessionID
		}
		if record.Name != "" {
			event["session_title"] = record.Name
		}
		input, _ := json.Marshal(event)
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

// tmuxPanePIDs is the set of processes tmux started in its panes, empty when
// there is no tmux server.
func tmuxPanePIDs() map[int]bool {
	panes := map[int]bool{}
	out, err := exec.Command("tmux", "list-panes", "-a", "-F", "#{pane_pid}").Output()
	if err != nil {
		return panes
	}
	for _, field := range strings.Fields(string(out)) {
		if pid, err := strconv.Atoi(field); err == nil && pid > 0 {
			panes[pid] = true
		}
	}
	return panes
}

// descendsFrom reports whether pid is one of roots or runs under one.
func descendsFrom(pid int, parents map[int]int, roots map[int]bool) bool {
	for hops := 0; pid > 1 && hops < 64; hops++ {
		if roots[pid] {
			return true
		}
		parent, ok := parents[pid]
		if !ok || parent == pid {
			return false
		}
		pid = parent
	}
	return false
}

// claudeSession is what Claude Code records about a running session in
// <config dir>/sessions/<pid>.json.
type claudeSession struct {
	PID       int    `json:"pid"`
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd"`
	Name      string `json:"name"`
}

// claudeSessionRecord reads Claude Code's own record of the session running
// as pid: its folder, id and the name the user sees. Empty when there is
// none or it belongs to another process.
func claudeSessionRecord(pid int) claudeSession {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return claudeSession{}
		}
		dir = filepath.Join(home, ".claude")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json"))
	if err != nil {
		return claudeSession{}
	}
	var record claudeSession
	if json.Unmarshal(raw, &record) != nil || record.PID != pid {
		return claudeSession{}
	}
	record.Name = strings.TrimSpace(record.Name)
	return record
}

// peerOnline reports whether the daemon holds peerID and does not count it
// offline. Local hook state alone does not prove a session is on the mesh.
func peerOnline(peerID string) bool {
	peer := daemonGet("/peers/" + url.PathEscape(peerID))
	if nested, ok := peer["peer"].(map[string]any); ok {
		peer = nested
	}
	return stringValue(peer, "peer_id") == peerID && stringValue(peer, "status") != "offline"
}

// retireStaleHook stops the ws-hook recorded for key, if that process still
// is one, and drops the key's state so the session registers afresh.
func retireStaleHook(key string) {
	if raw, err := os.ReadFile(wsHookPath(key, ".pid")); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 1 && pidAlive(pid) {
			if out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output(); err == nil && strings.Contains(string(out), "ws-hook") {
				if process, err := os.FindProcess(pid); err == nil {
					_ = process.Signal(syscall.SIGTERM)
				}
			}
		}
	}
	ClearPaneRuntimeState(key)
}
