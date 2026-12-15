package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/resolve"
)

// An agent sees what its request did wrong, and nothing about StewarD's
// own failures, which are logged.
func TestToolErr(t *testing.T) {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))

	for _, known := range []error{resolve.ErrInvalidRequest, resolve.ErrNotAllowed, proposals.ErrInvalid, proposals.ErrTooMany, context.Canceled} {
		err := fmt.Errorf("resolve: %w: details", known)
		if got := toolErr("resolve", err); got != err {
			t.Errorf("%v became %v", err, got)
		}
	}
	if log.Len() != 0 {
		t.Errorf("a refusal was logged as a failure: %s", log.String())
	}
	got := toolErr("resolve", errors.New("resolve: postgres: entry E1 value: cannot decrypt"))
	if strings.Contains(got.Error(), "E1") || strings.Contains(got.Error(), "decrypt") {
		t.Errorf("the agent sees %v", got)
	}
	if !strings.Contains(log.String(), "entry E1 value") || !strings.Contains(log.String(), "tool=resolve") {
		t.Errorf("log = %s", log.String())
	}
}
