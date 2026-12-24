package hooks

import (
	"strings"
	"testing"
)

func TestFormatIdentityTellsCodexHowItsAnswerReachesTheSender(t *testing.T) {
	codex, others := FormatIdentity("sad", "repow-1", "default"), formatIdentity("sad", "repow-1", "default")
	if !strings.HasPrefix(codex, others) {
		t.Fatalf("the shared part changed: %s", codex)
	}
	for _, want := range []string{"does not see this chat", "mcp__repowire__reply"} {
		if !strings.Contains(codex, want) || strings.Contains(others, want) {
			t.Fatalf("%q must be told to Codex only: %s", want, codex)
		}
	}
}
