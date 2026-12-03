package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const maxAdviceFactBytes = 32 << 10

// An advice preview uses the existing Work Manager without creating a turn.
// Recording a turn would enqueue a Feishu reminder for its reply.
func (s *Service) attentionAdvice(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Revision int64 `json:"expected_revision"`
	}
	if !platform.Decode(w, r, &request) {
		return
	}
	if request.Revision < 1 {
		platform.Error(w, http.StatusBadRequest, "invalid_revision", "请提供当前问题版本。")
		return
	}
	if s.config.Hold || s.config.Reasoner == nil {
		platform.Error(w, http.StatusServiceUnavailable, "chat_unavailable", "Manager 暂时无法给出建议。")
		return
	}
	if !s.preview.TryLock() {
		platform.Error(w, http.StatusTooManyRequests, "preview_busy", "Manager 正在处理另一条建议请求，请稍后再试。")
		return
	}
	defer s.preview.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	id := chi.URLParam(r, "id")
	var work, facts string
	const currentQuestion = ` FROM attentions a JOIN work_items w ON w.id=a.target_id
		WHERE a.id=? AND a.revision=? AND a.target_type='work' AND a.state='open'`
	// Keep all the named choices or decline the preview. Truncated questions can change a decision.
	err := s.db.QueryRowContext(ctx, `SELECT a.target_id,
		CASE WHEN octet_length(a.question)+octet_length(a.context)+octet_length(a.recommendation)+octet_length(a.impact)
			+octet_length(w.title)+octet_length(w.outcome)<=? THEN json_object('question',a.question,'context',a.context,
			'recommendation',a.recommendation,'impact',a.impact,'work_title',w.title,'work_outcome',w.outcome)
		ELSE '' END`+currentQuestion, maxAdviceFactBytes, id, request.Revision).Scan(&work, &facts)
	changed := func() {
		platform.Error(w, http.StatusConflict, "attention_changed", "问题已处理或发生变化，请查看当前记录。")
	}
	if errors.Is(err, sql.ErrNoRows) {
		changed()
		return
	}
	if err != nil {
		chatError(w, err)
		return
	}
	if facts == "" {
		platform.Error(w, http.StatusUnprocessableEntity, "advice_too_long", "本题与工作目标的材料过长，请直接记录你的决定。")
		return
	}
	input := ReasoningInput{
		Message:       Request{DetailWorkID: work, Text: "请根据本题和工作目标给出简短建议和理由。如果题中给出了选项，请比较原有选项。如果依据不足，请说明还需人判断什么。"},
		CurrentWorkID: work,
		CurrentFocus:  &Reference{Kind: "work", ID: work},
		Facts:         json.RawMessage(facts),
	}
	decision, err := s.config.Reasoner.Decide(ctx, input)
	if err != nil || ctx.Err() != nil {
		platform.Error(w, http.StatusServiceUnavailable, "advice_unavailable", "Manager 暂时无法给出建议，可直接记录你的决定。")
		return
	}
	var current bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+currentQuestion+")", id, request.Revision).Scan(&current); err != nil {
		chatError(w, err)
		return
	}
	if !current {
		changed()
		return
	}
	reply := strings.TrimSpace(decision.Reply)
	if (decision.Kind != ReplyDecision && decision.Kind != ClarifyDecision) || reply == "" ||
		utf8.RuneCountInString(reply) > maxMessageRunes || strings.ContainsRune(reply, 0) || containsPrivateValue(reply) {
		platform.Error(w, http.StatusUnprocessableEntity, "no_advice", "Manager 未给出可用的文字建议，请自行判断。")
		return
	}
	platform.JSON(w, http.StatusOK, map[string]any{"attention_id": id, "revision": request.Revision, "reply": reply})
}
