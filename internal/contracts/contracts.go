// Package contracts implements typed entries: the built-in templates,
// custom JSON Schemas, outcome checks and boundary comparators. It is pure
// and does not depend on the profile package, which calls it to validate
// entries.
//
// Normative references: spec/templates.md, ADR-0009, ADR-0010, ADR-0012.
package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

// ErrInvalid is wrapped by every validation error from this package.
var ErrInvalid = errors.New("invalid typed entry")

// ErrNotCheckable: the entry has no check rule (free text, or a template
// or schema that is not an expectation contract).
var ErrNotCheckable = errors.New("not checkable")

// Template names.
const (
	Checklist        = "checklist"
	ForbiddenActions = "forbidden_actions"
	NumericLimit     = "numeric_limit"
)

// Category names as used by profile (kept as strings to avoid a cycle).
const (
	categoryExpectation = "expectation"
	categoryBoundary    = "boundary"
)

// Limits (spec/templates.md).
const (
	MaxCustomSchemaBytes = 16 << 10
	MaxSchemaDepth       = 32
	MaxResultBytes       = 64 << 10
	MaxReportedErrors    = 20
	draft202012          = "https://json-schema.org/draft/2020-12/schema"
)

// Form is a parsed entry schema: exactly one of Template and Custom is set.
type Form struct {
	Template string
	Custom   json.RawMessage // the json_schema object
	resolved *jsonschema.Resolved
}

// IsNull reports whether raw is an absent or null schema (free text).
func IsNull(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || bytes.Equal(t, []byte("null"))
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// ParseSchema parses an entry's schema field. A null schema gives nil.
func ParseSchema(raw json.RawMessage) (*Form, error) {
	if IsNull(raw) {
		return nil, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, invalid("schema must be null, {\"template\": name} or {\"json_schema\": {...}}")
	}
	if len(m) != 1 {
		return nil, invalid("schema must have exactly one of template or json_schema")
	}
	if t, ok := m["template"]; ok {
		var name string
		if err := json.Unmarshal(t, &name); err != nil {
			return nil, invalid("schema.template must be a string")
		}
		if _, ok := templates[name]; !ok {
			return nil, invalid("unknown template %q (want checklist, forbidden_actions or numeric_limit)", name)
		}
		return &Form{Template: name}, nil
	}
	if c, ok := m["json_schema"]; ok {
		rs, err := compileCustom(c)
		if err != nil {
			return nil, err
		}
		return &Form{Custom: c, resolved: rs}, nil
	}
	return nil, invalid("schema must have template or json_schema")
}

// compileCustom checks a custom schema against the limits and compiles it.
func compileCustom(raw json.RawMessage) (*jsonschema.Resolved, error) {
	if len(raw) > MaxCustomSchemaBytes {
		return nil, invalid("json_schema is %d bytes; the maximum is %d", len(raw), MaxCustomSchemaBytes)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, invalid("json_schema is not valid JSON")
	}
	if _, ok := doc.(map[string]any); !ok {
		return nil, invalid("json_schema must be an object")
	}
	if err := checkSchemaDoc(doc, 1); err != nil {
		return nil, err
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, invalid("json_schema: %v", err)
	}
	if s.Schema != "" && s.Schema != draft202012 {
		return nil, invalid("json_schema: $schema must be %s", draft202012)
	}
	rs, err := s.Resolve(nil) // nil Loader: remote references fail
	if err != nil {
		return nil, invalid("json_schema does not compile: %v", err)
	}
	return rs, nil
}

// checkSchemaDoc enforces depth and reference limits on the decoded schema.
func checkSchemaDoc(v any, depth int) error {
	if depth > MaxSchemaDepth {
		return invalid("json_schema is nested deeper than %d levels", MaxSchemaDepth)
	}
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			switch k {
			case "$id", "$dynamicRef", "$dynamicAnchor", "$recursiveRef":
				return invalid("json_schema must not use %s", k)
			case "$ref":
				ref, ok := child.(string)
				if !ok || !strings.HasPrefix(ref, "#") {
					return invalid("json_schema may only use local references (#/...), not %v", child)
				}
			}
			if err := checkSchemaDoc(child, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range x {
			if err := checkSchemaDoc(child, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidateEntry checks the typed part of an entry: which category may use
// the schema, and that data matches it (spec/templates.md).
func ValidateEntry(category string, schemaRaw, dataRaw json.RawMessage) error {
	form, err := ParseSchema(schemaRaw)
	if err != nil {
		return err
	}
	hasData := !IsNull(dataRaw)
	if form == nil {
		if hasData {
			return invalid("value.data needs a schema")
		}
		return nil
	}
	if category != categoryExpectation && category != categoryBoundary {
		return invalid("typed entries are allowed for expectations and boundaries only, not %q", category)
	}
	if form.Template != "" {
		t := templates[form.Template]
		if !slices.Contains(t.categories, category) {
			return invalid("template %s is for %s entries, not %q", form.Template, strings.Join(t.categories, " or "), category)
		}
		if !hasData {
			return invalid("template %s needs value.data", form.Template)
		}
		return t.validateData(dataRaw)
	}
	// Custom schema.
	if category == categoryExpectation {
		if hasData {
			return invalid("a custom-schema expectation has no value.data: its schema describes the check result")
		}
		return nil
	}
	if !hasData {
		return invalid("a custom-schema boundary needs value.data")
	}
	if err := validateAgainst(form.resolved, dataRaw); err != nil {
		return invalid("value.data does not match json_schema: %v", err)
	}
	return nil
}

func validateAgainst(rs *jsonschema.Resolved, raw json.RawMessage) error {
	var inst any
	if err := json.Unmarshal(raw, &inst); err != nil {
		return fmt.Errorf("not valid JSON")
	}
	return rs.Validate(inst)
}

// Outcome is the result of a check.
type Outcome struct {
	Pass       bool     `json:"pass"`
	Errors     []string `json:"errors"`
	ErrorCount int      `json:"error_count"`
}

func outcome(errs []string) Outcome {
	o := Outcome{Pass: len(errs) == 0, ErrorCount: len(errs), Errors: errs}
	if o.Errors == nil {
		o.Errors = []string{}
	}
	if len(o.Errors) > MaxReportedErrors {
		o.Errors = o.Errors[:MaxReportedErrors]
	}
	return o
}

// Check checks result against an expectation's contract. It returns
// ErrNotCheckable for free text and for non-expectation forms, and an
// ErrInvalid error for a malformed result (not JSON, too large, or not
// the shape the template expects).
func Check(category string, schemaRaw, dataRaw, result json.RawMessage) (Outcome, error) {
	form, err := ParseSchema(schemaRaw)
	if err != nil {
		return Outcome{}, err
	}
	if form == nil || category != categoryExpectation {
		return Outcome{}, ErrNotCheckable
	}
	if len(result) > MaxResultBytes {
		return Outcome{}, invalid("result is %d bytes; the maximum is %d", len(result), MaxResultBytes)
	}
	if !json.Valid(result) {
		return Outcome{}, invalid("result is not valid JSON")
	}
	if form.Template == "" {
		if err := validateAgainst(form.resolved, result); err != nil {
			// The validator reports the first failure (spec/templates.md).
			return outcome([]string{err.Error()}), nil
		}
		return outcome(nil), nil
	}
	t := templates[form.Template]
	if t.check == nil {
		return Outcome{}, ErrNotCheckable
	}
	return t.check(t, dataRaw, result)
}

// Compare orders two boundaries by strictness. ok is false if they cannot
// be compared; otherwise cmp > 0 means a is stricter, cmp < 0 means b is,
// and 0 means equally strict (spec/templates.md, ADR-0010).
func Compare(aSchema, aData, bSchema, bData json.RawMessage) (cmp int, ok bool) {
	fa, errA := ParseSchema(aSchema)
	fb, errB := ParseSchema(bSchema)
	if errA != nil || errB != nil || fa == nil || fb == nil || fa.Template == "" || fa.Template != fb.Template {
		return 0, false
	}
	t := templates[fa.Template]
	if t.compare == nil {
		return 0, false
	}
	return t.compare(aData, bData)
}

// ---- templates

type template struct {
	categories   []string
	dataSchema   string
	resultSchema string
	extra        func(data json.RawMessage) error // checks JSON Schema cannot express
	check        func(t *template, data, result json.RawMessage) (Outcome, error)
	compare      func(a, b json.RawMessage) (int, bool)

	once           sync.Once
	data, res      *jsonschema.Resolved
	compileFailure error
}

func (t *template) compile() error {
	t.once.Do(func() {
		comp := func(src string) *jsonschema.Resolved {
			if src == "" || t.compileFailure != nil {
				return nil
			}
			var s jsonschema.Schema
			if err := json.Unmarshal([]byte(src), &s); err != nil {
				t.compileFailure = err
				return nil
			}
			rs, err := s.Resolve(nil)
			if err != nil {
				t.compileFailure = err
			}
			return rs
		}
		t.data, t.res = comp(t.dataSchema), comp(t.resultSchema)
	})
	return t.compileFailure
}

func (t *template) validateData(raw json.RawMessage) error {
	if err := t.compile(); err != nil {
		panic("contracts: built-in template does not compile: " + err.Error())
	}
	if err := validateAgainst(t.data, raw); err != nil {
		return invalid("value.data: %v", err)
	}
	if t.extra != nil {
		return t.extra(raw)
	}
	return nil
}

func (t *template) validateResult(raw json.RawMessage) error {
	if err := t.compile(); err != nil {
		panic("contracts: built-in template does not compile: " + err.Error())
	}
	if err := validateAgainst(t.res, raw); err != nil {
		return invalid("result: %v", err)
	}
	return nil
}

const idPattern = `^[a-z][a-z0-9_.-]{0,63}$`

var templates = map[string]*template{
	Checklist: {
		categories: []string{categoryExpectation},
		dataSchema: `{"type":"object","additionalProperties":false,"required":["items"],"properties":{
			"items":{"type":"array","minItems":1,"maxItems":50,"items":{"type":"object","additionalProperties":false,
				"required":["id","text"],"properties":{"id":{"type":"string","pattern":"` + idPattern + `"},
				"text":{"type":"string","minLength":1,"maxLength":256}}}}}}`,
		resultSchema: `{"type":"object","additionalProperties":false,"required":["done"],"properties":{
			"done":{"type":"array","uniqueItems":true,"items":{"type":"string"}}}}`,
		extra:   checklistUniqueIDs,
		check:   checkChecklist,
		compare: nil,
	},
	ForbiddenActions: {
		categories: []string{categoryBoundary},
		dataSchema: `{"type":"object","additionalProperties":false,"required":["actions"],"properties":{
			"actions":{"type":"array","minItems":1,"maxItems":100,"uniqueItems":true,
				"items":{"type":"string","pattern":"^[a-z][a-z0-9_.:/*-]{0,127}$"}}}}`,
		compare: compareForbidden,
	},
	NumericLimit: {
		categories: []string{categoryExpectation, categoryBoundary},
		dataSchema: `{"type":"object","additionalProperties":false,"required":["metric","unit","bound","value"],"properties":{
			"metric":{"type":"string","pattern":"` + idPattern + `"},
			"unit":{"type":"string","minLength":1,"maxLength":32},
			"bound":{"enum":["max","min"]},
			"value":{"type":"number"}}}`,
		resultSchema: `{"type":"object","additionalProperties":false,"required":["value"],"properties":{"value":{"type":"number"}}}`,
		check:        checkNumeric,
		compare:      compareNumeric,
	},
}

// Comparable reports whether boundaries of this template can be compared.
func Comparable(template string) bool {
	t, ok := templates[template]
	return ok && t.compare != nil
}

// Templates returns the template names in a stable order.
func Templates() []string { return []string{Checklist, ForbiddenActions, NumericLimit} }

// TemplateCategories returns the categories a template is for.
func TemplateCategories(name string) []string {
	if t, ok := templates[name]; ok {
		return slices.Clone(t.categories)
	}
	return nil
}

type checklistData struct {
	Items []struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	} `json:"items"`
}

func checklistUniqueIDs(raw json.RawMessage) error {
	var d checklistData
	if err := json.Unmarshal(raw, &d); err != nil {
		return invalid("value.data: %v", err)
	}
	seen := map[string]bool{}
	for _, it := range d.Items {
		if seen[it.ID] {
			return invalid("value.data: checklist item id %q is repeated", it.ID)
		}
		seen[it.ID] = true
	}
	return nil
}

func checkChecklist(t *template, data, result json.RawMessage) (Outcome, error) {
	if err := t.validateResult(result); err != nil {
		return Outcome{}, err
	}
	var d checklistData
	var r struct {
		Done []string `json:"done"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return Outcome{}, invalid("stored checklist: %v", err)
	}
	_ = json.Unmarshal(result, &r)
	done := map[string]bool{}
	for _, id := range r.Done {
		done[id] = true
	}
	known := map[string]bool{}
	var errs []string
	for _, it := range d.Items {
		known[it.ID] = true
		if !done[it.ID] {
			errs = append(errs, fmt.Sprintf("missing item %q (%s)", it.ID, it.Text))
		}
	}
	for _, id := range r.Done {
		if !known[id] {
			errs = append(errs, fmt.Sprintf("unknown item %q", id))
		}
	}
	return outcome(errs), nil
}

type numericData struct {
	Metric string  `json:"metric"`
	Unit   string  `json:"unit"`
	Bound  string  `json:"bound"`
	Value  float64 `json:"value"`
}

func checkNumeric(t *template, data, result json.RawMessage) (Outcome, error) {
	if err := t.validateResult(result); err != nil {
		return Outcome{}, err
	}
	var d numericData
	var r struct {
		Value float64 `json:"value"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return Outcome{}, invalid("stored limit: %v", err)
	}
	_ = json.Unmarshal(result, &r)
	switch {
	case math.IsNaN(r.Value) || math.IsInf(r.Value, 0):
		return outcome([]string{"value is not a finite number"}), nil
	case d.Bound == "max" && r.Value > d.Value:
		return outcome([]string{fmt.Sprintf("%s %s is above the maximum of %s", num(r.Value), d.Unit, num(d.Value))}), nil
	case d.Bound == "min" && r.Value < d.Value:
		return outcome([]string{fmt.Sprintf("%s %s is below the minimum of %s", num(r.Value), d.Unit, num(d.Value))}), nil
	}
	return outcome(nil), nil
}

func num(f float64) string { return fmt.Sprint(f) }

func compareForbidden(a, b json.RawMessage) (int, bool) {
	var da, db struct {
		Actions []string `json:"actions"`
	}
	if json.Unmarshal(a, &da) != nil || json.Unmarshal(b, &db) != nil {
		return 0, false
	}
	aSupB, bSupA := superset(da.Actions, db.Actions), superset(db.Actions, da.Actions)
	switch {
	case aSupB && bSupA:
		return 0, true
	case aSupB:
		return 1, true
	case bSupA:
		return -1, true
	}
	return 0, false
}

func superset(a, b []string) bool {
	for _, x := range b {
		if !slices.Contains(a, x) {
			return false
		}
	}
	return true
}

func compareNumeric(a, b json.RawMessage) (int, bool) {
	var da, db numericData
	if json.Unmarshal(a, &da) != nil || json.Unmarshal(b, &db) != nil {
		return 0, false
	}
	if da.Metric != db.Metric || da.Unit != db.Unit || da.Bound != db.Bound {
		return 0, false
	}
	switch {
	case da.Value == db.Value:
		return 0, true
	case (da.Bound == "max") == (da.Value < db.Value):
		return 1, true
	default:
		return -1, true
	}
}
