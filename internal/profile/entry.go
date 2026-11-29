package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Category is the kind of statement an entry makes.
type Category string

const (
	CategoryStyle       Category = "style"
	CategoryPreference  Category = "preference"
	CategoryExpectation Category = "expectation"
	CategoryBoundary    Category = "boundary"
	CategoryContext     Category = "context"
)

// categoryOrder is the delivery order of categories in a resolved view.
var categoryOrder = map[Category]int{
	CategoryBoundary:    0,
	CategoryStyle:       1,
	CategoryPreference:  2,
	CategoryExpectation: 3,
	CategoryContext:     4,
}

// Categories returns all categories in delivery order.
func Categories() []Category {
	return []Category{CategoryBoundary, CategoryStyle, CategoryPreference, CategoryExpectation, CategoryContext}
}

// Order returns c's position in delivery order (0 = boundary), or -1.
func (c Category) Order() int {
	if o, ok := categoryOrder[c]; ok {
		return o
	}
	return -1
}

// Valid reports whether c is a known category.
func (c Category) Valid() bool { _, ok := categoryOrder[c]; return ok }

// Sensitivity controls whether an entry can be part of a resolve.
type Sensitivity string

const (
	SensitivityPublic     Sensitivity = "public"
	SensitivityNormal     Sensitivity = "normal"
	SensitivityRestricted Sensitivity = "restricted"
)

// Valid reports whether s is a known sensitivity.
func (s Sensitivity) Valid() bool {
	switch s {
	case SensitivityPublic, SensitivityNormal, SensitivityRestricted:
		return true
	}
	return false
}

// SourceUser marks an entry the user wrote directly.
const SourceUser = "user"

// sourceProposalPrefix marks an entry created by approving an agent proposal.
const sourceProposalPrefix = "agent_proposal:"

// MaxTextLen is the maximum length of an entry's text, in characters.
const MaxTextLen = 4096

var keyPattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// Value is an entry's content. M1 carries free text only (ADR-0002).
type Value struct {
	Text string `json:"text"`
}

// Entry is one statement authored by the user.
type Entry struct {
	ID          string          `json:"id"`
	OwnerID     string          `json:"owner_id"`
	Scope       Scope           `json:"scope"`
	Category    Category        `json:"category"`
	Key         string          `json:"key,omitempty"`
	Value       Value           `json:"value"`
	Schema      json.RawMessage `json:"schema"`
	Sensitivity Sensitivity     `json:"sensitivity"`
	Source      string          `json:"source"`
	Version     int             `json:"version"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	DeletedAt   *time.Time      `json:"deleted_at,omitempty"`
}

// Deleted reports whether the entry is soft-deleted.
func (e Entry) Deleted() bool { return e.DeletedAt != nil }

// ValidationError lists every problem found in an entry.
type ValidationError struct {
	Problems []string
}

func (v *ValidationError) Error() string {
	return "invalid profile entry: " + strings.Join(v.Problems, "; ")
}

// ErrInvalid matches any *ValidationError via errors.Is.
var ErrInvalid = errors.New("invalid profile entry")

func (v *ValidationError) Is(target error) bool { return target == ErrInvalid }

// ValidateContent checks the fields a user supplies when writing an entry:
// scope, category, key, value, schema, sensitivity and source. Store-managed
// fields (id, owner, version, timestamps) are not checked here.
func (e Entry) ValidateContent() error {
	var p []string
	if e.Scope.IsZero() {
		p = append(p, "scope is required")
	} else if parsed, err := ParseScope(e.Scope.String()); err != nil || parsed != e.Scope {
		p = append(p, fmt.Sprintf("invalid scope %q", e.Scope.String()))
	}
	if !e.Category.Valid() {
		p = append(p, fmt.Sprintf("unknown category %q", e.Category))
	}
	if e.Key != "" && !keyPattern.MatchString(e.Key) {
		p = append(p, fmt.Sprintf("key %q must match %s", e.Key, keyPattern))
	}
	if strings.TrimSpace(e.Value.Text) == "" {
		p = append(p, "value.text is required")
	} else if n := utf8.RuneCountInString(e.Value.Text); n > MaxTextLen {
		p = append(p, fmt.Sprintf("value.text is %d characters, maximum is %d", n, MaxTextLen))
	}
	if !schemaIsNull(e.Schema) {
		p = append(p, "schema must be null (typed entries arrive in M3)")
	}
	if !e.Sensitivity.Valid() {
		p = append(p, fmt.Sprintf("unknown sensitivity %q", e.Sensitivity))
	}
	if !validSource(e.Source) {
		p = append(p, fmt.Sprintf("source %q must be %q or %q<agent_id>", e.Source, SourceUser, sourceProposalPrefix))
	}
	if len(p) > 0 {
		return &ValidationError{Problems: p}
	}
	return nil
}

func schemaIsNull(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || bytes.Equal(t, []byte("null"))
}

func validSource(s string) bool {
	if s == SourceUser {
		return true
	}
	id, ok := strings.CutPrefix(s, sourceProposalPrefix)
	return ok && idPattern.MatchString(id)
}
