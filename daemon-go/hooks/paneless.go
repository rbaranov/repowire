package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/repowire/repowire/daemon-go/config"
)

// A Claude Code session outside tmux (the desktop app, a plain terminal, a
// Remote Control session) has no pane to key its hook state on. With
// daemon.paneless_claude on, such a session is keyed on its agent process
// instead: "pid-<agent pid>" stands in wherever a pane id names local hook
// files. The key is never sent to the daemon as a pane id.
const panelessKeyPrefix = "pid-"

// panelessSlotEnv carries the key to the ws-hook, which has no TMUX_PANE.
const panelessSlotEnv = "REPOWIRE_PANELESS_SLOT"

func isPanelessKey(key string) bool { return strings.HasPrefix(key, panelessKeyPrefix) }

func panelessKey(agentPID int) string {
	if agentPID <= 0 {
		return ""
	}
	return panelessKeyPrefix + strconv.Itoa(agentPID)
}

// panelessKeyPID is the agent pid a paneless key names, or 0.
func panelessKeyPID(key string) int {
	if !isPanelessKey(key) {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimPrefix(key, panelessKeyPrefix))
	return pid
}

// daemonPaneID is what the daemon may be told about key: a tmux pane id, or
// nothing for a paneless session.
func daemonPaneID(key string) string {
	if isPanelessKey(key) {
		return ""
	}
	return key
}

// panelessEnabled reports whether a session with no pane may join the mesh.
// It needs the native inbox: without the socket no message could reach it.
func panelessEnabled(backend string) bool {
	return backend == "claude-code" && claudeMessagingSocket() != "" && panelessConfigured()
}

func panelessConfigured() bool {
	cfg, err := config.Load()
	return err == nil && cfg.Daemon.PanelessClaude
}

// panelessAgentPID is the runtime that invoked this process: its nearest
// ancestor that is not a shell (hooks and MCP servers may run under `sh -c`).
func panelessAgentPID() int {
	_, commands, parents, err := processSnapshot()
	pid := os.Getppid()
	if err != nil {
		return pid
	}
	for depth := 0; pid > 1 && depth < 8; depth++ {
		if command := strings.TrimPrefix(commands[pid], "-"); command != "" && !shellCommands[command] {
			return pid
		}
		pid = parents[pid]
	}
	return 0
}

// hookKey names this hook's local state: its tmux pane, or, outside tmux
// with paneless sessions enabled, its agent process. "" means the session
// stays off the mesh, as it always did outside tmux.
func hookKey(backend string) string {
	if pane := getPaneID(); pane != "" {
		return pane
	}
	if !panelessEnabled(backend) {
		return ""
	}
	return panelessKey(panelessAgentPID())
}

// panelessCircle is the circle of a paneless session in cwd: the configured
// daemon.paneless_circle, else the project-derived circle Pi and OpenCode use
// outside tmux, so sessions of one project share a circle across runtimes.
func panelessCircle(cwd string) string {
	if cfg, err := config.Load(); err == nil && strings.TrimSpace(cfg.Daemon.PanelessCircle) != "" {
		return strings.TrimSpace(cfg.Daemon.PanelessCircle)
	}
	return projectCircle(cwd)
}

func projectCircle(cwd string) string {
	resolved, err := filepath.Abs(cwd)
	if err != nil {
		resolved = cwd
	}
	if real, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = real
	}
	sum := sha256.Sum256([]byte(resolved))
	return "project-" + hex.EncodeToString(sum[:])[:12]
}

// panelessAgentGone reports whether the agent a paneless key was minted for
// has exited: its pid is dead, or was recycled by another process.
func panelessAgentGone(session agentProcess) bool {
	return session.pid > 0 && !session.running()
}

// keyPeerID is the mesh identity registered for key: the daemon's pane
// lookup for a pane, the hook metadata for a paneless session.
func keyPeerID(key string) string {
	if isPanelessKey(key) {
		meta := ReadPaneRuntimeMetadata(key)
		if pid := panelessKeyPID(key); pid <= 0 || intFromAny(meta["agent_pid"]) != pid {
			return ""
		}
		// A recycled pid must not inherit the previous agent's identity.
		if started, ok := ProcessStartTime(panelessKeyPID(key)); ok {
			if kept := stringValue(meta, "agent_started"); kept != "" && kept != started {
				return ""
			}
		}
		return stringValue(meta, "peer_id")
	}
	return peerForPane(key)
}

// updateKeyStatus reports a status for key: by pane for a tmux session, by
// peer_id for a paneless one.
func updateKeyStatus(key, status, turnState, model string, native map[string]any) bool {
	if isPanelessKey(key) {
		return updateStatus(keyPeerID(key), status, turnState, model, false, native)
	}
	return updateStatus(key, status, turnState, model, true, native)
}

// endPanelessSession retires a paneless session's hook state at SessionEnd.
// A pane's ws-hook notices its own agent leaving; a paneless one is told.
func endPanelessSession(key string) {
	killPIDFile(wsHookPath(key, ".pid"), 15)
	ClearPaneRuntimeState(key)
	_ = os.Remove(wsHookPath(key, ".lock"))
}
