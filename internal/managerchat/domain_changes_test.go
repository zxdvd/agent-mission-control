package managerchat

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestChangedFieldsReceiptUsesSavedValues(t *testing.T) {
	current := job{Request: Request{Text: "保存设置"}}
	cases := []struct{ name, body, result, want string }{
		{"update_mission", `{"default_cwd":"/tmp/draft"}`, `{"default_cwd":"/srv/licode"}`, "默认工作目录 · /srv/licode"},
		{"update_mission", `{"default_cwd":""}`, `{"default_cwd":""}`, "默认工作目录 · 已清空"},
		{"update_model_settings", `{"guidance":"test"}`, `{"guidance":"日常用 ab","presets":[]}`, "模型使用偏好 · 日常用 ab"},
		{"update_model_settings", `{"guidance":"test"}`, `{"guidance":"[]"}`, "模型使用偏好 · []"},
		{"update_runtime_concurrency", `{"urgent":1}`, `{"work":5,"urgent":2}`, "紧急执行槽 · 2"},
		{"update_model_settings", `{"presets":[]}`, `{"guidance":"未更改"}`, ""},
	}
	for _, tc := range cases {
		got := changedFieldsReceipt(current, tc.name, []byte(tc.body), json.RawMessage(tc.result))
		if strings.TrimSpace(got) != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
