package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/vibed-project/StewarD/internal/export"
	"github.com/vibed-project/StewarD/internal/importer"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
)

// importOwn imports an export into the caller's own, empty profile
// (spec/export.md, Import). The body is the export file itself.
func (h *Handler) importOwn(w http.ResponseWriter, r *http.Request) {
	raw, ok := readExport(w, r)
	if !ok {
		return
	}
	res, err := importer.Import(r.Context(), h.store, raw, importer.Options{OwnerID: h.owner(r), Client: ledger.ClientREST, Now: time.Now()})
	writeImport(w, res, err)
}

// importSpace imports the org or team entries of an export into an empty
// space; space() has checked that the caller administers it.
func (h *Handler) importSpace(w http.ResponseWriter, r *http.Request, s spaceRef) {
	raw, ok := readExport(w, r)
	if !ok {
		return
	}
	res, err := importer.ImportSpace(r.Context(), h.store, raw, s.owner)
	writeImport(w, res, err)
}

func readExport(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, export.MaxBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "could not read the body")
		return nil, false
	}
	if len(raw) > export.MaxBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("an export is at most %d MiB", export.MaxBytes>>20))
		return nil, false
	}
	return raw, true
}

func writeImport(w http.ResponseWriter, res importer.Result, err error) {
	switch {
	case errors.Is(err, importer.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
	case errors.Is(err, importer.ErrNotEmpty):
		writeError(w, http.StatusConflict, "conflict", "import needs an empty profile or space: this one has entries or an earlier import")
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrDuplicateKey):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case err != nil:
		writeErr(w, err)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

// importedChain is an imported ledger as GET /v1/ledger/imported shows
// it: where it came from, its head, and whether it still verifies.
type importedChain struct {
	OwnerID    string        `json:"owner_id"`
	ImportedAt time.Time     `json:"imported_at"`
	Count      int           `json:"count"`
	Head       *ledger.Head  `json:"head"`
	Verify     ledger.Result `json:"verify"`
}

func (h *Handler) listImported(w http.ResponseWriter, r *http.Request) {
	s, err := export.VerifyStored(r.Context(), h.store, h.owner(r), nil)
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]importedChain, 0, len(s.Imported))
	for i, l := range s.Imported {
		c := importedChain{OwnerID: l.SourceOwnerID, ImportedAt: l.ImportedAt, Count: len(l.Events), Verify: s.Results[i]}
		if n := len(l.Events); n > 0 {
			c.Head = &ledger.Head{Seq: l.Events[n-1].Seq, Hash: l.Events[n-1].Hash}
		}
		out = append(out, c)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ledgers": out})
}
