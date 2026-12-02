package managerops

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// Redact removes credential material and raw execution diagnostics before an
// operation result can become model input or be stored as conversation data.
func Redact(op Operation, data []byte) (json.RawMessage, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return json.RawMessage("null"), nil
	}
	value, err := decode(data)
	if err != nil {
		return nil, err
	}
	return json.Marshal(redact(value, op.Name))
}

func containsSensitiveKey(value any) bool {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			if containsSensitiveKey(item) {
				return true
			}
		}
	case map[string]any:
		for name, item := range value {
			if sensitiveKey(name) || containsSensitiveKey(item) {
				return true
			}
		}
	case string:
		return ContainsPrivateText(value)
	}
	return false
}

func redact(value any, operation string) any {
	switch value := value.(type) {
	case []any:
		for i := range value {
			value[i] = redact(value[i], operation)
		}
	case map[string]any:
		for name, item := range value {
			if sensitiveKey(name) || privateDiagnostic(name) ||
				(operation == "create_feishu_pairing" && name == "code") ||
				(operation == "test_scm_settings" && name == "message" && value["status"] == "error") {
				delete(value, name)
				continue
			}
			if strings.EqualFold(name, "error") {
				// Batch results may contain a structured error. Its stable code
				// identifies the failure without relaying free-form diagnostics.
				if failure, ok := item.(map[string]any); ok {
					if code, ok := failure["code"].(string); ok && recordID.MatchString(code) && !ContainsPrivateText(code) {
						value[name] = map[string]string{"code": code}
						continue
					}
				}
				delete(value, name)
				continue
			}
			value[name] = redact(item, operation)
		}
	case string:
		return redactText(value)
	}
	return value
}

func privateDiagnostic(key string) bool {
	switch normalizedKey(key) {
	case "attach", "command", "lastrawerror", "lasterror", "runerror", "stderr", "stdout", "rawoutput", "storeref":
		return true
	}
	return false
}

var keySeparators = strings.NewReplacer("_", "", "-", "", " ", "")

func normalizedKey(key string) string { return keySeparators.Replace(strings.ToLower(key)) }

func sensitiveKey(key string) bool {
	key = normalizedKey(key)
	switch key {
	case "password", "passwd", "secret", "appsecret", "clientsecret", "accesstoken", "refreshtoken", "tenantaccesstoken",
		"token", "executiontoken", "apikey", "authorization", "cookie", "setcookie", "privatekey", "signingkey",
		"pairingcode", "codehash", "privatetoken", "personalaccesstoken", "oauthtoken", "idtoken", "bearertoken",
		"glabtoken", "githubtoken", "gitlabtoken", "sig", "signature", "xamzsignature", "xamzsecuritytoken", "xamzcredential",
		"xgoogsignature", "xgoogcredential", "xpmcexecutioncontext":
		return true
	}
	return false
}

var credentialURL = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s<>"']+`)
var credentialValue = regexp.MustCompile(`(?i)\b(?:glpat-|gh[pousr]_|github_pat_|xox[baprs]-)[a-z0-9_-]{12,}\b`)

// ContainsPrivateText recognizes credentials embedded in URLs and common token formats.
func ContainsPrivateText(text string) bool { return redactText(text) != text }

func redactText(text string) string {
	text = credentialURL.ReplaceAllStringFunc(text, redactURL)
	return credentialValue.ReplaceAllString(text, "[credential removed]")
}

func redactURL(text string) string {
	location, err := url.Parse(text)
	if err != nil || location.Host == "" {
		return text
	}
	changed := location.User != nil
	location.User = nil
	if safe, stripped := redactParams(location.RawQuery); stripped {
		location.RawQuery = safe
		changed = true
	}
	fragment, params, found := strings.Cut(location.Fragment, "?")
	if !found {
		fragment, params = "", fragment
	}
	if safe, stripped := redactParams(params); stripped {
		location.Fragment = fragment
		if found && safe != "" {
			location.Fragment += "?"
		}
		location.Fragment += safe
		location.RawFragment = ""
		changed = true
	}
	if changed {
		return location.String()
	}
	return text
}

func redactParams(params string) (string, bool) {
	values, _ := url.ParseQuery(params)
	changed := false
	for key := range values {
		if sensitiveKey(key) {
			values.Del(key)
			changed = true
		}
	}
	if changed {
		return values.Encode(), true
	}
	return params, false
}
