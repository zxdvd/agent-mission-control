package feishu

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

var (
	// Copy provider links intact, even when their paths or revisions look like local metadata.
	deliveryURL     = regexp.MustCompile(`https?://[^\s<>"\x60。，；）]+`)
	workRunID       = regexp.MustCompile(`(?i)\b(?:(?:Work|Run)[ \t]+)?[WR]_[0-9a-f]{16}\b`)
	gitRevision     = regexp.MustCompile(`(?i)(?:\b(?:commit(?:[ \t]+sha)?|sha(?:-?1|-?256)?|head)[ \t]*[:=：]?[ \t]*\x60?\b[0-9a-f]{7,64}\b\x60?|\b(?:[a-f0-9]{40}|[a-f0-9]{64})\b)`)
	directoryField  = regexp.MustCompile(`(?im)(?:工作目录|工作路径|working directory|workdir|cwd)[ \t]*[:=：][ \t]*(?:启动时使用执行主机的默认目录。|"[^"\n]*"|(?:/|~/|[a-z]:\\)[^\s,;，。；]*|$)`)
	localPath       = regexp.MustCompile(`(?:/(?:workspace|workspaces|home|Users|tmp|private|mnt|opt|srv|var|data)/|~/|[A-Za-z]:\\)[^\s，。；,;)\x60]+`)
	previewBoundary = regexp.MustCompile(deliveryURL.String() + `|[。！？]+|[.!?]+(?:[ \t]+|$)`)
)

// Format the delivery copy only. Preserve business references, URLs and list order.
func deliveryText(value, cwd string) string {
	value = managerchat.NotificationText(value)
	var out strings.Builder
	clean := func(s string) {
		if len(cwd) > 1 {
			s = strings.ReplaceAll(s, cwd, "")
		}
		s = directoryField.ReplaceAllString(s, "")
		s = workRunID.ReplaceAllString(s, "")
		s = gitRevision.ReplaceAllString(s, "")
		s = localPath.ReplaceAllString(s, "")
		s = strings.NewReplacer("；", "；\n", "。", "。\n").Replace(s)
		out.WriteString(s)
	}
	start := 0
	for _, pos := range deliveryURL.FindAllStringIndex(value, -1) {
		clean(value[start:pos[0]])
		out.WriteString(value[pos[0]:pos[1]])
		start = pos[1]
	}
	clean(value[start:])
	lines := make([]string, 0)
	for _, line := range strings.Split(out.String(), "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if strings.Trim(line, " `·-|/,:;.=()[]（），。；：") != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 && strings.TrimSpace(value) != "" {
		return "详情请在工作台查看"
	}
	return strings.Join(lines, "\n")
}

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
	text := deliveryExcerpt(preview, cwd, previewLimit)
	if needsUser {
		text += "\n待你处理：请查看原卡上的待决定事项。"
	}
	if title = deliveryExcerpt(title, cwd, 72); title != "" {
		text += "\n原工作：" + title
	}
	return text
}

// Stop after a short preview, keeping a link that crosses the boundary usable.
func deliveryExcerpt(value, cwd string, limit int) string {
	text := deliveryText(value, cwd)
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	end := len(string(runes[:limit]))
	for _, loc := range deliveryURL.FindAllStringIndex(text, -1) {
		if loc[0] < end && end < loc[1] {
			if loc[1]-loc[0] > 2048 {
				end = loc[0]
			} else {
				end = loc[1]
			}
			break
		}
	}
	return strings.TrimSpace(text[:end]) + "\n…"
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
