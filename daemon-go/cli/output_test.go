package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestRenderPeersFitsTerminalAndPreservesTSV(t *testing.T) {
	result := map[string]any{"peers": []any{map[string]any{
		"peer_id": "repow-default-12345678", "display_name": "very-long-peer-name", "status": "online",
		"backend": "claude-code", "circle": "default", "path": "/a/very/long/project/path/that/would/overflow",
		"metadata": map[string]any{"project": "repowire"},
	}}}
	var narrow bytes.Buffer
	renderPeers(&narrow, result, 48)
	for _, line := range strings.Split(strings.TrimSuffix(narrow.String(), "\n"), "\n") {
		if len([]rune(line)) > 48 {
			t.Fatalf("line exceeds terminal width: %q", line)
		}
	}

	var piped bytes.Buffer
	renderPeers(&piped, result, 0)
	if !strings.HasPrefix(piped.String(), "peer_id\tname\tproject") {
		t.Fatalf("redirected output is not TSV: %q", piped.String())
	}
}

func TestRenderPeersMarksNonAddressablePeers(t *testing.T) {
	result := map[string]any{"peers": []any{map[string]any{
		"peer_id": "repow-1-child", "display_name": "app-2-codex", "status": "online", "backend": "codex", "circle": "1",
		"source": "codex-app-server", "initiator": "agent", "addressable": false, "parent_peer_id": "repow-1-parent",
		"metadata": map[string]any{"agent_nickname": "Pasteur"},
	}}}
	var piped bytes.Buffer
	renderPeers(&piped, result, 0)
	if !strings.HasSuffix(strings.TrimSpace(piped.String()), "codex-app-server\tagent\tfalse\trepow-1-parent") {
		t.Fatalf("TSV lacks provenance columns: %q", piped.String())
	}
	var wide bytes.Buffer
	renderPeers(&wide, result, 140)
	if !strings.Contains(wide.String(), "[no-input sub-agent Pasteur]") {
		t.Fatalf("interactive output does not flag the sub-agent: %q", wide.String())
	}
}

func TestRenderPeersShowsRoleInteractively(t *testing.T) {
	result := map[string]any{"peers": []any{
		map[string]any{"peer_id": "repow-1-orch", "display_name": "orchestrator-claude-code", "status": "online", "role": "orchestrator", "backend": "claude-code", "circle": "1", "path": "/home/dev/.repowire/orchestrator"},
		map[string]any{"peer_id": "repow-1-agent", "display_name": "app-codex", "status": "busy", "backend": "codex", "circle": "1", "path": "/home/dev/app"},
	}}
	for _, width := range []int{140, 100, 60} {
		var out bytes.Buffer
		renderPeers(&out, result, width)
		text := out.String()
		if !strings.Contains(text, "orchestrator") || !strings.Contains(text, "agent") {
			t.Fatalf("width %d: roles missing:\n%s", width, text)
		}
		if width >= 96 && !strings.Contains(strings.SplitN(text, "\n", 2)[0], "ROLE") {
			t.Fatalf("width %d: header lacks ROLE column:\n%s", width, text)
		}
		for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
			if len([]rune(line)) > width {
				t.Fatalf("width %d: line exceeds terminal: %q", width, line)
			}
		}
	}
}

func TestRenderPeersShowsTheSessionTitleUnderItsAddress(t *testing.T) {
	result := map[string]any{"peers": []any{
		map[string]any{"peer_id": "repow-1-a", "display_name": "sayt-novaya-shapka", "label": "Сайт: новая шапка", "status": "online", "backend": "claude-code", "circle": "1"},
		map[string]any{"peer_id": "repow-1-b", "display_name": "repowire-5c", "label": "Repowire 5c", "status": "online", "backend": "claude-code", "circle": "1"},
	}}
	var piped bytes.Buffer
	renderPeers(&piped, result, 0)
	lines := strings.Split(strings.TrimSuffix(piped.String(), "\n"), "\n")
	if !strings.HasSuffix(lines[0], "\tparent_peer_id\tlabel") || !strings.HasSuffix(lines[1], "\tСайт: новая шапка") {
		t.Fatalf("TSV lacks the label column: %q", piped.String())
	}
	for _, width := range []int{48, 100, 140} {
		var out bytes.Buffer
		renderPeers(&out, result, width)
		if got := strings.Count(out.String(), "└ "); got != 1 || !strings.Contains(out.String(), "  └ Сайт: новая шапка\n") {
			t.Fatalf("width %d: want the title once, under its own peer: %q", width, out.String())
		}
	}
}

