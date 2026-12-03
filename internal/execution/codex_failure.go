package execution

import (
	"encoding/json"
	"regexp"
	"strings"
)

var unsupportedAccountModel = regexp.MustCompile(`^The '[^'\r\n]+' model is not supported when using Codex with a ChatGPT account\.$`)

func codexFailureReason(raw json.RawMessage) string {
	const (
		unsupported = "Codex: model unsupported by the current provider"
		auth        = "Codex: provider authentication failed"
		limit       = "Codex: provider rate limit reached"
		unavailable = "Codex: provider temporarily unavailable"
		unknown     = "Codex: unknown failure"
	)
	var failure struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &failure) != nil {
		return unknown
	}
	message := failure.Message
	var body struct {
		Detail string `json:"detail"`
		Error  struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(message), &body) == nil && failure.Code == "" {
		failure.Code = body.Error.Code
	}
	switch failure.Code {
	case "unsupported_model":
		return unsupported
	case "invalid_api_key":
		return auth
	case "rate_limit_exceeded":
		return limit
	case "service_unavailable":
		return unavailable
	}
	switch {
	case unsupportedAccountModel.MatchString(body.Detail), unsupportedAccountModel.MatchString(body.Error.Message), unsupportedAccountModel.MatchString(message):
		return unsupported
	case strings.HasPrefix(message, "unexpected status 401 Unauthorized:"):
		return auth
	case strings.HasPrefix(message, "unexpected status 429 Too Many Requests:"), message == "exceeded retry limit, last status: 429 Too Many Requests":
		return limit
	case strings.HasPrefix(message, "unexpected status 502 Bad Gateway:"),
		strings.HasPrefix(message, "unexpected status 503 Service Unavailable:"),
		strings.HasPrefix(message, "unexpected status 504 Gateway Timeout:"):
		return unavailable
	default:
		return unknown
	}
}
