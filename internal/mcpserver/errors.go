package mcpserver

import (
	"context"
	"errors"
	"log/slog"

	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/resolve"
)

// errInternal is all an agent learns about a failure that is not about
// its request.
var errInternal = errors.New("StewarD could not answer because of an internal error; nothing was delivered or changed. Ask the user to check StewarD's log")

// toolErr returns the error an agent gets for err: what its request did
// wrong as it is, and anything else as errInternal, with the details in
// the log.
func toolErr(tool string, err error) error {
	for _, known := range []error{resolve.ErrInvalidRequest, resolve.ErrNotAllowed,
		proposals.ErrInvalid, proposals.ErrTooMany, context.Canceled} {
		if errors.Is(err, known) {
			return err
		}
	}
	slog.Error("agent request failed", "tool", tool, "err", err)
	return errInternal
}
