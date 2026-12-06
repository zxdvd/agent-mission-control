package feishu

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

var deliveryURL = regexp.MustCompile(managerchat.DeliveryURLPattern)
var previewBoundary = regexp.MustCompile(deliveryURL.String() + `|[。！？]+|[.!?]+(?:[ \t]+|$)`)

func withDeliveryNext(summary, next string) string {
	if next = strings.TrimSpace(next); next != "" && !strings.Contains(summary, next) {
		return summary + "\n下一步：" + next
	}
	return summary
}

func privateWorkerResult(summary, managerReply, title, cwd string, needsUser bool) string {
	const previewLimit = 480
	preview := strings.TrimSpace(managerReply)
	if preview == "" {
		preview, _, _ = strings.Cut(strings.TrimSpace(summary), "\n")
		if utf8.RuneCountInString(preview) > previewLimit {
			for _, loc := range previewBoundary.FindAllStringIndex(preview, -1) {
				token := preview[loc[0]:loc[1]]
				// Keep URLs together, including a link at the end of a sentence.
				if !strings.HasPrefix(token, "http") || strings.ContainsAny(token[len(token)-1:], ".!") {
					preview = preview[:loc[1]]
					break
				}
			}
		}
	}
	text := managerchat.DeliveryExcerpt(preview, cwd, previewLimit)
	if needsUser {
		text += "\n待你处理：请查看原卡上的待决定事项。"
	}
	if title = managerchat.DeliveryExcerpt(title, cwd, 72); title != "" {
		text += "\n原工作：" + title
	}
	return text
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
