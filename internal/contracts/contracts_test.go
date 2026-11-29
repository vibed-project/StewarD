package contracts

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func raw(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

const (
	tChecklist = `{"template":"checklist"}`
	tForbidden = `{"template":"forbidden_actions"}`
	tNumeric   = `{"template":"numeric_limit"}`
)

func custom(s string) string { return `{"json_schema":` + s + `}` }

func TestValidateEntry(t *testing.T) {
	deep := strings.Repeat(`{"items":`, 40) + `{}` + strings.Repeat(`}`, 40)
	big := `{"description":"` + strings.Repeat("x", MaxCustomSchemaBytes) + `"}`
	tests := []struct {
		name, category, schema, data string
		wantErr                      string // "" means valid
	}{
		{"free text", "style", "", "", ""},
		{"free text with explicit null", "boundary", "null", "", ""},
		{"data without schema", "boundary", "", `{"actions":["a"]}`, "needs a schema"},
		{"checklist", "expectation", tChecklist, `{"items":[{"id":"tests","text":"Tests pass"}]}`, ""},
		{"checklist on a boundary", "boundary", tChecklist, `{"items":[{"id":"a","text":"x"}]}`, "for expectation entries"},
		{"checklist without data", "expectation", tChecklist, "", "needs value.data"},
		{"checklist empty", "expectation", tChecklist, `{"items":[]}`, "value.data"},
		{"checklist repeated id", "expectation", tChecklist, `{"items":[{"id":"a","text":"x"},{"id":"a","text":"y"}]}`, "repeated"},
		{"checklist bad id", "expectation", tChecklist, `{"items":[{"id":"Bad","text":"x"}]}`, "value.data"},
		{"checklist extra field", "expectation", tChecklist, `{"items":[{"id":"a","text":"x"}],"x":1}`, "value.data"},
		{"forbidden", "boundary", tForbidden, `{"actions":["git.push:main","email.send"]}`, ""},
		{"forbidden repeated", "boundary", tForbidden, `{"actions":["a","a"]}`, "value.data"},
		{"forbidden bad action", "boundary", tForbidden, `{"actions":["Push Main"]}`, "value.data"},
		{"forbidden on expectation", "expectation", tForbidden, `{"actions":["a"]}`, "for boundary entries"},
		{"numeric expectation", "expectation", tNumeric, `{"metric":"pr.lines","unit":"lines","bound":"max","value":400}`, ""},
		{"numeric boundary", "boundary", tNumeric, `{"metric":"cost.usd","unit":"USD","bound":"max","value":2.5}`, ""},
		{"numeric bad bound", "boundary", tNumeric, `{"metric":"m","unit":"u","bound":"most","value":1}`, "value.data"},
		{"numeric string value", "boundary", tNumeric, `{"metric":"m","unit":"u","bound":"max","value":"1"}`, "value.data"},
		{"typed style", "style", tNumeric, `{"metric":"m","unit":"u","bound":"max","value":1}`, "expectations and boundaries only"},
		{"unknown template", "boundary", `{"template":"vibes"}`, `{}`, "unknown template"},
		{"two forms", "boundary", `{"template":"checklist","json_schema":{}}`, `{}`, "exactly one"},
		{"schema not an object", "boundary", `"checklist"`, `{}`, "schema must be"},
		{"custom expectation", "expectation", custom(`{"type":"object","required":["ok"]}`), "", ""},
		{"custom expectation with data", "expectation", custom(`{"type":"object"}`), `{}`, "has no value.data"},
		{"custom boundary", "boundary", custom(`{"type":"object","required":["host"]}`), `{"host":"prod"}`, ""},
		{"custom boundary data mismatch", "boundary", custom(`{"type":"object","required":["host"]}`), `{}`, "does not match"},
		{"custom boundary without data", "boundary", custom(`{"type":"object"}`), "", "needs value.data"},
		{"custom local ref", "boundary", custom(`{"$defs":{"h":{"type":"string"}},"type":"object","properties":{"host":{"$ref":"#/$defs/h"}}}`), `{"host":"x"}`, ""},
		{"custom remote ref", "boundary", custom(`{"$ref":"https://example.com/s.json"}`), `{}`, "local references"},
		{"custom $id", "boundary", custom(`{"$id":"https://example.com/x","type":"object"}`), `{}`, "must not use $id"},
		{"custom old draft", "boundary", custom(`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object"}`), `{}`, "draft/2020-12"},
		{"custom too deep", "boundary", custom(deep), `{}`, "nested deeper"},
		{"custom too big", "boundary", custom(big), `{}`, "maximum is"},
		{"custom not an object", "boundary", custom(`true`), `{}`, "must be an object"},
		{"custom does not compile", "boundary", custom(`{"type":"object","properties":{"a":{"$ref":"#/$defs/missing"}}}`), `{}`, "does not compile"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateEntry(tt.category, raw(tt.schema), raw(tt.data))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want ErrInvalid containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestCheck(t *testing.T) {
	checklist := `{"items":[{"id":"tests","text":"Tests pass"},{"id":"docs","text":"Docs updated"}]}`
	maxLines := `{"metric":"pr.lines","unit":"lines","bound":"max","value":400}`
	minCov := `{"metric":"coverage","unit":"%","bound":"min","value":80}`
	tests := []struct {
		name, category, schema, data, result string
		pass                                 bool
		errs                                 []string
		wantErr                              error
	}{
		{"checklist all done", "expectation", tChecklist, checklist, `{"done":["docs","tests"]}`, true, nil, nil},
		{"checklist missing", "expectation", tChecklist, checklist, `{"done":["tests"]}`, false, []string{`missing item "docs" (Docs updated)`}, nil},
		{"checklist unknown", "expectation", tChecklist, checklist, `{"done":["tests","docs","lint"]}`, false, []string{`unknown item "lint"`}, nil},
		{"checklist bad shape", "expectation", tChecklist, checklist, `{"done":"tests"}`, false, nil, ErrInvalid},
		{"checklist repeated done", "expectation", tChecklist, checklist, `{"done":["tests","tests"]}`, false, nil, ErrInvalid},
		{"numeric max ok", "expectation", tNumeric, maxLines, `{"value":400}`, true, nil, nil},
		{"numeric max over", "expectation", tNumeric, maxLines, `{"value":412}`, false, []string{"412 lines is above the maximum of 400"}, nil},
		{"numeric min under", "expectation", tNumeric, minCov, `{"value":79.5}`, false, []string{"79.5 % is below the minimum of 80"}, nil},
		{"numeric min ok", "expectation", tNumeric, minCov, `{"value":91}`, true, nil, nil},
		{"numeric bad result", "expectation", tNumeric, maxLines, `{"lines":3}`, false, nil, ErrInvalid},
		{"custom pass", "expectation", custom(`{"type":"object","required":["pr_url"],"properties":{"pr_url":{"type":"string","pattern":"^https://"}}}`), "", `{"pr_url":"https://x/1"}`, true, nil, nil},
		{"custom fail", "expectation", custom(`{"type":"object","required":["pr_url"]}`), "", `{}`, false, nil, nil},
		{"result not JSON", "expectation", tNumeric, maxLines, `{`, false, nil, ErrInvalid},
		{"result too large", "expectation", custom(`{}`), "", `"` + strings.Repeat("x", MaxResultBytes) + `"`, false, nil, ErrInvalid},
		{"free text", "expectation", "", "", `{}`, false, nil, ErrNotCheckable},
		{"boundary", "boundary", tForbidden, `{"actions":["a"]}`, `{}`, false, nil, ErrNotCheckable},
		{"custom boundary", "boundary", custom(`{}`), `{}`, `{}`, false, nil, ErrNotCheckable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, err := Check(tt.category, raw(tt.schema), raw(tt.data), raw(tt.result))
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if o.Pass != tt.pass || o.ErrorCount != len(o.Errors) || (o.Pass && o.ErrorCount != 0) || (!o.Pass && o.ErrorCount == 0) {
				t.Fatalf("outcome = %+v", o)
			}
			if tt.errs != nil && fmt.Sprint(o.Errors) != fmt.Sprint(tt.errs) {
				t.Errorf("errors = %q, want %q", o.Errors, tt.errs)
			}
		})
	}
}

func TestCheckCapsReportedErrors(t *testing.T) {
	var items []string
	for i := range 30 {
		items = append(items, fmt.Sprintf(`{"id":"i%d","text":"x"}`, i))
	}
	o, err := Check("expectation", raw(tChecklist), raw(`{"items":[`+strings.Join(items, ",")+`]}`), raw(`{"done":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if o.ErrorCount != 30 || len(o.Errors) != MaxReportedErrors || o.Pass {
		t.Errorf("count %d, reported %d", o.ErrorCount, len(o.Errors))
	}
}

// Pairwise comparator cases from the matrix in spec/templates.md; the
// group rules (cases 11-14) are tested in the merge engine.
func TestCompare(t *testing.T) {
	fa := func(actions ...string) string {
		b, _ := json.Marshal(map[string]any{"actions": actions})
		return string(b)
	}
	nl := func(metric, unit, bound string, v float64) string {
		b, _ := json.Marshal(map[string]any{"metric": metric, "unit": unit, "bound": bound, "value": v})
		return string(b)
	}
	tests := []struct {
		name           string
		aS, aD, bS, bD string
		wantCmp        int
		wantOK         bool
	}{
		{"1 superset is stricter", tForbidden, fa("a", "b"), tForbidden, fa("a"), 1, true},
		{"2 subset is looser", tForbidden, fa("a"), tForbidden, fa("a", "b"), -1, true},
		{"3 overlapping sets are incomparable", tForbidden, fa("a", "b"), tForbidden, fa("a", "c"), 0, false},
		{"4 equal sets", tForbidden, fa("b", "a"), tForbidden, fa("a", "b"), 0, true},
		{"5 lower max is stricter", tNumeric, nl("pr.lines", "lines", "max", 400), tNumeric, nl("pr.lines", "lines", "max", 600), 1, true},
		{"6 higher min is stricter", tNumeric, nl("cov", "%", "min", 2), tNumeric, nl("cov", "%", "min", 3), -1, true},
		{"7a different metric", tNumeric, nl("a", "u", "max", 1), tNumeric, nl("b", "u", "max", 2), 0, false},
		{"7b different unit", tNumeric, nl("a", "u", "max", 1), tNumeric, nl("a", "v", "max", 2), 0, false},
		{"7c different bound", tNumeric, nl("a", "u", "max", 1), tNumeric, nl("a", "u", "min", 2), 0, false},
		{"7d equal limits", tNumeric, nl("a", "u", "max", 1), tNumeric, nl("a", "u", "max", 1), 0, true},
		{"8 different templates", tForbidden, fa("a"), tNumeric, nl("a", "u", "max", 1), 0, false},
		{"9 typed vs free text", tForbidden, fa("a"), "", "", 0, false},
		{"10 custom schemas", custom(`{}`), `{}`, custom(`{}`), `{}`, 0, false},
		{"checklist has no comparator", tChecklist, `{"items":[{"id":"a","text":"x"}]}`, tChecklist, `{"items":[{"id":"a","text":"x"}]}`, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmp, ok := Compare(raw(tt.aS), raw(tt.aD), raw(tt.bS), raw(tt.bD))
			if cmp != tt.wantCmp || ok != tt.wantOK {
				t.Fatalf("Compare = %d %v, want %d %v", cmp, ok, tt.wantCmp, tt.wantOK)
			}
			// Antisymmetry.
			rc, rok := Compare(raw(tt.bS), raw(tt.bD), raw(tt.aS), raw(tt.aD))
			if rok != ok || rc != -cmp {
				t.Errorf("reverse = %d %v", rc, rok)
			}
		})
	}
}

func TestBuiltInTemplatesCompile(t *testing.T) {
	for _, name := range Templates() {
		if err := templates[name].compile(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(TemplateCategories(name)) == 0 {
			t.Errorf("%s has no categories", name)
		}
	}
}
