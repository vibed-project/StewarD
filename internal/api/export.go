package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/vibed-project/StewarD/internal/export"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/version"
)

// Export is POST, not GET: it appends to the ledger, and the
// cross-origin protection covers only non-safe methods (spec/export.md).

func (h *Handler) mode() string {
	if h.shared != nil {
		return "shared"
	}
	return "local"
}

// exportOwn exports the caller's own owner, with its ledger.
func (h *Handler) exportOwn(w http.ResponseWriter, r *http.Request) {
	h.writeExport(w, r, export.Options{Space: export.SpaceUser, OwnerID: h.owner(r), Client: ledger.ClientREST})
}

// exportSpace exports an org or team space; space() has checked that the
// caller administers it.
func (h *Handler) exportSpace(w http.ResponseWriter, r *http.Request, s spaceRef) {
	sp := export.SpaceOrg
	if s.kind == profile.ScopeTeam {
		sp = export.SpaceTeam
	}
	h.writeExport(w, r, export.Options{Space: sp, OwnerID: s.owner})
}

func (h *Handler) writeExport(w http.ResponseWriter, r *http.Request, o export.Options) {
	o.Mode, o.ServerVersion, o.Now = h.mode(), version.Version, time.Now()
	d, err := export.Build(r.Context(), h.store, o)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="steward-export-%s-%s.json"`,
		o.Space, o.Now.UTC().Format("20060102T150405Z")))
	w.WriteHeader(http.StatusOK)
	_ = export.Write(w, d)
}
