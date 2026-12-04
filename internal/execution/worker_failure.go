package execution

import (
	"strconv"
	"strings"
)

const (
	codexUnsupportedModel     = "Codex: model unsupported by the current provider"
	codexAuthenticationFailed = "Codex: provider authentication failed"
	codexRateLimited          = "Codex: provider rate limit reached"
	codexProviderUnavailable  = "Codex: provider temporarily unavailable"
	codexUnknownFailure       = "Codex: unknown failure"

	dshOutputLimit        = "本轮达到模型输出上限，未完成交付。可缩小任务范围或调整模型输出上限。"
	dshCredentialMissing  = "DSH：请在执行主机上为所选模型的提供方配置认证"
	unconfirmedCompletion = "Process ended without confirmed successful Harness completion"
)

// WorkerFailureReason returns only fixed runtime diagnostics and the optional
// exit code written by observeAttempt. Other Run errors may contain host data.
func WorkerFailureReason(recorded string) string {
	reason, suffix, hasExit := strings.Cut(recorded, " (exit ")
	switch reason {
	case codexUnsupportedModel, codexAuthenticationFailed, codexRateLimited, codexProviderUnavailable, codexUnknownFailure,
		dshOutputLimit, dshCredentialMissing, unconfirmedCompletion:
	default:
		return ""
	}
	if hasExit {
		code, err := strconv.Atoi(strings.TrimSuffix(suffix, ")"))
		if err != nil || suffix != strconv.Itoa(code)+")" {
			return ""
		}
	}
	return recorded
}
