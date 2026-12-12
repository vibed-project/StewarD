package sqlite

import (
	"path/filepath"
	"testing"

	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/storetest"
)

func TestConformance(t *testing.T) {
	storetest.Run(t, storetest.Harness{
		Open: func(t *testing.T) store.Store { return open(t) },
		OpenHandles: func(t *testing.T, n int) []store.Store {
			path := filepath.Join(t.TempDir(), "steward.db")
			out := make([]store.Store, n)
			for i := range out {
				out[i] = openAt(t, path)
			}
			return out
		},
	})
}
