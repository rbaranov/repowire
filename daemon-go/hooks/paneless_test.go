package hooks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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
	if update == nil || update["peer_name"] != "repow-project-1" || update["pane_id"] != nil {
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

func TestPanelessPathsAdmitOnlyListedProjects(t *testing.T) {
	homeDir := panelessTestEnvironment(t, true)
	inside, outside := filepath.Join(homeDir, "work", "app"), filepath.Join(homeDir, "workshop")
	for _, dir := range []string{inside, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("REPOWIRE_DAEMON__PANELESS_PATHS", filepath.Join(homeDir, "work")+",~/other")
	if !panelessAdmits(inside) || !panelessAdmits(filepath.Join(homeDir, "work")) {
		t.Fatal("a listed project was refused")
	}
	if panelessAdmits(outside) || panelessAdmits(homeDir) {
		t.Fatal("a directory outside the listed roots was admitted")
	}
	record := &recordedRequests{}
	panelessTestDaemon(t, record)
	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": outside}, "claude-code", false)
	if body := record.find("POST /peers"); body != nil {
		t.Fatalf("registered a session outside daemon.paneless_paths: %v", body)
	}
	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": inside}, "claude-code", false)
	if record.find("POST /peers") == nil {
		t.Fatal("a session under daemon.paneless_paths did not register")
	}
}

// /clear, resume and compact start a new session in the same process: the
// peer keeps its identity through the certificate its first registration got.
func TestSecondSessionStartInOneProcessKeepsThePeer(t *testing.T) {
	homeDir := panelessTestEnvironment(t, true)
	var mu sync.Mutex
	var registrations []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case r.URL.Path == "/peers" && r.Method == http.MethodPost:
			mu.Lock()
			registrations = append(registrations, body)
			mu.Unlock()
			peerID := firstNonempty(stringValue(body, "peer_id"), "repow-project-1")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"peer_id": peerID, "display_name": "project",
				"birth_certificate": map[string]any{"nonce": "nonce-1", "peer_id": peerID},
			})
		case r.URL.Path == "/peers/identity/validate":
			cert, _ := body["birth_certificate"].(map[string]any)
			if stringValue(cert, "nonce") != "nonce-1" || body["pane_id"] != nil {
				http.Error(w, "bad proof", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{"peer_id": "repow-project-1", "role": "agent"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configureHookTestDaemon(t, server.URL)
	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": homeDir}, "claude-code", false)
	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "s2", "cwd": homeDir, "source": "clear"}, "claude-code", false)
	mu.Lock()
	defer mu.Unlock()
	if len(registrations) != 2 {
		t.Fatalf("registrations = %d, want 2", len(registrations))
	}
	if _, claimed := registrations[0]["peer_id"]; claimed {
		t.Fatalf("first registration claimed an identity: %v", registrations[0]["peer_id"])
	}
	if registrations[1]["peer_id"] != "repow-project-1" {
		t.Fatalf("second session lost the peer: %v", registrations[1]["peer_id"])
	}
	if got := keyPeerID(panelessKey(panelessAgentPID())); got != "repow-project-1" {
		t.Fatalf("keyPeerID = %q", got)
	}
}

// After a rename (a peer takes its session title) a pane-less hook must
// reconnect under the new name: the daemon matches it by name.
func TestPanelessReconnectUsesTheCurrentName(t *testing.T) {
	panelessTestEnvironment(t, true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/peers/repow-project-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-project-1", "display_name": "renamed"})
		case "/peers/repow-other":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-somebody-else", "display_name": "stranger"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configureHookTestDaemon(t, server.URL)
	if got := currentDisplayName("repow-project-1", "project"); got != "renamed" {
		t.Fatalf("name = %q, want the daemon's", got)
	}
	if got := currentDisplayName("repow-other", "project"); got != "project" {
		t.Fatalf("took another peer's name: %q", got)
	}
	if got := currentDisplayName("repow-missing", "project"); got != "project" {
		t.Fatalf("unknown peer: %q", got)
	}
	if got := currentDisplayName("", "project"); got != "project" {
		t.Fatalf("no peer id: %q", got)
	}
}

func TestSocketNamesItsProcess(t *testing.T) {
	for socket, want := range map[string]int{
		"/tmp/cc-socks/4242.sock": 4242, "uds:/tmp/cc-socks-501/7.sock": 7,
		"/tmp/cc-socks/session.sock": 0, "/tmp/cc-socks/42.txt": 0, "": 0, "/tmp/cc-socks/-3.sock": 0,
	} {
		if got := socketPID(socket); got != want {
			t.Fatalf("socketPID(%q) = %d, want %d", socket, got, want)
		}
	}
}

// The adopt override names another process only together with that
// process's own socket.
func TestAdoptOverrideNeedsTheMatchingSocket(t *testing.T) {
	panelessTestEnvironment(t, true)
	t.Setenv(panelessAdoptPIDEnv, "4242")
	if got := panelessAdoptPID(); got != 0 {
		t.Fatalf("override honoured for a foreign socket: %d", got)
	}
	if panelessAgentPID() == 4242 {
		t.Fatal("agent pid taken from an unproven override")
	}
	t.Setenv(claudeMessagingSocketEnv, "uds:/tmp/cc-socks/4242.sock")
	if got := panelessAgentPID(); got != 4242 {
		t.Fatalf("agent pid = %d, want the adopted 4242", got)
	}
}

func TestAdoptedSessionRegistersWithoutPaneOrToken(t *testing.T) {
	homeDir := panelessTestEnvironment(t, true)
	t.Setenv("TMUX_PANE", "%26") // the pane `hook adopt` itself was run in
	t.Setenv(claudeMessagingSocketEnv, "uds:/tmp/cc-socks/"+strconv.Itoa(os.Getpid())+".sock")
	t.Setenv(claudeMessagingTokenEnv, "")
	t.Setenv(panelessAdoptPIDEnv, strconv.Itoa(os.Getpid()))
	record := &recordedRequests{}
	panelessTestDaemon(t, record)
	handleSession(map[string]any{"hook_event_name": "SessionStart", "cwd": homeDir, "source": "adopt"}, "claude-code", false)
	body := record.find("POST /peers")
	if body == nil {
		t.Fatal("no registration")
	}
	if _, has := body["pane_id"]; has {
		t.Fatalf("adopted session took the caller's pane: %v", body["pane_id"])
	}
	if intFromAny(body["agent_pid"]) != os.Getpid() {
		t.Fatalf("agent_pid = %v", body["agent_pid"])
	}
	meta := ReadPaneRuntimeMetadata(panelessKey(os.Getpid()))
	if stringValue(meta, "peer_id") != "repow-project-1" || stringValue(meta, "claude_messaging_token") != "" {
		t.Fatalf("metadata = %v", meta)
	}
	// The session's own hook has the token: the registration is stale until
	// it is redone with it.
	t.Setenv(claudeMessagingTokenEnv, "token-1")
	if !claudeInboxMetadataStale(meta, "claude-code") {
		t.Fatal("a tokenless registration was not refreshed by the session's own hook")
	}
	meta["claude_messaging_token"] = "token-1"
	if claudeInboxMetadataStale(meta, "claude-code") {
		t.Fatal("a complete registration reported stale")
	}
}

func TestAdoptEnvironmentDropsTheCallersSession(t *testing.T) {
	got := adoptEnvironment([]string{"PATH=/bin", "TMUX=x", "TMUX_PANE=%1", claudeMessagingSocketEnv + "=a", claudeMessagingTokenEnv + "=b", "HOME=/h"})
	if strings.Join(got, ",") != "PATH=/bin,HOME=/h" {
		t.Fatalf("environment = %v", got)
	}
}

func TestAdoptLeavesTmuxSessionsToTheirPanes(t *testing.T) {
	parents := map[int]int{300: 200, 200: 100, 100: 1, 400: 1, 500: 500}
	panes := map[int]bool{100: true}
	for pid, want := range map[int]bool{300: true, 200: true, 100: true, 400: false, 500: false, 999: false} {
		if got := descendsFrom(pid, parents, panes); got != want {
			t.Fatalf("descendsFrom(%d) = %v, want %v", pid, got, want)
		}
	}
	if descendsFrom(300, parents, map[int]bool{}) {
		t.Fatal("no tmux: nothing is in a pane")
	}
}

func TestAdoptReadsClaudeCodesSessionRecord(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, "sessions", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("4242.json", `{"pid":4242,"sessionId":"s-1","cwd":"/work/site","name":"  Сайт: новая шапка "}`)
	write("4343.json", `{"pid":9999,"sessionId":"s-2","cwd":"/work/other","name":"someone else"}`)
	write("4444.json", `not json`)
	got := claudeSessionRecord(4242)
	if got.SessionID != "s-1" || got.CWD != "/work/site" || got.Name != "Сайт: новая шапка" {
		t.Fatalf("record = %+v", got)
	}
	for _, pid := range []int{4343, 4444, 4545} {
		if got := claudeSessionRecord(pid); got != (claudeSession{}) {
			t.Fatalf("record for %d = %+v, want none", pid, got)
		}
	}
}

func TestPeerOnlineAsksTheDaemon(t *testing.T) {
	panelessTestEnvironment(t, true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/peers/repow-on":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-on", "status": "busy"})
		case "/peers/repow-off":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-off", "status": "offline"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configureHookTestDaemon(t, server.URL)
	if !peerOnline("repow-on") {
		t.Fatal("a busy peer is on the mesh")
	}
	if peerOnline("repow-off") || peerOnline("repow-gone") {
		t.Fatal("an offline or unknown peer counted as present")
	}
}

func TestRetireStaleHookDropsTheState(t *testing.T) {
	panelessTestEnvironment(t, true)
	key := panelessKey(4242)
	if err := writeMetadata(key, map[string]any{"peer_id": "repow-project-1"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wsHookPath(key, ".pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	retireStaleHook(key) // the pid file names this test, not a ws-hook: it must survive
	if len(ReadPaneRuntimeMetadata(key)) != 0 {
		t.Fatal("state kept")
	}
	if _, err := os.Stat(wsHookPath(key, ".pid")); !os.IsNotExist(err) {
		t.Fatal("pid file kept")
	}
}

func TestHookSessionTitleComesFromTheSessionRecord(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions", "4242.json"), []byte(`{"pid":4242,"sessionId":"s-1","cwd":"/work/site","name":"Сайт: новая шапка"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		backend, key string
		agentPID     int
		want         string
	}{
		{"claude-code", panelessKey(4242), 0, "Сайт: новая шапка"},
		{"claude-code", panelessKey(4242), 7, "Сайт: новая шапка"}, // the key's pid wins
		{"claude-code", "%7", 4242, "Сайт: новая шапка"},           // a tmux pane: by the agent pid
		{"claude-code", "%7", 4343, ""},                            // no record
		{"claude-code", "%7", 0, ""},
		{"claude-code", "pid-x", 0, ""},
		{"codex", "%7", 4242, ""}, // Codex reports its own thread name
	} {
		if got := hookSessionTitle(c.backend, c.key, c.agentPID); got != c.want {
			t.Errorf("hookSessionTitle(%q, %q, %d) = %q, want %q", c.backend, c.key, c.agentPID, got, c.want)
		}
	}
}

func (r *recordedRequests) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, p := range r.paths {
		if p == path {
			n++
		}
	}
	return n
}

// Claude Code can run a second conversation in the process of an open
// session; its hooks carry the same agent pid and another session id. They
// must leave the session's peer alone.
func TestHooksOfAnotherConversationInTheProcessLeaveThePeerAlone(t *testing.T) {
	homeDir := panelessTestEnvironment(t, true)
	pid := os.Getpid()
	t.Setenv(claudeMessagingSocketEnv, "uds:/tmp/cc-socks/"+strconv.Itoa(pid)+".sock")
	t.Setenv(panelessAdoptPIDEnv, strconv.Itoa(pid)) // makes this test process the agent
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if err := os.MkdirAll(filepath.Join(config, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRecord := func(session string) {
		body := `{"pid":` + strconv.Itoa(pid) + `,"sessionId":"` + session + `","cwd":"/work/site","name":"Main"}`
		if err := os.WriteFile(filepath.Join(config, "sessions", strconv.Itoa(pid)+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeRecord("main")
	record := &recordedRequests{}
	panelessTestDaemon(t, record)
	handleSession(map[string]any{"hook_event_name": "SessionStart", "cwd": homeDir, "source": "startup", "session_id": "main"}, "claude-code", false)
	key := panelessKey(pid)
	if stringValue(ReadPaneRuntimeMetadata(key), "hook_session_id") != "main" {
		t.Fatalf("not registered for the main session: %v", ReadPaneRuntimeMetadata(key))
	}

	before := record.count("POST /session/update")
	handlePrompt(map[string]any{"hook_event_name": "UserPromptSubmit", "cwd": homeDir, "session_id": "side", "session_title": "Scheduled run"}, "claude-code")
	handleStop(map[string]any{"hook_event_name": "Stop", "cwd": homeDir, "session_id": "side"}, "claude-code", false)
	if got := record.count("POST /session/update"); got != before {
		t.Fatalf("another conversation's hooks updated the peer %d times", got-before)
	}
	handlePrompt(map[string]any{"hook_event_name": "UserPromptSubmit", "cwd": homeDir, "session_id": "main", "session_title": "Main"}, "claude-code")
	if got := record.count("POST /session/update"); got == before {
		t.Fatal("the session's own prompt did not update the peer")
	}

	for _, c := range []struct {
		name, backend, key, session string
		want                        bool
	}{
		{"another conversation", "claude-code", key, "side", true},
		{"the registered session", "claude-code", key, "main", false},
		{"no session id", "claude-code", key, "", false},
		{"another runtime", "codex", key, "side", false},
		{"a key that is not registered", "claude-code", panelessKey(pid + 1), "side", false},
	} {
		if got := foreignSession(c.backend, c.key, c.session); got != c.want {
			t.Errorf("%s: foreignSession = %v, want %v", c.name, got, c.want)
		}
	}
	writeRecord("side") // the session itself moved on (/clear, resume)
	if foreignSession("claude-code", key, "side") {
		t.Error("a session that moved on to a new id was taken for another conversation")
	}
	if err := os.Remove(filepath.Join(config, "sessions", strconv.Itoa(pid)+".json")); err != nil {
		t.Fatal(err)
	}
	if foreignSession("claude-code", key, "side") {
		t.Error("without a session record nothing can be called foreign")
	}
}
