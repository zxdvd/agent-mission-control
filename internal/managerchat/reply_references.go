package managerchat

import (
	"encoding/json"
	"slices"
	"sync"
)

// ReplyRefsMigration keeps links with the answer that actually reached the Web conversation.
const ReplyRefsMigration = `-- +goose Up
ALTER TABLE manager_chat_turns ADD COLUMN reply_refs TEXT NOT NULL DEFAULT '[]';
`

// The ACP callback and final decision share only the card identities and labels
// that PMC supplied in this prompt or returned from its scoped read tool.
type turnReplyWorks struct {
	mu    sync.Mutex
	cards map[string]string
}

func newTurnReplyWorks(in ReasoningInput) *turnReplyWorks {
	var facts struct {
		Work []struct {
			ID, Title string
			MissionID string `json:"mission_id"`
		} `json:"work"`
		References messageReferences `json:"message_references"`
		Group      *struct {
			ProjectID string            `json:"project_id"`
			Work      []assignmentMatch `json:"work"`
		} `json:"project_group_sample"`
	}
	works := &turnReplyWorks{cards: make(map[string]string)}
	if json.Unmarshal(in.Facts, &facts) != nil {
		return works
	}
	project := workLookupProject(in)
	for _, w := range facts.Work {
		if project == "" || w.MissionID == project || slices.Contains(facts.References.Found, Reference{Kind: "work", ID: w.ID}) {
			works.cards[w.ID] = w.Title
		}
	}
	if facts.Group != nil && facts.Group.ProjectID == project {
		works.add(facts.Group.Work)
	}
	return works
}

func (w *turnReplyWorks) add(matches []assignmentMatch) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range matches {
		w.cards[m.ID] = m.Title
	}
}

func (w *turnReplyWorks) selectRefs(ids []string) []ActionReference {
	if w == nil || len(ids) == 0 {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var refs []ActionReference
	for _, id := range ids {
		if title := w.cards[id]; title != "" {
			refs = addActionReference(refs, ActionReference{Kind: "work", ID: id, Label: NotificationExcerpt(title, 160)})
			if len(refs) == contextReferenceLimit {
				break
			}
		}
	}
	return refs
}
