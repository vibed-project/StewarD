package authz

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakePDP answers AuthZEN evaluations: a resource id in deny is denied
// with the given context, everything else allowed.
type fakePDP struct {
	deny  map[string]map[string]any
	calls atomic.Int32
	auth  atomic.Value // last Authorization header
	reqs  atomic.Value // last body
	delay time.Duration
	// raw, when set, is written instead of a computed answer.
	raw    string
	status int
}

func (f *fakePDP) answer(r Request) map[string]any {
	if c, ok := f.deny[r.Resource.ID]; ok {
		return map[string]any{"decision": false, "context": c}
	}
	return map[string]any{"decision": true}
}

func (f *fakePDP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls.Add(1)
	f.auth.Store(r.Header.Get("Authorization"))
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	if f.raw != "" {
		w.Write([]byte(f.raw))
		return
	}
	switch r.URL.Path {
	case EvaluationPath:
		var req Request
		json.NewDecoder(r.Body).Decode(&req)
		f.reqs.Store([]Request{req})
		json.NewEncoder(w).Encode(f.answer(req))
	case EvaluationsPath:
		var body struct{ Evaluations []Request }
		json.NewDecoder(r.Body).Decode(&body)
		f.reqs.Store(body.Evaluations)
		out := []map[string]any{}
		for _, e := range body.Evaluations {
			out = append(out, f.answer(e))
		}
		json.NewEncoder(w).Encode(map[string]any{"evaluations": out})
	default:
		http.NotFound(w, r)
	}
}

func req(id string) Request {
	return Request{Subject: Entity{Type: "agent", ID: "codex"}, Action: Action{Name: "read"},
		Resource: Entity{Type: "steward_entries", ID: id}}
}

func start(t *testing.T, f *fakePDP) *PDP {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &PDP{BaseURL: srv.URL, Client: srv.Client(), Timeout: time.Second, Batch: true}
}

func TestEvaluate(t *testing.T) {
	for _, batch := range []bool{true, false} {
		f := &fakePDP{deny: map[string]map[string]any{
			"context@user": {"reason_user": map[string]any{"de": "Nein", "en-403": "Health data stays with HR."}},
		}}
		p := start(t, f)
		p.Batch, p.Token = batch, "pdp-secret"
		got, err := p.Evaluate(context.Background(), []Request{req("style@user"), req("context@user")})
		if err != nil {
			t.Fatal(err)
		}
		if !got[0].Allow || got[1].Allow || got[1].Reason != "Health data stays with HR." {
			t.Errorf("batch=%v: %+v", batch, got)
		}
		if a := f.auth.Load(); a != "Bearer pdp-secret" {
			t.Errorf("batch=%v: Authorization %q", batch, a)
		}
		want := int32(1)
		if !batch {
			want = 2
		}
		if n := f.calls.Load(); n != want {
			t.Errorf("batch=%v: %d calls, want %d", batch, n, want)
		}
	}
}

// Every failure is ErrUnavailable: the caller then denies the read.
func TestEvaluateFailsClosed(t *testing.T) {
	for name, f := range map[string]*fakePDP{
		"timeout":        {delay: 300 * time.Millisecond},
		"error status":   {status: http.StatusInternalServerError},
		"forbidden":      {status: http.StatusForbidden},
		"not JSON":       {raw: "<html>"},
		"too few":        {raw: `{"evaluations":[{"decision":true}]}`},
		"no decision":    {raw: `{"evaluations":[{},{}]}`},
		"wrong type":     {raw: `{"evaluations":[{"decision":"yes"},{"decision":true}]}`},
		"empty response": {raw: " "},
	} {
		p := start(t, f)
		p.Timeout = 100 * time.Millisecond
		got, err := p.Evaluate(context.Background(), []Request{req("a"), req("b")})
		if !errors.Is(err, ErrUnavailable) || got != nil {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	// Nobody listening.
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	p := &PDP{BaseURL: url, Timeout: time.Second, Batch: true, Token: "pdp-secret"}
	_, err := p.Evaluate(context.Background(), []Request{req("a")})
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("unreachable: %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "pdp-secret") {
		t.Error("error echoes the token")
	}
}

func TestCache(t *testing.T) {
	f := &fakePDP{deny: map[string]map[string]any{"b": nil}}
	p := start(t, f)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p.Now = func() time.Time { return now }
	p.CacheTTL = time.Minute
	for range 3 {
		got, err := p.Evaluate(context.Background(), []Request{req("a"), req("b")})
		if err != nil || !got[0].Allow || got[1].Allow {
			t.Fatalf("%+v %v", got, err)
		}
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("%d calls within the cache time, want 1", n)
	}
	// A new request asks only for what is not cached.
	if _, err := p.Evaluate(context.Background(), []Request{req("a"), req("c")}); err != nil {
		t.Fatal(err)
	}
	if got := f.reqs.Load().([]Request); len(got) != 1 || got[0].Resource.ID != "c" {
		t.Errorf("asked again for %+v", got)
	}
	now = now.Add(time.Minute)
	p.Evaluate(context.Background(), []Request{req("a")})
	if n := f.calls.Load(); n != 3 {
		t.Errorf("%d calls after the cache time, want 3", n)
	}
	// Failures are not cached.
	f.status = http.StatusBadGateway
	now = now.Add(time.Hour)
	if _, err := p.Evaluate(context.Background(), []Request{req("a")}); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	f.status = 0
	if got, err := p.Evaluate(context.Background(), []Request{req("a")}); err != nil || !got[0].Allow {
		t.Errorf("after the failure: %+v %v", got, err)
	}
}

func TestNoCacheByDefault(t *testing.T) {
	f := &fakePDP{}
	p := start(t, f)
	p.Evaluate(context.Background(), []Request{req("a")})
	p.Evaluate(context.Background(), []Request{req("a")})
	if n := f.calls.Load(); n != 2 {
		t.Errorf("%d calls, want 2", n)
	}
}

func TestReasonOf(t *testing.T) {
	long := strings.Repeat("x", 300)
	for _, c := range []struct {
		ctx  map[string]any
		want string
	}{
		{nil, "denied by the organization's policy"},
		{map[string]any{"reason_admin": map[string]any{"en": "policy C076E82F"}}, "denied by the organization's policy"},
		{map[string]any{"reason_user": "Not during an audit."}, "Not during an audit."},
		{map[string]any{"reason_user": map[string]any{"fr": "Non", "en": "No"}}, "No"},
		{map[string]any{"reason_user": map[string]any{"fr": "Non"}}, "Non"},
		{map[string]any{"reason_user": 42}, "denied by the organization's policy"},
	} {
		if got := reasonOf(c.ctx); got != c.want {
			t.Errorf("reasonOf(%v) = %q, want %q", c.ctx, got, c.want)
		}
	}
	if got := []rune(reasonOf(map[string]any{"reason_user": long})); len(got) != 256 {
		t.Errorf("long reason: %d runes", len(got))
	}
}
