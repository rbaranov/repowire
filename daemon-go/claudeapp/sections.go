// Package claudeapp reads how the Claude desktop app files Claude Code
// sessions in its sidebar: the sections a person made there and which session
// sits in which. It only reads; the app is the one writer of its files.
//
// The preferences file is the app's own and its layout is not a contract.
// Every read is defensive: an unknown shape gives no sections, and the last
// good read is kept while the file is being rewritten.
package claudeapp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Section is one sidebar section a person made.
type Section struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Order int    `json:"order"`
}

// Reader answers which section a Claude Code process's session is filed in.
type Reader struct {
	prefsPath   string
	sessionsDir string

	mu       sync.Mutex
	modTime  time.Time
	size     int64
	sections map[string]Section // by section id
	assigned map[string]string  // app session id -> section id
}

// Default reads the app's files where it keeps them for this user, or nil
// when the locations cannot be worked out.
func Default() *Reader {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return nil
	}
	sessions := os.Getenv("CLAUDE_CONFIG_DIR")
	if sessions == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		sessions = filepath.Join(home, ".claude")
	}
	return New(filepath.Join(configDir, "Claude", "claude_desktop_config.json"), filepath.Join(sessions, "sessions"))
}

// New reads the given preferences file and Claude Code session records.
func New(prefsPath, sessionsDir string) *Reader {
	return &Reader{prefsPath: prefsPath, sessionsDir: sessionsDir}
}

// SectionOf is the section the session of the Claude Code process pid is
// filed in. False when the process is not an app session, or is in none.
func (r *Reader) SectionOf(pid int) (Section, bool) {
	if r == nil || pid <= 0 {
		return Section{}, false
	}
	host := r.hostSession(pid)
	if host == "" {
		return Section{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refreshLocked()
	section, ok := r.sections[r.assigned[host]]
	return section, ok
}

// hostSession is the app's id for the session Claude Code process pid runs,
// from the record Claude Code keeps per process.
func (r *Reader) hostSession(pid int) string {
	raw, err := os.ReadFile(filepath.Join(r.sessionsDir, strconv.Itoa(pid)+".json"))
	if err != nil {
		return ""
	}
	var record struct {
		PID  int    `json:"pid"`
		Host string `json:"hostSessionId"`
	}
	if json.Unmarshal(raw, &record) != nil || record.PID != pid {
		return ""
	}
	return record.Host
}

// refreshLocked re-reads the preferences when the file changed. A read that
// fails (the app is mid-write) keeps what the last good one gave.
func (r *Reader) refreshLocked() {
	info, err := os.Stat(r.prefsPath)
	if err != nil {
		return
	}
	if r.sections != nil && info.ModTime().Equal(r.modTime) && info.Size() == r.size {
		return
	}
	raw, err := os.ReadFile(r.prefsPath)
	if err != nil {
		return
	}
	sections, assigned, ok := parse(raw)
	if !ok {
		return
	}
	r.modTime, r.size, r.sections, r.assigned = info.ModTime(), info.Size(), sections, assigned
}

// parse pulls the sections and the session assignments out of the
// preferences. Both live under per-account scopes whose depth is not fixed,
// so they are found by shape: an object holding "groups" and "assignments",
// and one holding a "sections" list that gives the order.
func parse(raw []byte) (map[string]Section, map[string]string, bool) {
	var file struct {
		Preferences struct {
			Prefs map[string]json.RawMessage `json:"epitaxyPrefs"`
		} `json:"preferences"`
	}
	if json.Unmarshal(raw, &file) != nil {
		return nil, nil, false
	}
	sections, assigned := map[string]Section{}, map[string]string{}
	var scopes any
	if json.Unmarshal(file.Preferences.Prefs["dframe-group-scopes"], &scopes) == nil {
		walk(scopes, 0, func(node map[string]any) bool {
			groups, isGroups := node["groups"].([]any)
			assignments, isAssigned := node["assignments"].(map[string]any)
			if !isGroups || !isAssigned {
				return false
			}
			for _, item := range groups {
				group, _ := item.(map[string]any)
				id, _ := group["id"].(string)
				name, _ := group["name"].(string)
				if id != "" && name != "" {
					sections[id] = Section{ID: id, Name: name, Order: len(sections)}
				}
			}
			for key, value := range assignments {
				// Keys read "<mode>:<app session id>".
				if id, _ := value.(string); id != "" {
					assigned[afterColon(key)] = id
				}
			}
			return true
		})
	}
	var ordered any
	if json.Unmarshal(file.Preferences.Prefs["dframe-code-sections"], &ordered) == nil {
		walk(ordered, 0, func(node map[string]any) bool {
			list, ok := node["sections"].([]any)
			if !ok {
				return false
			}
			for _, item := range list {
				entry, _ := item.(map[string]any)
				id, _ := entry["id"].(string)
				order, isNumber := entry["order"].(float64)
				if section, known := sections[id]; known && isNumber {
					section.Order = int(order)
					sections[id] = section
				}
			}
			return true
		})
	}
	return sections, assigned, true
}

// walk visits the objects under node, a few levels deep, until visit takes one.
func walk(node any, depth int, visit func(map[string]any) bool) {
	object, ok := node.(map[string]any)
	if !ok || depth > 4 || visit(object) {
		return
	}
	for _, child := range object {
		walk(child, depth+1, visit)
	}
}

func afterColon(key string) string {
	for i := 0; i < len(key); i++ {
		if key[i] == ':' {
			return key[i+1:]
		}
	}
	return key
}
