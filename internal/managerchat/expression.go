package managerchat

import (
	"context"
	"strings"
	"unicode/utf8"
)

// Only the Work detail display reads this text. History, notifications,
// model selection and receipts continue to consume the original decision.
func (s *Service) displayReply(ctx context.Context, request Request, decision Decision) string {
	if s.config.ExpressionPreferences == nil || request.DetailWorkID == "" || request.AllowDispatch || decision.Kind != ReplyDecision {
		return ""
	}
	pref := s.config.ExpressionPreferences()
	if strings.TrimSpace(pref) == "" || containsPrivateValue(pref) || containsPrivateValue(request.Text) {
		return ""
	}
	input := ReasoningInput{
		Message:      Request{Profile: request.Profile, ModelRole: request.ModelRole, ModelPreset: request.ModelPreset, Model: request.Model, ModelEffort: request.ModelEffort},
		Presentation: &ReplyPresentation{Question: request.Text, Preference: pref, Reply: decision.Reply},
	}
	formatted, err := s.config.Reasoner.Decide(ctx, input)
	reply := strings.TrimSpace(formatted.Reply)
	if err != nil || formatted.Kind != ReplyDecision || reply == "" || utf8.RuneCountInString(reply) > maxMessageRunes || strings.ContainsRune(reply, 0) || containsPrivateValue(reply) {
		return ""
	}
	return reply
}
