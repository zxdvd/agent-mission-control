package managerchat

import (
	"encoding/json"
	"strings"
)

type receiptField struct {
	key, english, chinese string
}

// The submitted body selects which fields to show. Values come exclusively
// from the sanitized response returned by the workspace handler.
func changedFieldsReceipt(current job, operation string, body []byte, result json.RawMessage) string {
	var fields []receiptField
	switch operation {
	case "update_mission":
		fields = []receiptField{{"default_cwd", "Default working directory", "默认工作目录"}}
	case "update_model_settings":
		fields = []receiptField{
			{"guidance", "Model guidance", "模型使用偏好"}, {"presets", "Model presets", "模型预设"},
			{"defaults", "Role defaults", "角色默认预设"}, {"roles", "Custom model purposes", "自定义模型用途"},
		}
	case "update_runtime_concurrency":
		fields = []receiptField{{"work", "Work slots", "普通执行槽"}, {"urgent", "Urgent slots", "紧急执行槽"}}
	default:
		return ""
	}

	var submitted, saved map[string]json.RawMessage
	if json.Unmarshal(body, &submitted) != nil || json.Unmarshal(result, &saved) != nil {
		return ""
	}
	var lines []string
	for _, f := range fields {
		if submitted[f.key] == nil || saved[f.key] == nil {
			continue
		}
		value := string(saved[f.key])
		empty := value == "[]" || value == "{}"
		if strings.HasPrefix(value, `"`) {
			if json.Unmarshal(saved[f.key], &value) != nil {
				continue
			}
			empty = value == ""
		}
		if empty {
			value = localizedDomain(current, "cleared", "已清空")
		}
		if shown := domainDisplay(value, 280); shown != "" {
			lines = append(lines, localizedDomain(current, f.english, f.chinese)+" · "+shown)
		}
	}
	return strings.Join(lines, "\n")
}
