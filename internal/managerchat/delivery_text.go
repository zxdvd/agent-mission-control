package managerchat

import (
	"regexp"
	"strings"
)

// DeliveryURLPattern preserves business links when removing local execution metadata.
const DeliveryURLPattern = `https?://[^\s<>"\x60。，；）]+`

// Use PMC's uppercase prefixes and its session/stage forms. Arbitrary lowercase
// prefixes can be part of business evidence. Retain lowercase Work/Run aliases.
var internalID = regexp.MustCompile(`\b(?:(?i:Work|Run)[ \t]+)?(?:[A-Z]+|Ssn|stage|[wr])_[0-9a-fA-F]{16}\b`)

var (
	deliveryURL    = regexp.MustCompile(DeliveryURLPattern)
	gitRevision    = regexp.MustCompile(`(?i)(?:\b(?:commit(?:[ \t]+sha)?|sha(?:-?1|-?256)?|head)[ \t]*[:=：]?[ \t]*\x60?\b[0-9a-f]{7,64}\b\x60?|\b(?:[a-f0-9]{40}|[a-f0-9]{64})\b)`)
	directoryField = regexp.MustCompile(`(?im)(?:工作目录|工作路径|working directory|workdir|cwd)[ \t]*[:=：][ \t]*(?:启动时使用执行主机的默认目录。|"[^"\n]*"|(?:/|~/|[a-z]:\\)[^\s,;，。；]*|$)`)
	localPath      = regexp.MustCompile(`(?:/(?:workspace|workspaces|home|Users|tmp|private|mnt|opt|srv|var|data)/|~/|[A-Za-z]:\\)[^\s，。；,;)\x60]+`)
)

// Format the delivery copy only. Preserve business references, URLs and list order.
func DeliveryText(value, cwd string) string {
	value = NotificationText(value)
	var out strings.Builder
	clean := func(s string) {
		if len(cwd) > 1 {
			s = strings.ReplaceAll(s, cwd, "")
		}
		s = directoryField.ReplaceAllString(s, "")
		s = internalID.ReplaceAllString(s, "")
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

// Stop after a short preview, keeping a link that crosses the boundary usable.
func DeliveryExcerpt(value, cwd string, limit int) string {
	text := DeliveryText(value, cwd)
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
