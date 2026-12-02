package managerchat

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

// BrowserAction is carried in a receipt for the initiating browser to apply.
// It contains only PMC route arguments and never contains an arbitrary URL.
type BrowserAction struct {
	Kind   string            `json:"kind"`
	Page   string            `json:"page,omitempty"`
	Query  map[string]string `json:"query,omitempty"`
	Text   string            `json:"text,omitempty"`
	Theme  string            `json:"theme,omitempty"`
	Form   string            `json:"form,omitempty"`
	Ref    *ActionReference  `json:"ref,omitempty"`
	Format string            `json:"format,omitempty"`
	Tab    string            `json:"tab,omitempty"`
}

var browserPages = []string{"overview", "delivery", "work", "missions", "plans", "schedules", "activity", "settings", "manager"}
var browserForms = []string{"artifact", "work", "mission", "plan", "attention", "update", "schedule", "run"}
var browserSecureForms = []string{"api-token", managerops.SecureSCMSettings, managerops.SecureFeishuSettings, managerops.SecureFeishuPairing}
var browserDetailKinds = []string{"artifact", "verification", "work", "mission", "project", "plan", "attention", "update", "schedule", "run"}
var browserThemes = []string{"light", "dark", "toggle"}
var browserReferenceFormats = []string{"id", "link"}
var browserDetailTabs = []string{"overview", "verification", "history"}
var browserCursor = regexp.MustCompile(`^[A-Za-z0-9_=.:-]{1,768}$`)

// Query keys correspond to the canonical hash routes consumed by Web views.
// An empty value list marks a bounded text filter.
var browserPageFilters = map[string]map[string][]string{
	"overview": {
		"homeWork": {"all", "running", "waiting", "queued", "reconcile", "other"}, "homeScope": {"mine", "review"},
		"homeDelivery": {"open", "all", "unrequested", "pending", "feedback", "ready", "unconfirmed", "sync"}, "homeFocusOffset": nil,
	},
	"delivery": {
		"scope": {"mine", "review", "all", "hidden"}, "view": {"open", "all", "ready", "unrequested", "feedback", "unconfirmed", "pending", "merged", "unknown", "sync", "rollback"},
		"sort": {"attention", "observed", "repo", "title"}, "compact": {"1"}, "q": nil, "project": nil, "environment": nil, "cursor": nil,
		"platform": {"gitlab", "gerrit", "other"}, "management_mode": {"tracked", "managed"}, "verification": {"passed", "historical", "none", "failed"},
		"freshness": {"fresh", "issues", "unsupported"}, "review": {"not_requested", "pending", "feedback", "approved", "unknown"},
		"merge": {"open", "merged", "unknown"}, "deployment": {"confirmed", "unconfirmed", "rolled_back", "na"},
	},
	"work": {
		"status": {"open", "done", "paused", "backlog", "cancelled"}, "operational": {"reconcile", "queued", "running", "waiting", "other"},
		"q": nil, "mission_id": nil, "cursor": nil,
	},
	"missions": {"kind": {"goal", "project", "service"}, "status": {"open", "active", "paused", "done", "cancelled"}, "q": nil, "cursor": nil, "plan_id": nil},
	"plans":    {"period": {"week", "month", "half", "history"}, "cursor": nil},
	"activity": {
		"tab":  {"all", "results", "external", "operations", "runs", "pending", "diagnostics"},
		"runs": {"in-progress", "reconcile"}, "inputs": {"all"},
		"target": nil, "target_kind": {"manager", "work", "artifact", "mission"}, "kind": nil, "category": {"planning"},
	},
	"settings": {"panel": {"scm", "feishu", "models", "concurrency", "runtime", "appearance", "environment"}},
	"manager":  {"panel": {"feishu"}},
}

func browserOperations() []managerops.Operation {
	requiredEnum := func(values []string) managerops.Field {
		return managerops.Field{Type: "string", Required: true, Values: values}
	}
	query := make(map[string]managerops.Field)
	freeText := make(map[string]bool)
	for _, filters := range browserPageFilters {
		for key, values := range filters {
			field := query[key]
			field.Type = "string"
			if len(values) == 0 {
				freeText[key] = true
			}
			for _, value := range values {
				if !slices.Contains(field.Values, value) {
					field.Values = append(field.Values, value)
				}
			}
			slices.Sort(field.Values)
			query[key] = field
		}
	}
	for key := range freeText {
		query[key] = managerops.Field{Type: "string"}
	}
	reference := map[string]managerops.Field{
		"kind": requiredEnum(browserDetailKinds),
		"id":   {Type: "string", Required: true, Description: "Saved PMC record ID"},
	}
	return []managerops.Operation{
		{Name: "ui.navigate", BrowserOnly: true, Path: map[string]managerops.Field{"page": requiredEnum(browserPages)}, Query: query,
			Description: "Open a Web page and optionally apply its supported list filters, view, sort or cursor. Use only filters belonging to that page. Omit cursor to return to the first page and never invent cursors. Overview's weekly focus starts at homeFocusOffset=0 and advances by three. Activity's pending tab shows waiting inputs by default and all unsettled inputs with inputs=all."},
		{Name: "ui.search", BrowserOnly: true, Query: map[string]managerops.Field{"q": {Type: "string"}}, Description: "Open the Web global search with an optional search term."},
		{Name: "ui.theme", BrowserOnly: true, Path: map[string]managerops.Field{"theme": requiredEnum(browserThemes)}, Description: "Set the Web browser's visual theme."},
		{Name: "ui.refresh", BrowserOnly: true, Description: "Refresh displayed PMC data in the current tab without changing records."},
		{Name: "ui.open_form", BrowserOnly: true, Path: map[string]managerops.Field{"form": requiredEnum(browserForms)}, Description: "Open an existing Web creation form when the user asks to see it. Use a domain operation when the user asks to create a record."},
		{Name: "ui.open_secure_form", BrowserOnly: true, Path: map[string]managerops.Field{"form": requiredEnum(browserSecureForms)},
			Description: "Offer the existing browser form for API tokens, credentialed integrations, or Feishu pairing. Never accept a credential in chat."},
		{Name: "ui.open_detail", BrowserOnly: true, Path: reference, Query: map[string]managerops.Field{"tab": {Type: "string", Values: browserDetailTabs}},
			Description: "Open the drawer for an existing PMC record. An artifact drawer can open its verification or history tab."},
		{Name: "ui.copy_reference", BrowserOnly: true, Path: reference, Query: map[string]managerops.Field{
			"format": {Type: "string", Values: browserReferenceFormats}, "tab": {Type: "string", Values: browserDetailTabs},
		},
			Description: "Offer a browser clipboard button for the saved PMC record ID or same-origin detail link. Never read the clipboard."},
	}
}

func prepareBrowserAction(ctx context.Context, q factQueries, call managerops.Input) (BrowserAction, error) {
	invalid := func() (BrowserAction, error) {
		return BrowserAction{}, fmt.Errorf("%w: unsupported browser operation or argument", managerops.ErrInvalidInput)
	}
	if body := strings.TrimSpace(string(call.Body)); body != "" && body != "null" {
		return invalid()
	}
	valueFor := func(key string, allowed []string) string {
		if value := call.Path[key]; len(call.Path) == 1 && len(call.Query) == 0 && slices.Contains(allowed, value) {
			return value
		}
		return ""
	}
	switch call.Name {
	case "ui.navigate":
		page := call.Path["page"]
		if len(call.Path) != 1 || !slices.Contains(browserPages, page) {
			return invalid()
		}
		query := make(map[string]string, len(call.Query))
		for key, value := range call.Query {
			allowed, exists := browserPageFilters[page][key]
			if !exists || !browserText(value) || (key == "cursor" && !browserCursor.MatchString(value)) ||
				(len(allowed) > 0 && !slices.Contains(allowed, value)) {
				return invalid()
			}
			if value != "" {
				query[key] = value
			}
		}
		switch page {
		case "overview":
			if offset := query["homeFocusOffset"]; offset != "" {
				if _, err := strconv.ParseUint(offset, 10, 53); err != nil {
					return invalid()
				}
			}
			if query["homeWork"] != "" && (query["homeScope"] != "" || query["homeDelivery"] != "") {
				return invalid()
			}
			if query["homeDelivery"] != "" && query["homeScope"] == "" {
				query["homeScope"] = "mine"
			}
		case "work":
			if query["operational"] != "" {
				if query["status"] != "" && query["status"] != "open" {
					return invalid()
				}
				query["status"] = "open"
			}
			if query["mission_id"] != "" {
				mission, err := resolveDomainReference(ctx, q, "mission", query["mission_id"])
				if err != nil {
					return BrowserAction{}, err
				}
				query["mission_id"] = mission.ID
			}
		case "missions":
			if query["plan_id"] != "" {
				plan, err := resolveDomainReference(ctx, q, "plan", query["plan_id"])
				if err != nil {
					return BrowserAction{}, err
				}
				query["plan_id"] = plan.ID
			}
		case "activity":
			if query["tab"] == "" {
				switch {
				case query["runs"] != "":
					query["tab"] = "runs"
				case query["inputs"] != "":
					query["tab"] = "pending"
				case query["category"] == "planning":
					query["tab"] = "operations"
				}
			}
			if query["category"] != "" && query["tab"] != "operations" ||
				query["runs"] != "" && query["tab"] != "runs" ||
				query["inputs"] != "" && query["tab"] != "pending" ||
				query["target_kind"] != "" && !slices.Contains([]string{"runs", "pending", "diagnostics"}, query["tab"]) {
				return invalid()
			}
		}
		return BrowserAction{Kind: "navigate", Page: page, Query: query}, nil
	case "ui.search":
		text, hasQuery := call.Query["q"]
		if len(call.Path) == 0 && (len(call.Query) == 0 || (len(call.Query) == 1 && hasQuery && browserText(text))) {
			return BrowserAction{Kind: "search", Text: text}, nil
		}
	case "ui.theme":
		if theme := valueFor("theme", browserThemes); theme != "" {
			return BrowserAction{Kind: "theme", Theme: theme}, nil
		}
	case "ui.refresh":
		if len(call.Path) == 0 && len(call.Query) == 0 {
			return BrowserAction{Kind: "refresh"}, nil
		}
	case "ui.open_form":
		if form := valueFor("form", browserForms); form != "" {
			return BrowserAction{Kind: "create", Form: form}, nil
		}
	case "ui.open_secure_form":
		if form := valueFor("form", browserSecureForms); form != "" {
			return BrowserAction{Kind: "secure_form", Form: form}, nil
		}
	case "ui.open_detail", "ui.copy_reference":
		kind, id := call.Path["kind"], call.Path["id"]
		if len(call.Path) != 2 || !slices.Contains(browserDetailKinds, kind) || id == "" || !browserText(id) {
			return invalid()
		}
		var format, tab string
		for key, value := range call.Query {
			switch {
			case key == "format" && call.Name == "ui.copy_reference" && slices.Contains(browserReferenceFormats, value):
				format = value
			case key == "tab" && kind == "artifact" && slices.Contains(browserDetailTabs, value):
				tab = value
			default:
				return invalid()
			}
		}
		if call.Name == "ui.copy_reference" && tab != "" && format != "link" {
			return invalid()
		}
		ref, err := resolveDomainReference(ctx, q, kind, id)
		if err != nil {
			return BrowserAction{}, err
		}
		if call.Name == "ui.open_detail" {
			return BrowserAction{Kind: "detail", Ref: &ref, Tab: tab}, nil
		}
		if format == "" {
			format = "id"
		}
		return BrowserAction{Kind: "copy_reference", Ref: &ref, Format: format, Tab: tab}, nil
	}
	return invalid()
}

func browserText(value string) bool {
	return len(value) <= 768 && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n") && !containsPrivateValue(value)
}
