package managerchat

import (
	"database/sql"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

func (s *Service) Register(router chi.Router) {
	router.Post("/manager/chat/attentions/{id}/advice", s.attentionAdvice)
	router.Get("/manager/chat", s.history)
	router.Get("/manager/chat/unread", s.unread)
	router.Post("/manager/chat/unread/{id}/read", s.readUnread)
	router.Post("/manager/chat/messages", s.message)
	router.Get("/manager/chat/messages/{id}", s.turn)
	router.Post("/manager/chat/messages/{id}/retry", s.retry)
}

func (s *Service) turn(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	result, err := transaction(ctx, s.db, &sql.TxOptions{ReadOnly: true}, func(tx *sql.Tx) (Turn, error) {
		turn, err := turnByID(ctx, tx, chi.URLParam(r, "id"))
		if err == nil {
			err = attachSettledSummaries(ctx, tx, &turn)
		}
		return turn, err
	})
	if err != nil {
		chatError(w, err)
		return
	}
	platform.JSON(w, http.StatusOK, result)
}

func (s *Service) history(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	limit := 30
	if raw := query.Get("limit"); raw != "" {
		size, err := strconv.Atoi(raw)
		if err != nil || size < 1 || size > 100 {
			platform.Error(w, http.StatusBadRequest, "invalid_limit", "Chat page limit must be from 1 to 100.")
			return
		}
		limit = size
	}
	before := int64(math.MaxInt64)
	if cursor := query.Get("cursor"); cursor != "" {
		sequence, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || sequence < 1 {
			platform.Error(w, http.StatusBadRequest, "invalid_cursor", "Chat history cursor is invalid.")
			return
		}
		before = sequence
	}
	result, err := loadPage(r.Context(), s.db, before, limit, query.Get("detail_work_id"), s.config.ExpressionPreferences != nil && query.Get("include_display") == "true")
	if err != nil {
		chatError(w, err)
		return
	}
	if query.Get("include_facts") == "true" && s.config.LoadFacts != nil &&
		(result.CurrentFocus != nil || result.CurrentWorkID != "" || result.CurrentRunID != "") {
		result.Facts, err = s.config.LoadFacts(r.Context(), s.db, ReasoningInput{
			CurrentFocus: result.CurrentFocus, CurrentWorkID: result.CurrentWorkID, CurrentRunID: result.CurrentRunID,
		})
		if err != nil {
			result.Facts = nil
			result.FactsError = &Failure{Code: "chat_context_unavailable", Message: "Manager could not load current workspace facts."}
		}
	}
	platform.JSON(w, http.StatusOK, result)
}

func (s *Service) message(w http.ResponseWriter, r *http.Request) {
	if s.config.Hold {
		platform.Error(w, http.StatusServiceUnavailable, "chat_held", "Manager chat is held until the restored workspace is confirmed.")
		return
	}
	var request Request
	if !platform.Decode(w, r, &request) {
		return
	}
	request.Text = strings.TrimSpace(request.Text)
	if err := validateRequest(request); err != nil {
		platform.Error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	result, err := receive(r.Context(), s.db, request)
	if err != nil {
		chatError(w, err)
		return
	}
	if result.State == "queued" {
		s.notify()
	}
	platform.JSON(w, http.StatusAccepted, result)
}

func (s *Service) retry(w http.ResponseWriter, r *http.Request) {
	if s.config.Hold {
		platform.Error(w, http.StatusServiceUnavailable, "chat_held", "Manager chat is held until the restored workspace is confirmed.")
		return
	}
	result, err := retry(r.Context(), s.db, chi.URLParam(r, "id"))
	if err != nil {
		chatError(w, err)
		return
	}
	if result.State == "queued" {
		s.notify()
	}
	platform.JSON(w, http.StatusAccepted, result)
}

func validateRequest(request Request) error {
	if request.WakeReviewUntil != "" {
		if request.WakeDelegationRevision == 0 {
			return errors.New("One-time review consent requires an explicit Web delegation wake.")
		}
		if _, err := time.Parse(time.RFC3339Nano, request.WakeReviewUntil); err != nil {
			return errors.New("One-time review consent requires an RFC3339 deadline with a timezone.")
		}
	}
	if request.WakeDelegationRevision != 0 && (request.WakeDelegationRevision < 1 || request.ConfirmTurnID == "" ||
		request.ProjectID == "" || request.DetailWorkID != "" || request.ReplyToTurn != "" ||
		request.StopDelegationRevision != 0 || request.Focus != nil || request.Independent) {
		return errors.New("Waking a delegation requires only its Web acceptance, project and current revision.")
	}
	if request.StopDelegationRevision != 0 && (request.StopDelegationRevision < 1 || request.ConfirmTurnID == "" || request.ProjectID == "" || request.DetailWorkID != "" || request.ReplyToTurn != "") {
		return errors.New("Stopping a delegation requires its Web acceptance, project and current revision.")
	}
	if request.RequirePriorSession && (request.DetailWorkID == "" || !request.AllowDispatch) {
		return errors.New("Requiring a prior Session needs an authorized Work detail dispatch.")
	}
	if request.DetailWorkID != "" {
		if !requestIDPattern.MatchString(request.DetailWorkID) || request.Focus != nil || request.ReplyToTurn != "" || request.ConfirmTurnID != "" || request.Independent {
			return errors.New("Work detail requires one explicit Work ID.")
		}
	} else if request.AllowDispatch {
		return errors.New("Work detail dispatch requires a Work ID.")
	}
	if !requestIDPattern.MatchString(request.RequestID) || containsPrivateValue(request.RequestID) {
		return errors.New("A stable request_id of at most 128 characters is required.")
	}
	if request.ReplyToTurn != "" && (!requestIDPattern.MatchString(request.ReplyToTurn) || containsPrivateValue(request.ReplyToTurn)) {
		return errors.New("Reply requires a saved conversation turn ID.")
	}
	if request.ConfirmTurnID != "" && (!requestIDPattern.MatchString(request.ConfirmTurnID) || containsPrivateValue(request.ConfirmTurnID)) {
		return errors.New("Confirmation requires a saved conversation turn ID.")
	}
	if request.Text == "" || utf8.RuneCountInString(request.Text) > maxMessageRunes || strings.ContainsRune(request.Text, 0) {
		return errors.New("Message text must contain 1 to 8000 characters and no null character.")
	}
	if request.Profile != "" && request.Profile != "codex" && request.Profile != "dsh" {
		return errors.New("Manager profile must be codex or dsh.")
	}
	if request.WorkerProfile != "" && request.WorkerProfile != "codex" && request.WorkerProfile != "dsh" {
		return errors.New("Worker profile must be codex or dsh.")
	}
	for _, option := range []string{request.ProjectID, request.CWD, request.ModelPreset, request.Model, request.ModelEffort, request.ModelReason, request.ModelRole} {
		if len(option) > 4096 || strings.ContainsAny(option, "\r\n\x00") {
			return errors.New("Invalid execution option.")
		}
	}
	if request.Focus != nil && (!requestIDPattern.MatchString(request.Focus.ID) || !requestIDPattern.MatchString(request.Focus.Kind)) {
		return errors.New("Focus requires a record kind and ID.")
	}
	return nil
}

func chatError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errRequestConflict):
		platform.Error(w, http.StatusConflict, "request_conflict", err.Error())
	case errors.Is(err, errCannotRetry):
		platform.Error(w, http.StatusConflict, "retry_conflict", err.Error())
	case errors.Is(err, sql.ErrNoRows):
		platform.Error(w, http.StatusNotFound, "not_found", "Conversation message was not found.")
	default:
		platform.Error(w, http.StatusInternalServerError, "chat_unavailable", "Manager chat could not access the saved conversation.")
	}
}
