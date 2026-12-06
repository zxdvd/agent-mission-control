package feishu

import (
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

var deliveryURL = regexp.MustCompile(managerchat.DeliveryURLPattern)
var previewBoundary = regexp.MustCompile(deliveryURL.String() + `|\n|[。！？]+|[.!?]+(?:[ \t]+|$)`)

func withDeliveryNext(summary, next string) string {
	if next = strings.TrimSpace(next); next != "" && !strings.Contains(summary, next) {
		return summary + "\n下一步：" + next
	}
	return summary
}

func privateWorkerResult(summary, managerReply, title, cwd string, needsUser bool) string {
	const previewLimit = 480
	var text string
	if reply := strings.TrimSpace(managerReply); reply != "" {
		text = managerchat.DeliveryExcerpt(reply, cwd, previewLimit)
	} else {
		text = workerResultPreview(managerchat.DeliveryText(summary, cwd), previewLimit)
	}
	if needsUser {
		text += "\n待你处理：请查看原卡上的待决定事项。"
	}
	if title = managerchat.DeliveryExcerpt(title, cwd, 72); title != "" {
		text += "\n原工作：" + title
	}
	return text
}

// Prefer the longest complete line or sentence within the budget. URL tokens
// are indivisible, even when there is no earlier line or sentence boundary.
func workerResultPreview(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	end := len(string(runes[:limit]))
	boundary := 0
	for _, loc := range previewBoundary.FindAllStringIndex(text, -1) {
		if loc[0] >= end {
			break
		}
		token := text[loc[0]:loc[1]]
		isURL := strings.HasPrefix(token, "http")
		if loc[1] > end {
			if isURL {
				end = loc[0]
			}
			break
		}
		if !isURL || strings.ContainsAny(token[len(token)-1:], ".!") {
			boundary = loc[1]
		}
	}
	if boundary != 0 {
		end = boundary
	}
	if prefix := strings.TrimSpace(text[:end]); prefix != "" {
		return prefix + "\n…"
	}
	return "…"
}

// Let only parsed HTTP(S) URLs produce card markup. User-authored text stays literal.
func linkedCardText(text string) string {
	var out strings.Builder
	start := 0
	for _, match := range deliveryURL.FindAllStringIndex(text, -1) {
		raw := strings.TrimRight(text[match[0]:match[1]], ".,;!")
		// A Markdown link wrapper is outside the URL. Balanced parentheses belong to it.
		for strings.HasSuffix(raw, ")") && strings.Count(raw, ")") > strings.Count(raw, "(") {
			raw = strings.TrimSuffix(raw, ")")
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.User != nil {
			continue
		}
		out.WriteString(cardLiteral.Replace(text[start:match[0]]))
		label := u.Hostname()
		if last := path.Base(u.Path); last != "." && last != "/" {
			label += "/" + last
		}
		out.WriteString("[" + cardLiteral.Replace(label) + "](" + strings.NewReplacer("(", "%28", ")", "%29").Replace(raw) + ")")
		start = match[0] + len(raw)
	}
	if start == 0 {
		return ""
	}
	out.WriteString(cardLiteral.Replace(text[start:]))
	return out.String()
}

var cardLiteral = strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]", "*", "\\*", "_", "\\_", "`", "\\`", "&", "&amp;", "<", "&lt;", ">", "&gt;")
