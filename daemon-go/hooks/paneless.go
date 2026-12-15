package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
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
func panelessEnabled(backend, cwd string) bool {
	return backend == "claude-code" && claudeMessagingSocket() != "" && panelessConfigured() && panelessAdmits(cwd)
}

// panelessAdmits reports whether a session in cwd may join: any directory
// when daemon.paneless_paths is empty, else only one under a listed root.
func panelessAdmits(cwd string) bool {
	cfg, err := config.Load()
	if err != nil {
		return false
	}
	if len(cfg.Daemon.PanelessPaths) == 0 {
		return true
	}
	dir := resolvedPath(cwd)
	for _, root := range cfg.Daemon.PanelessPaths {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		if root == "~" || strings.HasPrefix(root, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				root = filepath.Join(home, strings.TrimPrefix(root, "~"))
			}
		}
		root = resolvedPath(root)
		if dir == root || strings.HasPrefix(dir, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func resolvedPath(path string) string {
	resolved, err := filepath.Abs(path)
	if err != nil {
		resolved = path
	}
	if real, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = real
	}
	return resolved
}

func panelessConfigured() bool {
	cfg, err := config.Load()
	return err == nil && cfg.Daemon.PanelessClaude
}

// panelessAgentPID is the runtime that invoked this process: its nearest
// ancestor that is not a shell (hooks and MCP servers may run under `sh -c`).
func panelessAgentPID() int {
	if pid := panelessAdoptPID(); pid > 0 {
		return pid
	}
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
func hookKey(backend, cwd string) string {
	if pane := getPaneID(); pane != "" {
		return pane
	}
	if backend != "claude-code" || !panelessConfigured() {
		return ""
	}
	key := panelessKey(panelessAgentPID())
	// A session already on the mesh keeps its key wherever it has moved to;
	// one that is not may join only from an admitted directory.
	if keyPeerID(key) != "" || panelessEnabled(backend, firstNonempty(cwd, mustGetwd())) {
		return key
	}
	return ""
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
	sum := sha256.Sum256([]byte(resolvedPath(cwd)))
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

// currentDisplayName is the name the daemon holds for peerID now, or fallback
// when the daemon cannot say. A pane proves a tmux hook's identity whatever it
// is called; a pane-less hook is matched against its durable mapping by name,
// so a hook that kept the name it started under is refused after a rename.
func currentDisplayName(peerID, fallback string) string {
	if peerID == "" {
		return fallback
	}
	peer := daemonGet("/peers/" + url.PathEscape(peerID))
	if nested, ok := peer["peer"].(map[string]any); ok {
		peer = nested
	}
	if stringValue(peer, "peer_id") != peerID {
		return fallback
	}
	return firstNonempty(stringValue(peer, "display_name"), fallback)
}

// hookSessionTitle is the current title of the Claude Code session a hook
// serves, read from the session's own record: by the pid in a pane-less key,
// else by the agent pid watched in the pane. "" for another runtime, an
// unknown pid or a session without a title.
func hookSessionTitle(backend, key string, agentPID int) string {
	if backend != "claude-code" {
		return ""
	}
	pid := agentPID
	if isPanelessKey(key) {
		pid, _ = strconv.Atoi(strings.TrimPrefix(key, panelessKeyPrefix))
	}
	if pid <= 0 {
		return ""
	}
	return claudeSessionRecord(pid).Name
}

// foreignSession reports whether a hook event with sessionID comes from a
// conversation other than the one key is registered for. Claude Code can run
// a second conversation inside the process of an open session (the desktop
// app runs a scheduled task that way): its hooks have the same agent pid and
// so the same key, but another session id. Such an event must not touch the
// peer: it would rename it after the other conversation's title, record that
// conversation's turns as its own and, on SessionEnd, take it off the mesh.
//
// The process's own conversation is the one in its session record. An event
// is foreign only when the key is registered for a different session id and
// the record names a session other than the event's; a session that moved on
// (/clear, resume) has the event's id in its record and is not foreign.
// Without a record, or before the key is registered, nothing is foreign.
func foreignSession(backend, key, sessionID string) bool {
	if backend != "claude-code" || key == "" || sessionID == "" {
		return false
	}
	meta := ReadPaneRuntimeMetadata(key)
	known := stringValue(meta, "hook_session_id")
	if known == "" || known == sessionID {
		return false
	}
	pid := panelessKeyPID(key)
	if pid <= 0 {
		pid = intFromAny(meta["agent_pid"])
	}
	if pid <= 0 {
		return false
	}
	main := claudeSessionRecord(pid).SessionID
	return main != "" && main != sessionID
}

