package hooks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// panelessTestEnvironment is a session outside tmux: no pane, a native inbox.
func panelessTestEnvironment(t *testing.T, enabled bool) string {
	t.Helper()
	homeDir, binDir := hookTestEnvironment(t)
	t.Setenv("TMUX_PANE", "")
	t.Setenv("TMUX", "")
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	t.Setenv(claudeMessagingSocketEnv, "uds:/tmp/cc-socks-test/session.sock")
	t.Setenv(claudeMessagingTokenEnv, "token-1")
	if enabled {
		t.Setenv("REPOWIRE_DAEMON__PANELESS_CLAUDE", "true")
	}
	previous := startSessionWSHook
	startSessionWSHook = func(_, _, _, _, _ string, _ int, _ *os.File) error { return nil }
	t.Cleanup(func() { startSessionWSHook = previous })
	return homeDir
}

type recordedRequests struct {
	mu    sync.Mutex
	items []map[string]any
	paths []string
}

func (r *recordedRequests) add(path string, body map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, path)
	r.items = append(r.items, body)
}

func (r *recordedRequests) find(path string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, p := range r.paths {
		if p == path {
			return r.items[i]
		}
	}
	return nil
}

func panelessTestDaemon(t *testing.T, record *recordedRequests) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		record.add(r.Method+" "+r.URL.Path, body)
		switch {
		case r.URL.Path == "/peers" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-project-1", "display_name": "project"})
		case strings.HasSuffix(r.URL.Path, "/offline"), r.URL.Path == "/session/update":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configureHookTestDaemon(t, server.URL)
}

func TestSessionOutsideTmuxStaysOffTheMeshByDefault(t *testing.T) {
	homeDir := panelessTestEnvironment(t, false)
	record := &recordedRequests{}
	panelessTestDaemon(t, record)
	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": homeDir}, "claude-code", false)
	if body := record.find("POST /peers"); body != nil {
		t.Fatalf("registered without daemon.paneless_claude: %v", body)
	}
}

func TestSessionOutsideTmuxNeedsTheNativeInbox(t *testing.T) {
	homeDir := panelessTestEnvironment(t, true)
	t.Setenv(claudeMessagingSocketEnv, "")
	record := &recordedRequests{}
	panelessTestDaemon(t, record)
	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": homeDir}, "claude-code", false)
	if body := record.find("POST /peers"); body != nil {
		t.Fatalf("registered a session no message can reach: %v", body)
	}
}

func TestSessionOutsideTmuxRegistersPaneless(t *testing.T) {
	homeDir := panelessTestEnvironment(t, true)
	record := &recordedRequests{}
	panelessTestDaemon(t, record)
	started := ""
	startSessionWSHook = func(key string, _, _, _, _ string, _ int, _ *os.File) error { started = key; return nil }
	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": homeDir}, "claude-code", false)

	body := record.find("POST /peers")
	if body == nil {
		t.Fatal("no registration")
	}
	if _, has := body["pane_id"]; has {
		t.Fatalf("paneless registration named a pane: %v", body["pane_id"])
	}
	if got, want := body["circle"], projectCircle(homeDir); got != want {
		t.Fatalf("circle = %v, want %v", got, want)
	}
	if body["circle_source"] != "fallback" {
		t.Fatalf("circle_source = %v", body["circle_source"])
	}
	agentPID := panelessAgentPID()
	if got := intFromAny(body["agent_pid"]); got != agentPID || agentPID <= 0 {
		t.Fatalf("agent_pid = %d, want %d", got, agentPID)
	}
	key := panelessKey(agentPID)
	if started != key {
		t.Fatalf("ws-hook started for %q, want %q", started, key)
	}
	meta := ReadPaneRuntimeMetadata(key)
	if stringValue(meta, "peer_id") != "repow-project-1" || stringValue(meta, "claude_messaging_token") != "token-1" {
		t.Fatalf("metadata = %v", meta)
	}
	if keyPeerID(key) != "repow-project-1" {
		t.Fatalf("keyPeerID = %q", keyPeerID(key))
	}
}

func TestPanelessCircleCanBeConfigured(t *testing.T) {
	homeDir := panelessTestEnvironment(t, true)
	t.Setenv("REPOWIRE_DAEMON__PANELESS_CIRCLE", "desk")
	record := &recordedRequests{}
	panelessTestDaemon(t, record)
	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": homeDir}, "claude-code", false)
	if body := record.find("POST /peers"); body == nil || body["circle"] != "desk" {
		t.Fatalf("registration = %v", body)
	}
}

// The project circle is the one Pi and OpenCode derive (cli/assets/pi.ts):
// "project-" + the first 12 hex digits of sha256(resolved path).
func TestProjectCircleMatchesOtherRuntimes(t *testing.T) {
	if got := projectCircle("/nonexistent/repowire-project"); got != "project-62b047ae84ae" {
		t.Fatalf("projectCircle = %q", got)
	}
}

func TestPromptRegistersASessionOpenedBeforeSetup(t *testing.T) {
	homeDir := panelessTestEnvironment(t, true)
	record := &recordedRequests{}
	panelessTestDaemon(t, record)
	handlePrompt(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s1", "cwd": homeDir}, "claude-code")
	if body := record.find("POST /peers"); body == nil {
		t.Fatal("the first prompt did not register the session")
	}
	update := record.find("POST /session/update")
	if update == nil || update["name"] != "repow-project-1" || update["pane_id"] != nil {
		t.Fatalf("status update = %v", update)
	}
}

func TestPanelessSessionEndRetiresThePeer(t *testing.T) {
	homeDir := panelessTestEnvironment(t, true)
	record := &recordedRequests{}
	panelessTestDaemon(t, record)
	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": homeDir}, "claude-code", false)
	key := panelessKey(panelessAgentPID())
	handleSession(map[string]any{"hook_event_name": "SessionEnd", "session_id": "s1", "cwd": homeDir, "reason": "exit"}, "claude-code", false)
	if record.find("POST /peers/repow-project-1/offline") == nil {
		t.Fatalf("peer not marked offline; requests: %v", record.paths)
	}
	if meta := ReadPaneRuntimeMetadata(key); len(meta) != 0 {
		t.Fatalf("metadata survived SessionEnd: %v", meta)
	}
}

func TestPanelessKeyRejectsARecycledPID(t *testing.T) {
	panelessTestEnvironment(t, true)
	key := panelessKey(os.Getpid())
	if err := writeMetadata(key, map[string]any{"peer_id": "repow-old", "agent_pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if keyPeerID(key) != "repow-old" {
		t.Fatalf("live agent lost its identity: %q", keyPeerID(key))
	}
	meta := ReadPaneRuntimeMetadata(key)
	meta["agent_started"] = "Thu Jan  1 00:00:00 1970"
	raw, _ := json.Marshal(meta)
	if err := os.WriteFile(WSHookMetaPath(key), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := keyPeerID(key); got != "" {
		t.Fatalf("a recycled pid inherited %q", got)
	}
	if keyPeerID(panelessKey(os.Getpid()+1)) != "" || keyPeerID("pid-0") != "" {
		t.Fatal("identity for a key nobody registered")
	}
}

func TestPanelessKeyIsNeverAPaneID(t *testing.T) {
	if daemonPaneID("pid-42") != "" || daemonPaneID("%7") != "%7" {
		t.Fatal("daemonPaneID")
	}
	if isPanelessKey("%7") || !isPanelessKey("pid-42") || panelessKeyPID("pid-42") != 42 || panelessKey(0) != "" {
		t.Fatal("key helpers")
	}
}
