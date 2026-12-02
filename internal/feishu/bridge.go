package feishu

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type Transport interface {
	AppID() string
	Start(context.Context, func(context.Context, IncomingMessage) error) <-chan struct{}
	Reply(ctx context.Context, originalMessageID, text, uuid string) (string, error)
	React(ctx context.Context, originalMessageID, emoji string) error
	SendCard(ctx context.Context, chatID, content, uuid string) (string, error)
}

// Bridge accepts events from the configured Feishu app only. The admin API
// is mounted within the application's protected local API.
type Bridge struct {
	db          *sql.DB
	transport   Transport
	appID       string
	configErr   string
	reaction    string
	delivery    sync.Mutex
	lastMessage atomic.Int64
}

func New(db *sql.DB, transport Transport) *Bridge {
	b := &Bridge{db: db, transport: transport}
	if transport != nil {
		b.appID = strings.TrimSpace(transport.AppID())
	}
	return b
}

// SetConfigError accepts an operator-safe static configuration message.
func (b *Bridge) SetConfigError(err error) {
	if err != nil {
		b.configErr = err.Error()
	}
}

// SetAcknowledgment enables an optional acceptance reaction before Start.
func (b *Bridge) SetAcknowledgment(emoji string) {
	b.reaction = strings.TrimSpace(emoji)
}

func (b *Bridge) enabled() bool { return b.transport != nil && b.appID != "" }

const timeLayout = "2006-01-02T15:04:05.000000000Z"

func stamp(t time.Time) string { return t.UTC().Format(timeLayout) }

func keyDigest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func pairCode() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw[:]), nil
}

type binding struct {
	ID        string `json:"id"`
	ChatType  string `json:"chat_type"`
	Label     string `json:"label"`
	Profile   string `json:"profile"`
	CWD       string `json:"cwd,omitempty"`
	Digest    bool   `json:"digest"`
	Enabled   bool   `json:"enabled"`
	Revision  int    `json:"revision"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

const bindingColumns = "id,chat_type,label,profile,cwd,enabled,revision,created_at,updated_at,(digest_since<>'')"

type scanner interface{ Scan(...any) error }

func scanBinding(s scanner) (binding, error) {
	var v binding
	err := s.Scan(&v.ID, &v.ChatType, &v.Label, &v.Profile, &v.CWD, &v.Enabled, &v.Revision, &v.CreatedAt, &v.UpdatedAt, &v.Digest)
	return v, err
}

func inTx[T any](ctx context.Context, db *sql.DB, use func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	result, err := use(tx)
	if err != nil {
		return zero, err
	}
	return result, tx.Commit()
}

func addressedPair(text string) (string, bool) {
	f := strings.Fields(text)
	if len(f) < 2 || f[0] != "/pmc" || f[1] != "pair" {
		return "", false
	}
	if len(f) != 3 || len(f[2]) != 13 {
		return "", true
	}
	return strings.ToUpper(f[2]), true
}

const maxInput = 64 << 10

// Receive acknowledges transport delivery only after binding or accepting the
// business input durably. Unbound chats and duplicate deliveries are no-ops.
func (b *Bridge) Receive(ctx context.Context, msg IncomingMessage) error {
	if !b.enabled() || (msg.AppID != "" && msg.AppID != b.appID) || msg.SenderType != "user" || msg.SenderID == "" ||
		msg.ID == "" || msg.ChatID == "" || (msg.ChatType != "group" && msg.ChatType != "p2p") ||
		(msg.MessageType != "text" && msg.MessageType != "post") || len(msg.Text) > maxInput || !utf8.ValidString(msg.Text) {
		return nil
	}
	text := strings.TrimSpace(msg.Text)
	if code, _ := addressedPair(text); msg.MessageType == "post" && code == "" {
		return nil
	}
	if text == "" {
		return nil
	}
	// Show only the fact of receipt, even when the chat is not paired.
	nowReceived := time.Now().UnixNano()
	for previous := b.lastMessage.Load(); previous < nowReceived; previous = b.lastMessage.Load() {
		if b.lastMessage.CompareAndSwap(previous, nowReceived) {
			break
		}
	}
	v, err := inTx(ctx, b.db, func(tx *sql.Tx) (string, error) {
		var existing int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM feishu_inbox WHERE app_id=? AND message_id=?", b.appID, msg.ID).Scan(&existing); err != nil || existing != 0 {
			return "", err
		}
		current, err := scanBinding(tx.QueryRowContext(ctx, "SELECT "+bindingColumns+" FROM feishu_bindings WHERE app_id=? AND chat_id=? AND unbound_at=''", b.appID, msg.ChatID))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		now := stamp(time.Now())
		if code, pair := addressedPair(text); pair {
			if code == "" || current.ID != "" {
				return "", nil
			}
			return "", b.acceptPair(ctx, tx, msg, code, now)
		}
		if current.ID == "" || current.ChatType != msg.ChatType {
			return "", nil
		}
		if !current.Enabled {
			// Keep only a delivery marker for a formerly authorized chat, so
			// a paused message cannot become a fresh request on redelivery.
			_, err := tx.ExecContext(ctx, `INSERT INTO feishu_inbox(app_id,message_id,binding_id,received_at,delivery_revoked_at)
				VALUES(?,?,?,?,?)`, b.appID, msg.ID, current.ID, now, now)
			return "", err
		}
		if !msg.CreatedAt.IsZero() {
			enabledAt, err := time.Parse(timeLayout, current.UpdatedAt)
			if err != nil {
				return "", err
			}
			if msg.CreatedAt.Truncate(time.Millisecond).Before(enabledAt.Truncate(time.Millisecond)) {
				return "", nil
			}
		}
		if msg.ParentID != "" || msg.RootID != "" {
			handled, err := b.receiveDigestReply(ctx, tx, current, msg, now)
			if handled || err != nil {
				return "", err
			}
		}
		if msg.ChatType == "p2p" {
			return current.ID, b.receivePrivate(ctx, tx, current, msg, now)
		}
		id := "feishu:" + keyDigest(b.appID+"\x00"+msg.ID)
		_, pending, err := execution.DispatchManagerMessage(ctx, tx, current.ID, execution.Dispatch{
			Profile: current.Profile, CWD: current.CWD, Prompt: msg.Text, RequestID: id,
		})
		if err != nil {
			return "", err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO feishu_inbox(app_id,message_id,binding_id,pending_id,received_at) VALUES(?,?,?,?,?)", b.appID, msg.ID, current.ID, pending, now)
		return current.ID, err
	})
	if err != nil || v == "" || b.reaction == "" {
		return err
	}
	b.delivery.Lock()
	defer b.delivery.Unlock()
	var active bool
	if err := b.db.QueryRowContext(ctx, "SELECT enabled AND unbound_at='' FROM feishu_bindings WHERE id=?", v).Scan(&active); err == nil && active {
		call, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := b.transport.React(call, msg.ID, b.reaction); err != nil {
			slog.Warn("Feishu acceptance reaction unavailable")
		}
	}
	return nil
}

func (b *Bridge) acceptPair(ctx context.Context, tx *sql.Tx, msg IncomingMessage, code, now string) error {
	digest := keyDigest(code)
	var label, profile, cwd string
	err := tx.QueryRowContext(ctx, `SELECT label,profile,cwd FROM feishu_pairings WHERE app_id=? AND code_hash=? AND expires_at>? AND used_at='' AND revoked_at=''`, b.appID, digest, now).Scan(&label, &profile, &cwd)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	id := platform.ID("F")
	if _, err := tx.ExecContext(ctx, "UPDATE feishu_pairings SET used_at=? WHERE code_hash=?", now, digest); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO feishu_bindings(id,app_id,chat_id,chat_type,label,profile,cwd,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`, id, b.appID, msg.ChatID, msg.ChatType, label, profile, cwd, now, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO feishu_inbox(app_id,message_id,binding_id,received_at) VALUES(?,?,?,?)", b.appID, msg.ID, id, now); err != nil {
		return err
	}
	return b.addReply(ctx, tx, msg.ID, "pair", "此会话已连接到 PMC Manager。", now)
}
