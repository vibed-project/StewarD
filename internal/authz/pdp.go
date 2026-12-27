package authz

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// AuthZEN Authorization API 1.0 endpoints, relative to the PDP's base URL.
const (
	EvaluationPath  = "/access/v1/evaluation"
	EvaluationsPath = "/access/v1/evaluations"
)

// DefaultTimeout bounds one Evaluate call when PDP.Timeout is not set.
const DefaultTimeout = 2 * time.Second

const (
	maxResponseBytes = 1 << 20
	maxReasonRunes   = 256
	maxCacheEntries  = 10000
)

// PDP asks a policy decision point through the AuthZEN API. It never
// widens: the caller only asks about what the grant already allows, and
// any failure is ErrUnavailable, which the caller treats as a denial.
type PDP struct {
	// BaseURL is the PDP's base URL, without a trailing slash.
	BaseURL string
	// Client sends the requests; its transport carries any TLS settings.
	Client *http.Client
	// Token, when set, is sent as a bearer token.
	Token string
	// Timeout bounds one Evaluate call, all requests included.
	Timeout time.Duration
	// Batch sends one batch evaluation instead of one request each.
	Batch bool
	// CacheTTL keeps definite answers for this long, keyed by the whole
	// request; 0 turns the cache off.
	CacheTTL time.Duration
	// Now is the cache's clock; nil means time.Now.
	Now func() time.Time

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	d   Decision
	exp time.Time
}

type wireDecision struct {
	Decision *bool          `json:"decision"`
	Context  map[string]any `json:"context"`
}

// Evaluate implements Decider.
func (p *PDP) Evaluate(ctx context.Context, reqs []Request) ([]Decision, error) {
	out := make([]Decision, len(reqs))
	keys := make([]string, len(reqs))
	var ask []int // indexes not answered from the cache
	for i, r := range reqs {
		b, err := json.Marshal(r)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		keys[i] = string(b)
		if d, ok := p.cached(keys[i]); ok {
			out[i] = d
			continue
		}
		ask = append(ask, i)
	}
	if len(ask) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	var got []wireDecision
	if p.Batch {
		batch := make([]Request, len(ask))
		for j, i := range ask {
			batch[j] = reqs[i]
		}
		var resp struct {
			Evaluations []wireDecision `json:"evaluations"`
		}
		if err := p.post(ctx, EvaluationsPath, map[string]any{"evaluations": batch}, &resp); err != nil {
			return nil, err
		}
		if len(resp.Evaluations) != len(ask) {
			return nil, fmt.Errorf("%w: %d answers to %d evaluations", ErrUnavailable, len(resp.Evaluations), len(ask))
		}
		got = resp.Evaluations
	} else {
		for _, i := range ask {
			var resp wireDecision
			if err := p.post(ctx, EvaluationPath, reqs[i], &resp); err != nil {
				return nil, err
			}
			got = append(got, resp)
		}
	}
	for j, i := range ask {
		if got[j].Decision == nil {
			return nil, fmt.Errorf("%w: an answer has no decision", ErrUnavailable)
		}
		d := Decision{Allow: *got[j].Decision}
		if !d.Allow {
			d.Reason = reasonOf(got[j].Context)
		}
		out[i] = d
		p.store(keys[i], d)
	}
	return out, nil
}

func (p *PDP) post(ctx context.Context, path string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+path, bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if p.Token != "" {
		req.Header.Set("Authorization", "Bearer "+p.Token)
	}
	client := p.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%w: no answer within %s", ErrUnavailable, p.timeout())
		}
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes))
	if err := dec.Decode(out); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%w: no answer within %s", ErrUnavailable, p.timeout())
		}
		return fmt.Errorf("%w: the answer does not parse", ErrUnavailable)
	}
	return nil
}

func (p *PDP) timeout() time.Duration {
	if p.Timeout <= 0 {
		return DefaultTimeout
	}
	return p.Timeout
}

func (p *PDP) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *PDP) cached(key string) (Decision, bool) {
	if p.CacheTTL <= 0 {
		return Decision{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.cache[key]
	if !ok || !p.now().Before(c.exp) {
		delete(p.cache, key)
		return Decision{}, false
	}
	return c.d, true
}

func (p *PDP) store(key string, d Decision) {
	if p.CacheTTL <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cache == nil || len(p.cache) >= maxCacheEntries {
		p.cache = map[string]cached{}
	}
	p.cache[key] = cached{d: d, exp: p.now().Add(p.CacheTTL)}
}

// reasonOf takes the reason meant for the user from an AuthZEN answer's
// context: reason_user, a string or a map by language ("en" first).
func reasonOf(c map[string]any) string {
	var r string
	switch v := c["reason_user"].(type) {
	case string:
		r = v
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			ei, ej := strings.HasPrefix(keys[i], "en"), strings.HasPrefix(keys[j], "en")
			if ei != ej {
				return ei
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys {
			if s, ok := v[k].(string); ok && strings.TrimSpace(s) != "" {
				r = s
				break
			}
		}
	}
	r = strings.TrimSpace(r)
	if r == "" {
		return "denied by the organization's policy"
	}
	if utf8.RuneCountInString(r) > maxReasonRunes {
		r = string([]rune(r)[:maxReasonRunes-1]) + "…"
	}
	return r
}
