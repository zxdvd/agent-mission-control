package managerchat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

var privateValuePattern = regexp.MustCompile(`(?i)(-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:sk-(?:proj-|svcacct-)?|gh[pousr]_|glpat-|xox[baprs]-)[A-Za-z0-9_-]{12,}\b|\bBearer\s+[A-Za-z0-9._~-]{8,}|://[^/\s"']+@|[?&](?:access_token|token|api_key|signature)=[^&\s"']+|(?:app[_ -]?secret|client[_ -]?secret|access[_ -]?token|api[_ -]?(?:key|token)|password|passwd|private[_ -]?key|pairing[_ -]?code|应用密钥|访问令牌|配对码|密码)(?:["']?\s*(?:[:=：]|\bis\b|\bto\b|为|是)\s*["']?)[^\s,"'}，。]{4,})`)

func containsPrivateValue(value string) bool {
	return privateValuePattern.MatchString(value) || managerops.ContainsPrivateText(value)
}

func requestSecureForm(request Request) string {
	values := []string{request.Text, request.ProjectID, request.CWD, request.ModelRole, request.ModelPreset, request.Model, request.ModelEffort, request.ModelReason}
	if request.Focus != nil {
		values = append(values, request.Focus.ID)
	}
	found := false
	for _, value := range values {
		if containsPrivateValue(value) {
			found = true
			break
		}
	}
	if !found {
		return ""
	}
	lower := strings.ToLower(request.Text)
	switch {
	case strings.Contains(lower, "pairing") || strings.Contains(lower, "配对"):
		return managerops.SecureFeishuPairing
	case strings.Contains(lower, "feishu") || strings.Contains(lower, "app_secret") || strings.Contains(lower, "app secret") || strings.Contains(lower, "飞书") || strings.Contains(lower, "应用密钥"):
		return managerops.SecureFeishuSettings
	case strings.Contains(lower, "gitlab") || strings.Contains(lower, "gerrit") || strings.Contains(lower, "scm") || strings.Contains(lower, "glpat-"):
		return managerops.SecureSCMSettings
	default:
		return "api-token"
	}
}

func privateDomainCall(call managerops.Input) bool {
	for _, values := range []map[string]string{call.Path, call.Query} {
		for _, value := range values {
			if containsPrivateValue(value) {
				return true
			}
		}
	}
	var body any
	return json.Unmarshal(call.Body, &body) == nil && filterPrivateJSON(&body)
}

// filterPrivateJSON removes credential-bearing prose that is not a structured
// secret field. It also checks decoded text rather than its JSON wire escapes.
func filterPrivateJSON(value *any) bool {
	found := false
	switch node := (*value).(type) {
	case string:
		if containsPrivateValue(node) {
			*value = "[credential removed]"
			return true
		}
	case []any:
		for i := range node {
			found = filterPrivateJSON(&node[i]) || found
		}
	case map[string]any:
		for name, child := range node {
			if containsPrivateValue(name) {
				delete(node, name)
				found = true
			} else if filterPrivateJSON(&child) {
				node[name] = child
				found = true
			}
		}
	}
	return found
}

func filterPrivateResult(raw json.RawMessage) json.RawMessage {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return nil
	}
	if !filterPrivateJSON(&value) {
		return raw
	}
	sanitized, _ := json.Marshal(value)
	return sanitized
}

func localizedDomain(current job, english, chinese string) string {
	for _, value := range current.Request.Text {
		if unicode.Is(unicode.Han, value) {
			return chinese
		}
	}
	return english
}

func handoffDomainReply(current job, form string) string {
	switch form {
	case managerops.SecureSCMSettings:
		return localizedDomain(current, "Open the SCM settings form to enter a connection destination or credentials there.", "请打开 SCM 设置，在表单中填写连接地址或凭据。")
	case managerops.SecureFeishuSettings:
		return localizedDomain(current, "Open Feishu settings to enter the App Secret in its credential field.", "请打开飞书设置，在专用字段中输入 App Secret。")
	case managerops.SecureFeishuPairing:
		return localizedDomain(current, "Generate the one-time pairing code in the Feishu pairing form.", "请在飞书配对表单中生成一次性配对码。")
	case "api-token":
		return localizedDomain(current, "Use the browser’s API token form to enter the credential.", "请在浏览器的 API 令牌表单里填写凭据。")
	default:
		return localizedDomain(current, "Complete this operation in its private Web form.", "请在对应的网页表单中完成此操作。")
	}
}

func unknownDomainReply(current job, action ActionReceipt) string {
	return localizedDomain(current,
		"PMC could not verify the outcome of this operation. Check the current state before requesting it again.",
		"PMC 无法核实这项操作的结果。请先查看当前状态，再决定是否重新提出请求。") + domainTargetList(action.Refs)
}

func previewDomainReply(current job, action ActionReceipt, call managerops.Input, withdrawMergeFollowup string) string {
	var english, chinese string
	switch action.Name {
	case "create_run":
		english = "Authorize this project Manager to keep working across turns under the following instruction? Results stay on the original Work and Web delegation.\n" + current.Request.Text
		chinese = "允许此项目 Manager 按以下原指令跨回合持续推进？结果保存在原卡和原 Web 委托。\n" + current.Request.Text
		var d execution.Dispatch
		if action.ProjectReviewPolicy == execution.ProjectPurposeReviewPolicy && json.Unmarshal(call.Body, &d) == nil && d.ReviewUntil != "" {
			english += "\nAllow the Manager to schedule purposeful one-time offline reviews of specific conditions within this approved scope, even without a new delivery, until " + d.ReviewUntil + "?"
			chinese += "\n允许 Manager 在本次授权内为明确条件安排一次性离线复查，即使没有新交付，截止 " + d.ReviewUntil + "？"
		}

	case "cancel_run":
		english, chinese = "Cancel this queued run or stop its active attempt?", "确认取消这条排队记录，或停止仍在执行的任务？"
	case "reconcile_run":
		english, chinese = "Confirm only after you verify that the previous runtime attempt has stopped.", "请先确认上一次运行确实已停止，再提交核对结果。"
		var body struct {
			Retry                bool
			KeepScheduleID       string `json:"keep_schedule_id"`
			KeepScheduleRevision int    `json:"keep_schedule_revision"`
		}
		if json.Unmarshal(call.Body, &body) == nil && body.Retry {
			english += " This will also requeue the unprocessed input."
			chinese += " 确认后也会将未处理的输入重新入队。"
		} else if body.KeepScheduleID != "" {
			english += fmt.Sprintf(" Keep schedule %s at revision %d and park the original inputs.", body.KeepScheduleID, body.KeepScheduleRevision)
			chinese += fmt.Sprintf(" 保留安排 %s（版本 %d），并停放原执行的输入。", body.KeepScheduleID, body.KeepScheduleRevision)
		}
	case "cancel_schedule":
		english, chinese = "Cancel this schedule and prevent future dispatches?", "确认取消这项安排并停止后续调度？"
		switch withdrawMergeFollowup {
		case "GitLab MR":
			english, chinese = "Withdraw the queued GitLab merge check?", "确认撤销已入队的 GitLab 合入核对？"
		case "Gerrit CR":
			english, chinese = "Withdraw the queued Gerrit CR merge check?", "确认撤销已入队的 Gerrit CR 合入核对？"
		}
	case "remove_feishu_binding":
		english, chinese = "Permanently unlink this Feishu conversation?", "确认永久解除这个飞书会话绑定？"
	case "reset_feishu_settings":
		english, chinese = "Clear the saved Feishu settings, including the stored App Secret?", "确认清除已保存的飞书设置和 App Secret？"
	case "reset_scm_settings":
		english, chinese = "Clear the saved SCM settings and use the server environment after restart?", "确认清除已保存的 SCM 设置，并在重启后使用服务器环境变量？"
	case "batch_update_artifacts":
		english, chinese = "Confirm enabling continuous follow-up on these selected artifacts?", "确认对以下选中的产物启用持续跟进？"
	case "remove_work_dependency":
		english, chinese = "Remove this dependency from the work item?", "确认解除这项工作的依赖关系？"
	case "unlink_work_artifact":
		english, chinese = "Unlink this artifact from the work item?", "确认解除这项工作与产物的关联？"
	default:
		english, chinese = "Confirm this change?", "请确认是否执行以下修改。"
		if call.Body != nil {
			var body map[string]any
			if json.Unmarshal(call.Body, &body) == nil {
				for _, key := range []string{"status", "state"} {
					if state, ok := body[key].(string); ok {
						english += " New status: " + state + "."
						chinese += " 状态将变为 " + state + "。"
					}
				}
			}
		}
	}
	return localizedDomain(current, english, chinese) + domainTargetList(action.Refs)
}

func domainTargetList(refs []ActionReference) string {
	if len(refs) == 0 {
		return ""
	}
	var details strings.Builder
	for _, ref := range refs[:min(8, len(refs))] {
		details.WriteString("\n- ")
		details.WriteString(domainReferenceText(ref))
	}
	return details.String()
}

func domainHTTPError(operation managerops.Operation, data []byte) (string, string) {
	var value struct{ Error Failure }
	if err := json.Unmarshal(data, &value); err != nil || !requestIDPattern.MatchString(value.Error.Code) {
		return "", ""
	}
	message := ""
	if !strings.Contains(operation.Route, "/settings/") && !strings.HasPrefix(operation.Route, "/feishu/") && !strings.HasPrefix(operation.Route, "/runs/") {
		message = domainDisplay(value.Error.Message, 280)
	}
	return value.Error.Code, message
}

// NotificationText applies the notification credential filter while preserving paragraphs and links.
func NotificationText(value string) string {
	if containsPrivateValue(value) {
		return "详情请在工作台查看"
	}
	return value
}

// NotificationExcerpt applies the same credential filtering as Web Manager receipts.
func NotificationExcerpt(value string, limit int) string {
	text := domainDisplay(value, limit)
	if text == "" && strings.TrimSpace(value) != "" {
		return "详情请在工作台查看"
	}
	return text
}

func domainDisplay(value string, limit int) string {
	if containsPrivateValue(value) {
		return ""
	}
	value = strings.Join(strings.Fields(value), " ")
	if runes := []rune(value); len(runes) > limit {
		value = string(runes[:limit]) + "…"
	}
	return value
}

func collectDomainResultReferences(operation managerops.Operation, data json.RawMessage, refs []ActionReference) []ActionReference {
	var value any
	if len(data) == 0 || json.Unmarshal(data, &value) != nil {
		return refs
	}
	var collect func(any, string)
	collect = func(item any, kind string) {
		if len(refs) >= 12 {
			return
		}
		switch item := item.(type) {
		case []any:
			for _, row := range item[:min(12, len(item))] {
				collect(row, kind)
			}
		case map[string]any:
			id, _ := item["id"].(string)
			if recordKind, _ := item["kind"].(string); operation.Name == "search" && recordKind != "" {
				kind = recordKind
			}
			if kind == "mission" && item["kind"] == "project" {
				kind = "project"
			}
			if _, known := domainRecords[kind]; known && requestIDPattern.MatchString(id) {
				refs = addActionReference(refs, ActionReference{Kind: kind, ID: id, Label: domainRecordLabel(item)})
			}
			for _, key := range []string{"items", "data", "run", "schedule", "attention", "mission", "plan", "work", "artifact", "verification", "update"} {
				if nested, ok := item[key]; ok {
					childKind := key
					if key == "items" || key == "data" {
						childKind = kind
					}
					collect(nested, childKind)
				}
			}
		}
	}
	collect(value, domainResponseKind(operation.Route))
	return refs
}

func domainResponseKind(route string) string {
	if strings.HasPrefix(route, "/missions/{id}/work-groups") {
		return "" // Categories have no standalone mission detail.
	}
	switch strings.Split(strings.TrimPrefix(route, "/"), "/")[0] {
	case "missions":
		return "mission"
	case "plans":
		if strings.Contains(route, "/entries") {
			return "plan_entry"
		}
		return "plan"
	case "work":
		return "work"
	case "artifacts", "delivery":
		return "artifact"
	case "verifications":
		return "verification"
	case "attentions":
		return "attention"
	case "updates", "highlights":
		return "update"
	case "schedules":
		return "schedule"
	case "runs":
		return "run"
	case "sessions":
		return "session"
	case "pending", "events":
		return strings.TrimSuffix(strings.TrimPrefix(route, "/"), "s")
	}
	return ""
}

func domainRecordLabel(row map[string]any) string {
	for _, key := range []string{"title", "label", "question", "prompt", "summary", "provider", "target", "kind"} {
		if value, ok := row[key].(string); ok && value != "" {
			return domainDisplay(value, 160)
		}
	}
	return ""
}

func summarizeDomain(current job, action ActionReceipt, operation managerops.Operation, data json.RawMessage, truncated bool) string {
	if truncated {
		return localizedDomain(current, "PMC returned a large result. Narrow the request or open the relevant record to inspect it.", "查询结果超过可读取的大小，本次无法核实完整结果。可缩小查询范围或打开对应记录。") + domainTargetList(action.Refs)
	}
	var payload any
	_ = json.Unmarshal(data, &payload)
	intro := localizedDomain(current, "PMC completed the requested operation.", "PMC 已完成所请求的操作。")
	if operation.Method == http.MethodGet {
		intro = localizedDomain(current, "Here’s the current PMC result.", "以下是 PMC 的当前查询结果。")
	}
	switch operation.Name {
	case "get_group_plan", "save_group_plan":
		return groupPlanReceipt(current, data)
	case "get_work":
		var work struct{ ID, Title, Outcome string }
		if json.Unmarshal(data, &work) == nil && work.ID != "" {
			title := receiptLink(work.Title, "#/manager/work/"+work.ID)
			if outcome := domainDisplay(work.Outcome, 600); outcome != "" {
				return title + "\n\n" + outcome
			}
			return title
		}
	case "get_schedule", "list_schedules":
		items, row := domainResultRows(payload)
		if len(items) == 1 {
			row, _ = items[0].(map[string]any)
		}
		if timing, _ := row["timing_kind"].(string); (len(items) == 1 || items == nil) && mergeWaitChange(timing) != "" {
			return domainResultLine(current, row)
		}
	case "move_work_group":
		var moved struct {
			ID    string
			Title string
			Path  []string `json:"group_path"`
		}
		if json.Unmarshal(data, &moved) == nil && moved.ID != "" && moved.Path != nil {
			location := strings.Join(moved.Path, " → ")
			if location == "" {
				location = localizedDomain(current, "project root", "项目直属")
			}
			return localizedDomain(current, fmt.Sprintf("%s (%s) is now under %s.", moved.Title, moved.ID, location),
				fmt.Sprintf("「%s」(%s) 的归属已保存为 %s。", moved.Title, moved.ID, location))
		}
	case "create_schedule":
		row, _ := payload.(map[string]any)
		if row["review_by"] == "origin_manager" {
			return localizedDomain(current, fmt.Sprintf("This Manager will review Work %v at %v (schedule %v).", row["target"], row["next_due_at"], row["id"]), fmt.Sprintf("已约定由本 Manager 于 %v 复查原卡 %v（安排 %v）。", row["next_due_at"], row["target"], row["id"]))
		}
		timing, _ := row["timing_kind"].(string)
		if change := mergeWaitChange(timing); change != "" {
			if outcome, _ := row["merge_wait_outcome"].(map[string]any); outcome["reason"] == "merged_before_arm" {
				intro = localizedDomain(current, "PMC recorded the outcome of the merge wait.", "已记录合入等待回执。")
			} else if timing == "gerrit_merged" {
				intro = localizedDomain(current, "PMC registered the Gerrit CR merge wait. It will save a read-only receipt when the evidence confirms a merge after registration.", "已登记 Gerrit CR 合入等待。PMC 核实合入晚于登记后会保存只读回执。")
			} else {
				intro = localizedDomain(current, "PMC scheduled a one-time check after this MR merges.", "已安排合入后核对。")
			}
		}
	case "refresh_artifact", "refresh_discovery":
		intro = localizedDomain(current, "PMC queued the request.", "PMC 已将请求加入队列。")
	case "create_run":
		intro = localizedDomain(current, "PMC accepted the execution request.", "PMC 已接受执行请求。")
	case "test_scm_settings", "test_feishu_settings":
		intro = localizedDomain(current, "PMC returned these connection test results.", "PMC 返回了以下连接测试结果。")
	}
	if payload == nil {
		return intro + domainTargetList(action.Refs)
	}
	items, row := domainResultRows(payload)
	if items != nil {
		if len(items) == 0 {
			intro = localizedDomain(current, "This query returned no rows.", "本次查询未返回记录。")
		} else {
			intro += localizedDomain(current, fmt.Sprintf(" Returned %d rows.", len(items)), fmt.Sprintf(" 返回 %d 条记录。", len(items)))
		}
		for _, item := range items[:min(8, len(items))] {
			if record, ok := item.(map[string]any); ok {
				if entry := domainResultLine(current, record); entry != "" {
					intro += "\n- " + entry
				}
			}
		}
		if cursor, _ := row["next_cursor"].(string); cursor != "" {
			intro += localizedDomain(current, "\nMore results are available. You can narrow the request or ask for the next page.", "\n还有更多结果。可缩小查询范围，或请求下一页。")
		} else if len(items) > 8 {
			intro += localizedDomain(current, "\nOnly the first eight records are shown here.", "\n此处仅展示本页前八条。")
		}
	} else if row != nil {
		if entry := domainResultLine(current, row); entry != "" {
			intro += "\n- " + entry
		}
	}
	return intro
}

func summarizeDomainBatch(current job, operation managerops.Operation, result json.RawMessage, refs []ActionReference) (string, string) {
	var response struct {
		Items []struct {
			Index int     `json:"index"`
			OK    *bool   `json:"ok"`
			Error Failure `json:"error"`
		} `json:"items"`
	}
	if json.Unmarshal(result, &response) != nil || len(response.Items) == 0 {
		return "unknown", unknownDomainReply(current, ActionReceipt{Refs: refs})
	}
	var succeeded int
	var failures []string
	for _, item := range response.Items {
		if item.OK == nil {
			return "unknown", unknownDomainReply(current, ActionReceipt{Refs: refs})
		}
		if *item.OK {
			succeeded++
			continue
		}
		reason := domainErrorReason(current, item.Error.Code)
		failures = append(failures, localizedDomain(current, fmt.Sprintf("Item %d: %s", item.Index+1, reason), fmt.Sprintf("第 %d 项：%s", item.Index+1, reason)))
	}
	status := "completed"
	if succeeded == 0 {
		status = "rejected"
	}
	verb, outcome := "completed", "已完成"
	if operation.Name == "batch_create_runs" {
		verb, outcome = "accepted", "已接受"
	}
	reply := localizedDomain(current,
		fmt.Sprintf("PMC %s %d of %d requests.", verb, succeeded, len(response.Items)),
		fmt.Sprintf("PMC %s %d 项请求，共 %d 项。", outcome, succeeded, len(response.Items)))
	for _, failure := range failures {
		reply += "\n- " + failure
	}
	return status, reply
}

func domainErrorReason(current job, code string) string {
	switch code {
	case "not_found":
		return localizedDomain(current, "record was not found", "未找到记录")
	case "conflict", "revision_conflict", "stale_revision":
		return localizedDomain(current, "record state or revision changed", "记录状态或版本已变化")
	case "invalid_input", "invalid_json":
		return localizedDomain(current, "invalid arguments", "参数无效")
	case "runtime_disabled":
		return localizedDomain(current, "runtime is disabled", "运行功能已停用")
	case "internal_error":
		return localizedDomain(current, "PMC could not process the item", "PMC 无法处理该项")
	default:
		if requestIDPattern.MatchString(code) && !containsPrivateValue(code) {
			return code
		}
		return localizedDomain(current, "request was rejected", "请求未获接受")
	}
}

func domainResultRows(payload any) ([]any, map[string]any) {
	if rows, ok := payload.([]any); ok {
		return rows, nil
	}
	if row, ok := payload.(map[string]any); ok {
		for _, key := range []string{"items", "sources", "results", "runs", "decisions", "updates"} {
			if items, ok := row[key].([]any); ok {
				return items, row
			}
		}
		return nil, row
	}
	return nil, nil
}

func mergeWaitChange(timing string) string {
	switch timing {
	case "gitlab_merged":
		return "GitLab MR"
	case "gerrit_merged":
		return "Gerrit CR"
	}
	return ""
}

func domainResultLine(current job, row map[string]any) string {
	timing, _ := row["timing_kind"].(string)
	if change := mergeWaitChange(timing); change != "" {
		target, _ := row["target"].(string)
		artifact, _ := row["timing_spec"].(string)
		id, _ := row["id"].(string)
		state, _ := row["state"].(string)
		switch state {
		case "active":
			if timing == "gerrit_merged" {
				state = localizedDomain(current, "Waiting for verifiable merge-time evidence", "等待可核实的合入时间证据")
			} else {
				state = localizedDomain(current, "Waiting for merge", "等待 GitLab MR 合入")
			}
		case "paused":
			state = localizedDomain(current, "Paused", "已暂停")
			if row["last_dispatch_at"] != nil && row["merge_followup_state"] == "cancelled" && row["latest_run"] == nil {
				state = localizedDomain(current, "Paused with the check withdrawn", "已暂停，核对已撤销")
			}
		case "cancelled":
			state = localizedDomain(current, "Cancelled", "已取消")
		case "completed":
			outcome, _ := row["merge_wait_outcome"].(map[string]any)
			input, _ := row["merge_followup_state"].(string)
			latest, _ := row["latest_run"].(map[string]any)
			run, _ := latest["id"].(string)
			switch {
			case outcome["reason"] == "merged_before_arm":
				source := "GitLab"
				if timing == "gerrit_merged" {
					source = "Gerrit"
					switch outcome["merge_source"] {
					case "rest_submitted":
						source = "Gerrit REST submitted"
					case "ssh_submit_approval":
						source = "Gerrit SSH SUBM"
					}
				}
				state = localizedDomain(current,
					fmt.Sprintf("Already merged when registered, no dispatch. %s merge %s, wait registered %s, PMC observed %s.", source, outcome["merged_at"], outcome["armed_at"], outcome["observed_at"]),
					fmt.Sprintf("登记时已合入，未派工。%s 合入时间 %s，等待登记时间 %s，PMC 观察时间 %s。", source, outcome["merged_at"], outcome["armed_at"], outcome["observed_at"]))
			case latest["status"] == "finished" && run != "":
				state = localizedDomain(current, "Read-only check recorded", "已只读核对") + " " + receiptLink(run, "#/manager/run/"+run)
			case input == "queued" || input == "parked" || input == "claimed":
				state = localizedDomain(current, "Triggered, waiting for the original Work", "已触发，等待原工作接续")
			default:
				state = localizedDomain(current, "Triggered with no confirmed check receipt", "已触发，暂无核对回执")
				if input != "" {
					state += " (" + input + ")"
				}
			}
		}
		return strings.Join([]string{id, "Work " + receiptLink(target, "#/manager/work/"+target), change + " " + receiptLink(artifact, "#/manager/artifact/"+artifact), state}, " · ")
	}
	name := domainRecordLabel(row)
	id, _ := row["id"].(string)
	var details []string
	if name != "" || requestIDPattern.MatchString(id) {
		details = append(details, domainReferenceText(ActionReference{ID: id, Label: name}))
	}
	for _, key := range []string{"outcome", "status", "state", "verdict", "ok", "enabled", "message", "work", "urgent", "queued", "active", "revision", "next_due_at", "restart_required", "coverage"} {
		var value string
		switch raw := row[key].(type) {
		case string:
			value = domainDisplay(raw, 100)
		case float64, bool:
			value = fmt.Sprint(raw)
		case map[string]any:
			state, _ := raw["state"].(string)
			value = domainDisplay(state, 80)
		}
		if value != "" && value != name {
			details = append(details, strings.ReplaceAll(key, "_", " ")+" = "+value)
		}
	}
	return strings.Join(details, " · ")
}
