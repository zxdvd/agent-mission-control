package managerchat

import "strings"

func (s *Service) workReplyPreference(request Request) string {
	if s.config.ExpressionPreferences == nil || request.DetailWorkID == "" || request.AllowDispatch || containsPrivateValue(request.Text) {
		return ""
	}
	pref := s.config.ExpressionPreferences()
	if strings.TrimSpace(pref) == "" || containsPrivateValue(pref) {
		return ""
	}
	return pref
}
