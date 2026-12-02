// Package managerops declares the PMC operations available to the conversational Manager.
package managerops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Input is a domain call selected by the reasoner. Paths and methods come from
// the catalog, never from the reasoner.
type Input struct {
	Name  string            `json:"name"`
	Path  map[string]string `json:"path,omitempty"`
	Query map[string]string `json:"query,omitempty"`
	Body  json.RawMessage   `json:"body,omitempty"`
}

// Operation describes a first-party PMC capability.
type Operation struct {
	Name         string           `json:"name"`
	Description  string           `json:"description"`
	Method       string           `json:"-"`
	Route        string           `json:"-"`
	Path         map[string]Field `json:"path,omitempty"`
	Query        map[string]Field `json:"query,omitempty"`
	Body         *Field           `json:"body,omitempty"`
	Confirm      bool             `json:"confirm,omitempty"`
	BrowserOnly  bool             `json:"browser_only,omitempty"`
	SecureForm   string           `json:"secure_form,omitempty"`
	SecureFields []string         `json:"-"`
	UsesSCMDraft bool             `json:"-"`
}

// Field describes a body, path, or query argument. Query values are strings
// on the wire, including numeric and boolean filters.
type Field struct {
	Type        string           `json:"type"`
	Description string           `json:"description,omitempty"`
	Required    bool             `json:"required,omitempty"`
	Reference   string           `json:"reference,omitempty"`
	Source      string           `json:"source,omitempty"`
	Values      []string         `json:"values,omitempty"`
	Fields      map[string]Field `json:"fields,omitempty"`
	Items       *Field           `json:"items,omitempty"`
}

const (
	get   = http.MethodGet
	post  = http.MethodPost
	patch = http.MethodPatch
	put   = http.MethodPut
	del   = http.MethodDelete
)

var (
	ErrSecureForm       = errors.New("this operation requires the secure Web form")
	ErrUnknownOperation = errors.New("unknown PMC operation")
	ErrInvalidInput     = errors.New("invalid PMC operation arguments")
	recordID            = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
)

var operations = func() map[string]Operation {
	catalog := make(map[string]Operation)
	for _, group := range [][]Operation{overviewOperations(), planningOperations(), ledgerOperations(), executionOperations(), integrationOperations()} {
		for _, op := range group {
			if _, exists := catalog[op.Name]; exists {
				panic("duplicate Manager operation: " + op.Name)
			}
			catalog[op.Name] = op
		}
	}
	return catalog
}()

// Catalog returns the available capabilities in stable order.
func Catalog() []Operation {
	result := make([]Operation, 0, len(operations))
	for _, op := range operations {
		result = append(result, copyOperation(op))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

func Lookup(name string) (Operation, bool) {
	op, ok := operations[name]
	return copyOperation(op), ok
}

func copyOperation(op Operation) Operation {
	op.Path = copyFields(op.Path)
	op.Query = copyFields(op.Query)
	if op.Body != nil {
		field := copyField(*op.Body)
		op.Body = &field
	}
	op.SecureFields = append([]string(nil), op.SecureFields...)
	return op
}

func copyFields(fields map[string]Field) map[string]Field {
	if fields == nil {
		return nil
	}
	copy := make(map[string]Field, len(fields))
	for name, field := range fields {
		copy[name] = copyField(field)
	}
	return copy
}

func copyField(field Field) Field {
	field.Fields = copyFields(field.Fields)
	field.Values = append([]string(nil), field.Values...)
	if field.Items != nil {
		item := copyField(*field.Items)
		field.Items = &item
	}
	return field
}

// Prepare validates arguments and constructs a request to the registered,
// in-process PMC route. A secure form never produces a usable request.
func Prepare(input Input) (Operation, string, []byte, error) {
	op, ok := Lookup(input.Name)
	if !ok {
		return op, "", nil, ErrUnknownOperation
	}
	result := "/api/v1" + op.Route
	if len(input.Path) != len(op.Path) {
		return op, "", nil, fmt.Errorf("%w: expected record ID arguments", ErrInvalidInput)
	}
	for key := range op.Path {
		value := input.Path[key]
		if !recordID.MatchString(value) || ContainsPrivateText(value) {
			return op, "", nil, fmt.Errorf("%w: provide a valid %s", ErrInvalidInput, key)
		}
		result = strings.ReplaceAll(result, "{"+key+"}", url.PathEscape(value))
	}
	values := make(url.Values, len(input.Query))
	for key, value := range input.Query {
		field, known := op.Query[key]
		if !known {
			return op, "", nil, fmt.Errorf("%w: unsupported filter", ErrInvalidInput)
		}
		if value == "" && !field.Required {
			continue
		}
		if !validQuery(field, value) {
			return op, "", nil, fmt.Errorf("%w: invalid %s filter", ErrInvalidInput, key)
		}
		values.Set(key, value)
	}
	for key, field := range op.Query {
		if field.Required && values.Get(key) == "" {
			return op, "", nil, fmt.Errorf("%w: %s filter is required", ErrInvalidInput, key)
		}
	}
	if query := values.Encode(); query != "" {
		result += "?" + query
	}
	if op.BrowserOnly {
		return op, "", nil, ErrSecureForm
	}
	body, err := prepareBody(op, input.Body)
	if err != nil {
		return op, "", nil, err
	}
	return op, result, body, nil
}

func validQuery(field Field, value string) bool {
	if len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") || value == "" || ContainsPrivateText(value) {
		return false
	}
	switch field.Type {
	case "integer":
		_, err := strconv.ParseInt(value, 10, 64)
		return err == nil
	case "boolean":
		return value == "true" || value == "false"
	default:
		return field.accepts(value)
	}
}

func prepareBody(op Operation, raw json.RawMessage) ([]byte, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if op.Body != nil && op.Body.Required {
			return nil, fmt.Errorf("%w: operation body is required", ErrInvalidInput)
		}
		return nil, nil
	}
	if op.Body == nil || len(raw) > 4<<20 {
		return nil, fmt.Errorf("%w: unexpected operation body", ErrInvalidInput)
	}
	value, err := decode(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid JSON body", ErrInvalidInput)
	}
	for _, path := range op.SecureFields {
		if containsPath(value, strings.Split(path, ".")) {
			return nil, ErrSecureForm
		}
	}
	if containsSensitiveKey(value) {
		return nil, fmt.Errorf("%w: credentials belong in the secure Web form", ErrInvalidInput)
	}
	if err := validate(*op.Body, value, "body"); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func decode(data []byte) (any, error) {
	var value any
	parser := json.NewDecoder(bytes.NewReader(data))
	parser.UseNumber()
	if err := parser.Decode(&value); err != nil {
		return nil, err
	}
	if err := parser.Decode(new(any)); err != io.EOF {
		return nil, errors.New("expected one JSON value")
	}
	return value, nil
}

func containsPath(value any, path []string) bool {
	object, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for name, child := range object {
		if strings.EqualFold(name, path[0]) {
			return len(path) == 1 || containsPath(child, path[1:])
		}
	}
	return false
}

func validate(field Field, value any, name string) error {
	switch field.Type {
	case "object", "batch":
		if items, ok := value.([]any); ok && field.Type == "batch" {
			return validateBatch(*field.Items, items, name)
		}
		if object, ok := value.(map[string]any); ok {
			for key, item := range object {
				child, exists := field.Fields[key]
				if !exists {
					return fmt.Errorf("%w: unsupported argument in %s", ErrInvalidInput, name)
				}
				if err := validate(child, item, name+"."+key); err != nil {
					return err
				}
			}
			for key, child := range field.Fields {
				if child.Required && object[key] == nil {
					return fmt.Errorf("%w: %s.%s is required", ErrInvalidInput, name, key)
				}
			}
			return nil
		}
	case "array":
		if items, ok := value.([]any); ok {
			return validateItems(*field.Items, items, name)
		}
	case "nonempty_array":
		if items, ok := value.([]any); ok {
			return validateBatch(*field.Items, items, name)
		}
	case "string":
		if text, ok := value.(string); ok && !strings.ContainsRune(text, 0) &&
			(!field.Required || strings.TrimSpace(text) != "") && field.accepts(text) {
			return nil
		}
	case "integer":
		if number, ok := value.(json.Number); ok {
			if _, err := number.Int64(); err == nil {
				return nil
			}
		}
	case "boolean":
		if _, ok := value.(bool); ok {
			return nil
		}
	case "json_object":
		if _, ok := value.(map[string]any); ok || value == nil {
			return nil
		}
	case "json_array":
		if _, ok := value.([]any); ok || value == nil {
			return nil
		}
	}
	return fmt.Errorf("%w: %s must be of type %s", ErrInvalidInput, name, field.Type)
}

func validateBatch(field Field, items []any, name string) error {
	if len(items) < 1 || len(items) > 100 {
		return fmt.Errorf("%w: %s must contain 1 to 100 entries", ErrInvalidInput, name)
	}
	return validateItems(field, items, name)
}

func validateItems(field Field, items []any, name string) error {
	for index, item := range items {
		if err := validate(field, item, fmt.Sprintf("%s[%d]", name, index)); err != nil {
			return err
		}
	}
	return nil
}

func (field Field) accepts(text string) bool {
	if len(field.Values) == 0 {
		return true
	}
	for _, value := range field.Values {
		if value == text {
			return true
		}
	}
	return false
}

var stringField = Field{Type: "string"}
var intField = Field{Type: "integer"}
var boolField = Field{Type: "boolean"}
var jsonObject = Field{Type: "json_object"}
var jsonArray = Field{Type: "json_array"}

func option(values ...string) Field {
	return Field{Type: "string", Values: values}
}

func reference(kind string) Field {
	return Field{Type: "string", Reference: kind}
}

func described(field Field, description string) Field {
	field.Description = description
	return field
}

func required(field Field) Field {
	field.Required = true
	return field
}

func array(field Field) Field {
	return Field{Type: "array", Items: &field}
}

func nonemptyArray(field Field) Field {
	return Field{Type: "nonempty_array", Items: &field}
}

func object(fields map[string]Field) Field {
	return Field{Type: "object", Fields: fields}
}

func payload(fields map[string]Field) *Field {
	field := required(object(fields))
	return &field
}

func batch(fields map[string]Field) *Field {
	item := object(fields)
	field := required(Field{
		Type: "batch", Description: "Array of records or an object with an items array",
		Items: &item, Fields: map[string]Field{"items": required(nonemptyArray(item))},
	})
	return &field
}

func merge(base map[string]Field, names string, additions map[string]Field) map[string]Field {
	result := make(map[string]Field, len(base)+len(additions))
	for key, field := range base {
		result[key] = field
	}
	for _, key := range strings.Fields(names) {
		result[key] = stringField
	}
	for key, field := range additions {
		result[key] = field
	}
	return result
}

func fields(names string) map[string]Field {
	return merge(nil, names, nil)
}

func recordPath(kind string) map[string]Field {
	return map[string]Field{"id": required(reference(kind))}
}

var page = map[string]Field{
	"limit":  described(intField, "Page size from 1 to 100"),
	"cursor": described(stringField, "Pass the next_cursor returned by the previous page"),
}

var environment = described(stringField, "Deployment environment. Defaults to production.")
var revision = Field{Type: "integer", Source: "revision"}
