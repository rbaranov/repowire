package hub

import (
	"github.com/repowire/repowire/daemon-go/claudeapp"
	"github.com/repowire/repowire/daemon-go/proto"
)

// PeerSection is the group a person filed a session under in its runtime's
// own UI: its id there, its name, and its place among the groups.
type PeerSection struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Order int    `json:"order"`
}

// SectionSource says which section an agent process's session is filed in.
// The Claude desktop app's sidebar is one (claudeapp.Reader).
type SectionSource interface {
	SectionOf(agentPID int) (claudeapp.Section, bool)
}

// SetSectionSource makes GET /peers carry each peer's section. nil turns it off.
func (h *Hub) SetSectionSource(source SectionSource) { h.sections = source }

func (h *Hub) sectionOf(p *proto.Peer) *PeerSection {
	if h.sections == nil || p == nil || p.AgentPID == nil || p.Backend != proto.AgentClaudeCode {
		return nil
	}
	section, ok := h.sections.SectionOf(*p.AgentPID)
	if !ok {
		return nil
	}
	return &PeerSection{ID: section.ID, Name: section.Name, Order: section.Order}
}
