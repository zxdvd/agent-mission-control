package managerchat

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/execution"
)

// Only a directory declaration in the current operator message selects a checkout.
// Paths in model-generated instructions, history and evidence are never selections.
var workDirectoryLabel = regexp.MustCompile(`(?i)(?:^|[，,；;！？!?]|\.[ \t]+)[ \t]*(?:绝对工作目录|工作目录|cwd)(?:[ \t]*(?:[:：=]|为|是)[ \t]*|[ \t]+|$)(.*)$`)

func declaredWorkDirectory(text string) (string, bool) {
	var selected, fence string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			if fence == "" {
				fence = line[:3]
			} else if strings.HasPrefix(line, fence) {
				fence = ""
			}
			continue
		}
		if fence != "" || strings.HasPrefix(line, ">") {
			continue
		}
		for _, clause := range strings.Split(line, "。") {
			m := workDirectoryLabel.FindStringSubmatch(strings.TrimSpace(clause))
			if m == nil {
				continue
			}
			dir := strings.TrimSpace(m[1])
			if len(dir) >= 2 && dir[0] == '`' && dir[len(dir)-1] == '`' {
				dir = dir[1 : len(dir)-1]
			}
			if dir != string(filepath.Separator) {
				dir = strings.TrimSuffix(dir, string(filepath.Separator))
			}
			if !filepath.IsAbs(dir) || dir != filepath.Clean(dir) || len(dir) > 4096 || selected != "" && dir != selected {
				return "", false
			}
			selected = dir
		}
	}
	return selected, true
}

func selectWorkDirectory(ctx context.Context, tx *sql.Tx, request *Request, work string) (string, error) {
	selected, valid := declaredWorkDirectory(request.Text)
	if !valid {
		return "请用「工作目录：绝对路径」明确这次执行的唯一目录。本次没有派工。", nil
	}
	if selected == "" {
		return "", nil
	}
	if request.CWD != "" && request.CWD != selected && request.CWD != selected+string(filepath.Separator) {
		return "消息指定的工作目录与当前选定的目录不一致。请核对目录后再派工。", nil
	}
	if request.CWD == "" {
		known, err := execution.RecordedChatDirectory(ctx, tx, selected, request.ProjectID, work)
		if err != nil {
			return "", err
		}
		if !known {
			return "当前范围没有与该路径匹配的项目或本机执行目录记录。请核对工作目录，或在执行选项中明确选择。本次没有派工。", nil
		}
	}
	// Looking up '.' inside the directory also checks host traversal access.
	info, err := os.Stat(selected + string(filepath.Separator) + ".")
	if err != nil || !info.IsDir() {
		return "指定的工作目录在本机不可用。请核对目录后再派工。", nil
	}
	request.CWD = selected
	return "", nil
}

func directoryReceipt(cwd string) string {
	if cwd == "" {
		return "\n工作目录：启动时使用执行主机的默认目录。"
	}
	return "\n工作目录：" + cwd
}
