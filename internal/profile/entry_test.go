package profile

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func validEntry() Entry {
	return Entry{
		Scope:       UserScope(),
		Category:    CategoryBoundary,
		Key:         "git.push_main",
		Value:       Value{Text: "Never push to main."},
		Sensitivity: SensitivityNormal,
		Source:      SourceUser,
	}
}

func TestValidateContent(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Entry)
		wantErr string // empty: valid
	}{
		{name: "valid", mutate: func(*Entry) {}},
		{name: "unkeyed is valid", mutate: func(e *Entry) { e.Key = "" }},
		{name: "explicit null schema", mutate: func(e *Entry) { e.Schema = json.RawMessage(" null ") }},
		{name: "proposal source", mutate: func(e *Entry) { e.Source = "agent_proposal:codex" }},
		{name: "max length text", mutate: func(e *Entry) { e.Value.Text = strings.Repeat("ü", MaxTextLen) }},
		{name: "missing scope", mutate: func(e *Entry) { e.Scope = Scope{} }, wantErr: "scope is required"},
		{name: "user scope with id", mutate: func(e *Entry) { e.Scope = Scope{Kind: ScopeUser, ID: "x"} }, wantErr: `invalid scope "user:x"`},
		{name: "agent scope without id", mutate: func(e *Entry) { e.Scope = Scope{Kind: ScopeAgent} }, wantErr: `invalid scope "agent"`},
		{name: "unknown scope kind", mutate: func(e *Entry) { e.Scope = Scope{Kind: "global"} }, wantErr: `invalid scope "global"`},
		{name: "unknown category", mutate: func(e *Entry) { e.Category = "mood" }, wantErr: `unknown category "mood"`},
		{name: "bad key", mutate: func(e *Entry) { e.Key = "Git Push" }, wantErr: "key"},
		{name: "empty text", mutate: func(e *Entry) { e.Value.Text = "  \n" }, wantErr: "value.text is required"},
		{name: "text too long", mutate: func(e *Entry) { e.Value.Text = strings.Repeat("a", MaxTextLen+1) }, wantErr: "maximum is 4096"},
		{name: "schema without a form", mutate: func(e *Entry) { e.Schema = json.RawMessage(`{"type":"object"}`) }, wantErr: "template or json_schema"},
		{name: "typed boundary", mutate: func(e *Entry) {
			e.Category, e.Schema, e.Value.Data = CategoryBoundary, json.RawMessage(`{"template":"forbidden_actions"}`), json.RawMessage(`{"actions":["git.push:main"]}`)
		}},
		{name: "typed data invalid", mutate: func(e *Entry) {
			e.Category, e.Schema, e.Value.Data = CategoryBoundary, json.RawMessage(`{"template":"forbidden_actions"}`), json.RawMessage(`{"actions":[]}`)
		}, wantErr: "value.data"},
		{name: "typed style", mutate: func(e *Entry) {
			e.Category, e.Schema, e.Value.Data = CategoryStyle, json.RawMessage(`{"template":"checklist"}`), json.RawMessage(`{"items":[{"id":"a","text":"x"}]}`)
		}, wantErr: "expectations and boundaries only"},
		{name: "data without schema", mutate: func(e *Entry) { e.Value.Data = json.RawMessage(`{"x":1}`) }, wantErr: "needs a schema"},
		{name: "unknown sensitivity", mutate: func(e *Entry) { e.Sensitivity = "secret" }, wantErr: "unknown sensitivity"},
		{name: "empty source", mutate: func(e *Entry) { e.Source = "" }, wantErr: "source"},
		{name: "proposal without agent", mutate: func(e *Entry) { e.Source = "agent_proposal:" }, wantErr: "source"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := validEntry()
			tt.mutate(&e)
			err := e.ValidateContent()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tt.wantErr)
			}
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("errors.Is(err, ErrInvalid) = false")
			}
		})
	}
}

func TestValidateContentReportsAllProblems(t *testing.T) {
	err := Entry{}.ValidateContent()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error = %v, want *ValidationError", err)
	}
	if len(ve.Problems) != 5 { // scope, category, text, sensitivity, source
		t.Errorf("got %d problems, want 5: %v", len(ve.Problems), ve.Problems)
	}
}

func TestEntryJSONMatchesSpecShape(t *testing.T) {
	ts := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	e := validEntry()
	e.ID, e.OwnerID, e.Version, e.CreatedAt, e.UpdatedAt = "01JABC", "local", 1, ts, ts
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "owner_id", "scope", "category", "key", "value", "schema", "sensitivity", "source", "version", "created_at", "updated_at"} {
		if _, ok := m[k]; !ok {
			t.Errorf("JSON is missing %q: %s", k, b)
		}
	}
	if m["schema"] != nil {
		t.Errorf("schema = %v, want null", m["schema"])
	}
	if _, ok := m["deleted_at"]; ok {
		t.Errorf("deleted_at present on a live entry: %s", b)
	}
	var back Entry
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Scope != e.Scope || !reflect.DeepEqual(back.Value, e.Value) || !back.CreatedAt.Equal(ts) {
		t.Errorf("round trip = %+v, want %+v", back, e)
	}
}
