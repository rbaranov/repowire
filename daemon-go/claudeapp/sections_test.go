package claudeapp

import (
	"os"
	"path/filepath"
	"testing"
)

const prefs = `{"preferences":{"epitaxyPrefs":{
 "dframe-group-scopes":{"acct":{"org":{
   "groups":[{"id":"cg-wait","name":"Waiting","mode":"code"},{"id":"cg-next","name":"Next","mode":"code"}],
   "assignments":{"code:local_a":"cg-wait","code:local_b":"cg-next","code:local_gone":"cg-deleted"}}}},
 "dframe-code-sections":{"acct":{"org":{"sections":[
   {"id":"pinned","kind":"pinned","order":0},
   {"id":"cg-next","kind":"manual","name":"Next","order":2},
   {"id":"cg-wait","kind":"manual","name":"Waiting","order":3}]}}}}}}`

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSectionOfFollowsTheAppsSidebar(t *testing.T) {
	dir := t.TempDir()
	prefsPath, sessions := filepath.Join(dir, "prefs.json"), filepath.Join(dir, "sessions")
	write(t, prefsPath, prefs)
	write(t, filepath.Join(sessions, "11.json"), `{"pid":11,"hostSessionId":"local_a"}`)
	write(t, filepath.Join(sessions, "12.json"), `{"pid":12,"hostSessionId":"local_b"}`)
	write(t, filepath.Join(sessions, "13.json"), `{"pid":13,"hostSessionId":"local_unfiled"}`)
	write(t, filepath.Join(sessions, "14.json"), `{"pid":14,"hostSessionId":"local_gone"}`)
	write(t, filepath.Join(sessions, "15.json"), `{"pid":99,"hostSessionId":"local_a"}`) // another process's record
	write(t, filepath.Join(sessions, "16.json"), `{"pid":16}`)                           // a terminal session
	r := New(prefsPath, sessions)

	for pid, want := range map[int]Section{
		11: {ID: "cg-wait", Name: "Waiting", Order: 3},
		12: {ID: "cg-next", Name: "Next", Order: 2},
	} {
		if got, ok := r.SectionOf(pid); !ok || got != want {
			t.Errorf("SectionOf(%d) = %+v %v, want %+v", pid, got, ok, want)
		}
	}
	for _, pid := range []int{13, 14, 15, 16, 17, 0} {
		if got, ok := r.SectionOf(pid); ok {
			t.Errorf("SectionOf(%d) = %+v, want none", pid, got)
		}
	}

	// The app is rewriting the file: the last good read stays.
	write(t, prefsPath, `{"preferences":`)
	if got, ok := r.SectionOf(11); !ok || got.Name != "Waiting" {
		t.Errorf("a half-written file dropped the sections: %+v %v", got, ok)
	}
	// The person moved the session: the next read follows.
	write(t, prefsPath, `{"preferences":{"epitaxyPrefs":{"dframe-group-scopes":{"x":{"groups":[{"id":"cg-next","name":"Next"}],"assignments":{"code:local_a":"cg-next"}}}}}} `)
	if got, ok := r.SectionOf(11); !ok || got.Name != "Next" {
		t.Errorf("after a move SectionOf(11) = %+v %v, want Next", got, ok)
	}
	if _, ok := (*Reader)(nil).SectionOf(11); ok {
		t.Error("a nil reader gave a section")
	}
	if _, ok := New(filepath.Join(dir, "absent.json"), sessions).SectionOf(11); ok {
		t.Error("a missing preferences file gave a section")
	}
}
