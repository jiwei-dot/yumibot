package control

import (
	"encoding/xml"
	"strings"
)

// Handoff describes the target engine's checkpoint in authoritative thread
// history. Messages are ordered by increasing database ID.
type Handoff struct {
	SessionID      string
	LastSyncedID   int64
	AccountRotated bool
	Messages       []Message
}

type Message struct {
	ID         int64
	Role, Text string
}

// BuildHandoff resumes the target session with just its missing messages.
// Rotation invalidates both the provider session and its checkpoint.
func BuildHandoff(h Handoff, prompt string) (sessionID, input string) {
	if h.AccountRotated {
		h.SessionID = ""
		h.LastSyncedID = 0
	}
	var b strings.Builder
	for _, m := range h.Messages {
		if m.ID <= h.LastSyncedID {
			continue
		}
		if b.Len() == 0 {
			b.WriteString("<context_handoff>\n")
		}
		b.WriteString(`<message role="`)
		xml.EscapeText(&b, []byte(m.Role))
		b.WriteString(`">`)
		xml.EscapeText(&b, []byte(m.Text))
		b.WriteString("</message>\n")
	}
	if b.Len() == 0 {
		return h.SessionID, prompt
	}
	b.WriteString("</context_handoff>\n")
	b.WriteString(prompt)
	return h.SessionID, b.String()
}
