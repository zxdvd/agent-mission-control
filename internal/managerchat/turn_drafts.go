package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// Offers live only for the active origin callback. Material and card identity stay in Go.
type turnDrafts struct {
	mu     sync.Mutex
	offers map[string]*offeredDraft
	suffix string
}

type offeredDraft struct {
	item    projectDraft
	once    sync.Once
	receipt string
}

func (d *turnDrafts) offer(ctx context.Context, db *sql.DB) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.offers != nil {
		return d.suffix, nil
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	ids, err := factIDs(ctx, tx, "SELECT id FROM missions m WHERE "+dueDraftProject+" ORDER BY followup_after,id")
	if err != nil {
		return "", err
	}
	offers := make(map[string]*offeredDraft)
	var handles []string
	for _, id := range ids {
		item, err := eligibleDraft(ctx, tx, id, "")
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		handle := platform.ID("DC")
		offers[handle] = &offeredDraft{item: item}
		handles = append(handles, handle)
	}
	if len(handles) > 0 {
		encoded, _ := json.Marshal(map[string][]string{"draft_candidates": handles})
		d.suffix = "\n" + string(encoded)
	}
	d.offers = offers
	return d.suffix, nil
}

func (d *turnDrafts) prepare(ctx context.Context, db *sql.DB, handle string) string {
	d.mu.Lock()
	offered := d.offers[handle]
	d.mu.Unlock()
	if offered == nil {
		return "unavailable"
	}
	offered.once.Do(func() {
		offered.receipt = claimTurnDraft(ctx, db, offered.item)
	})
	return offered.receipt
}

func claimTurnDraft(ctx context.Context, db *sql.DB, offered projectDraft) string {
	item, err := reserveDraft(ctx, db, &offered)
	if err != nil {
		return "unconfirmed"
	}
	if item.work == "" {
		return "unavailable"
	}
	written, err := completeProjectDraft(ctx, db, item, projectDraftReasoner(db))
	if err != nil {
		return "unconfirmed"
	}
	if written {
		return "written"
	}
	return "not_written"
}
