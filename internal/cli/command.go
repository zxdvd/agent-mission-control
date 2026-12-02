package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type option struct {
	name        string
	key         string
	description string
	kind        string
	query       bool
}

type command struct {
	name          string
	description   string
	method        string
	path          string
	args          string
	options       []option
	input         bool
	inputRequired bool
	bulk          string
	wrapArray     string
	example       string
	project       bool
}

func field(name, description string) option {
	return keyedField(name, strings.ReplaceAll(name, "-", "_"), description)
}

func keyedField(name, key, description string) option {
	return option{name: name, key: key, description: description, kind: "text"}
}

func number(name, description string) option {
	return keyedNumber(name, strings.ReplaceAll(name, "-", "_"), description)
}

func keyedNumber(name, key, description string) option {
	value := keyedField(name, key, description)
	value.kind = "number"
	return value
}

func toggle(name, description string) option {
	value := field(name, description)
	value.kind = "boolean"
	return value
}

func clearField(name, key, description string) option {
	return option{name: name, key: key, description: description, kind: "clear"}
}

func (o option) booleanOption() bool {
	return o.kind == "boolean" || o.kind == "clear"
}

func repeated(name, key, description string) option {
	return option{name: name, key: key, description: description, kind: "list"}
}

func toggleFilter(name, description string) option {
	opt := toggle(name, description)
	opt.query = true
	return opt
}

func filter(name, description string) option {
	return keyedFilter(name, strings.ReplaceAll(name, "-", "_"), description)
}

func repeatedFilter(name, description string) option {
	opt := filter(name, description)
	opt.kind = "list"
	return opt
}

func keyedFilter(name, key, description string) option {
	return option{name: name, key: key, description: description, kind: "text", query: true}
}

func page(cursor string, filters ...option) []option {
	return append(append([]option{}, filters...),
		filter("limit", "Maximum items to return"),
		keyedFilter("cursor", cursor, "Continue from the previous next_cursor"),
	)
}

func splitFlag(token string) (name, value string, assigned bool) {
	return strings.Cut(strings.TrimPrefix(token, "--"), "=")
}

func flagValue(name, value string, assigned bool, remaining []string) (string, int, *failure) {
	if assigned {
		return value, 0, nil
	}
	if len(remaining) == 0 || strings.HasPrefix(remaining[0], "--") || remaining[0] == "-h" {
		return "", 0, invalid("invalid_arguments", "--"+name+" requires a value")
	}
	return remaining[0], 1, nil
}

type arguments struct {
	positional []string
	options    map[string][]string
	input      string
}

func (c command) acceptsInput() bool {
	return c.input || c.inputRequired || c.bulk != "" || c.wrapArray != ""
}

func (c command) parse(tokens []string) (arguments, *failure) {
	parsed := arguments{options: make(map[string][]string)}
	for index := 0; index < len(tokens); index++ {
		token := tokens[index]
		if token == "--" {
			parsed.positional = append(parsed.positional, tokens[index+1:]...)
			break
		}
		if !strings.HasPrefix(token, "-") || token == "-" {
			parsed.positional = append(parsed.positional, token)
			continue
		}
		if !strings.HasPrefix(token, "--") {
			return arguments{}, invalid("invalid_arguments", "unknown option "+token)
		}
		name, value, assigned := splitFlag(token)
		if name == "input" && c.acceptsInput() {
			if parsed.input != "" {
				return arguments{}, invalid("invalid_arguments", "--input can only be set once")
			}
			source, consumed, err := flagValue(name, value, assigned, tokens[index+1:])
			if err != nil {
				return arguments{}, err
			}
			if source == "" {
				return arguments{}, invalid("invalid_arguments", "--input needs a file path or - for stdin")
			}
			parsed.input = source
			index += consumed
			continue
		}
		opt, found := c.option(name)
		if !found {
			return arguments{}, invalid("invalid_arguments", "unknown option --"+name+" for pmc "+c.name)
		}
		if opt.booleanOption() && !assigned {
			value = "true"
		} else {
			selected, consumed, err := flagValue(name, value, assigned, tokens[index+1:])
			if err != nil {
				return arguments{}, err
			}
			value = selected
			index += consumed
		}
		if len(parsed.options[name]) != 0 && opt.kind != "list" {
			return arguments{}, invalid("invalid_arguments", "--"+name+" can only be set once")
		}
		parsed.options[name] = append(parsed.options[name], value)
	}
	if c.inputRequired && parsed.input == "" {
		return arguments{}, invalid("invalid_arguments", "--input is required for pmc "+c.name)
	}
	return parsed, nil
}

func (c command) option(name string) (option, bool) {
	for _, opt := range c.options {
		if opt.name == name {
			return opt, true
		}
	}
	return option{}, false
}

type request struct {
	path   string
	query  url.Values
	body   []byte
	bulk   bool
	method string
}

func (c command) prepare(parsed arguments, stdin io.Reader) (request, *failure) {
	result := request{path: c.path, method: c.method, query: make(url.Values)}
	payload := make(map[string]json.RawMessage)
	if parsed.input != "" {
		raw, err := readInput(parsed.input, stdin)
		if err != nil {
			return request{}, err
		}
		switch raw[0] {
		case '{':
			if err := json.Unmarshal(raw, &payload); err != nil {
				return request{}, invalid("invalid_input", err.Error())
			}
		case '[':
			if c.bulk != "" {
				if len(parsed.positional) > 0 || len(parsed.options) > 0 {
					return request{}, invalid("invalid_input", "batch input includes its own fields and IDs")
				}
				return request{path: c.bulk, method: "POST", body: raw, bulk: true}, nil
			}
			if c.wrapArray == "" {
				return request{}, invalid("invalid_input", "this command reads a JSON object")
			}
			payload[c.wrapArray] = raw
		default:
			return request{}, invalid("invalid_input", "input must be a JSON object or an array supported by this command")
		}
	}

	names := strings.Fields(c.args)
	if len(parsed.positional) > len(names) {
		return request{}, invalid("invalid_arguments", "too many positional arguments for pmc "+c.name)
	}
	for index, spec := range names {
		name := strings.TrimSuffix(spec, "?")
		if index >= len(parsed.positional) {
			if name == spec {
				return request{}, invalid("invalid_arguments", "missing "+name+" for pmc "+c.name)
			}
			continue
		}
		value := parsed.positional[index]
		placeholder := "{" + name + "}"
		if strings.Contains(result.path, placeholder) {
			if value == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\") {
				return request{}, invalid("invalid_arguments", name+" must be a nonempty object ID")
			}
			result.path = strings.ReplaceAll(result.path, placeholder, url.PathEscape(value))
		} else if err := addField(payload, name, value); err != nil {
			return request{}, err
		}
	}
	if strings.ContainsRune(result.path, '{') {
		return request{}, invalid("invalid_arguments", "provide an object ID or use --input with a JSON array")
	}

	for _, opt := range c.options {
		values := parsed.options[opt.name]
		if len(values) == 0 {
			continue
		}
		if opt.query {
			if result.query.Has(opt.key) {
				return request{}, invalid("invalid_arguments", "more than one option specifies "+opt.key)
			}
			if opt.kind == "boolean" {
				enabled, err := strconv.ParseBool(values[0])
				if err != nil {
					return request{}, invalid("invalid_arguments", "--"+opt.name+" must be true or false")
				}
				result.query.Set(opt.key, strconv.FormatBool(enabled))
			} else {
				result.query[opt.key] = values
			}
			continue
		}
		if err := opt.addTo(payload, values); err != nil {
			return request{}, err
		}
	}
	if c.project {
		if raw, present := payload["kind"]; present {
			var kind string
			if json.Unmarshal(raw, &kind) != nil || kind != "project" {
				return request{}, invalid("invalid_arguments", "project input must have kind project")
			}
		}
		if c.method == "POST" {
			payload["kind"] = json.RawMessage(`"project"`)
		}
		if c.method == "GET" && c.args == "" {
			result.query.Set("kind", "project")
		}
	}

	if c.acceptsInput() {
		raw, err := json.Marshal(payload)
		if err != nil {
			return request{}, invalid("invalid_input", err.Error())
		}
		result.body = raw
	}
	return result, nil
}

func readInput(source string, stdin io.Reader) ([]byte, *failure) {
	var reader io.Reader = stdin
	if source != "-" {
		file, err := os.Open(source)
		if err != nil {
			return nil, invalid("invalid_input", err.Error())
		}
		defer file.Close()
		reader = file
	}
	raw, err := io.ReadAll(io.LimitReader(reader, maxJSON+1))
	if err != nil {
		return nil, invalid("invalid_input", err.Error())
	}
	if len(raw) > maxJSON {
		return nil, invalid("invalid_input", "input exceeded 16 MiB")
	}
	if !json.Valid(raw) {
		return nil, invalid("invalid_input", "input must contain one valid JSON document")
	}
	return []byte(strings.TrimSpace(string(raw))), nil
}

func (o option) addTo(payload map[string]json.RawMessage, values []string) *failure {
	var value any = values[0]
	switch o.kind {
	case "number":
		integer, err := strconv.ParseInt(values[0], 10, 64)
		if err != nil {
			return invalid("invalid_arguments", "--"+o.name+" must be an integer")
		}
		value = integer
	case "boolean", "clear":
		enabled, err := strconv.ParseBool(values[0])
		if err != nil {
			return invalid("invalid_arguments", "--"+o.name+" must be true or false")
		}
		value = enabled
		if o.kind == "clear" {
			if !enabled {
				return nil
			}
			value = ""
		}
	case "list":
		value = values
	}
	if strings.HasPrefix(o.key, "@") {
		if err := addField(payload, "target_kind", strings.TrimPrefix(o.key, "@")); err != nil {
			return err
		}
		return addField(payload, "target", value)
	}
	return addField(payload, o.key, value)
}

func addField(payload map[string]json.RawMessage, key string, value any) *failure {
	object, field, nested := strings.Cut(key, ".")
	if nested {
		target := make(map[string]json.RawMessage)
		if raw, exists := payload[object]; exists {
			if json.Unmarshal(raw, &target) != nil || target == nil {
				return invalid("invalid_input", object+" must be a JSON object")
			}
		}
		if err := addField(target, field, value); err != nil {
			err.Message = object + "." + err.Message
			return err
		}
		payload[object], _ = json.Marshal(target)
		return nil
	}
	if _, exists := payload[key]; exists {
		return invalid("invalid_arguments", fmt.Sprintf("%s is specified more than once", key))
	}
	payload[key], _ = json.Marshal(value)
	return nil
}

func bulkExit(body []byte) (int, *failure) {
	var result struct {
		Items []struct {
			OK *bool `json:"ok"`
		}
	}
	if json.Unmarshal(body, &result) != nil || result.Items == nil {
		return 1, failed("invalid_response", "batch response is missing its items")
	}
	exit := 0
	for _, item := range result.Items {
		if item.OK == nil {
			return 1, failed("invalid_response", "batch response has an item without its status")
		}
		if !*item.OK {
			exit = 3
		}
	}
	return exit, nil
}
