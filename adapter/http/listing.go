package httpadapter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	api "github.com/k2b-dev/filegate/v8/api/v1"
	"github.com/k2b-dev/filegate/v8/domain"
)

func (h *Handler) list(w http.ResponseWriter, r *http.Request, root *domain.Root, p string, q url.Values, release func()) error {
	l := h.opts.Limits
	if q.Get("stream") == "true" {
		if r.URL.Path != "/v1/entries" || q.Has("limit") || q.Has("offset") || q.Has("type") || q.Has("sort") || q.Has("order") {
			return domain.ErrInvalid
		}
		view := *root
		view.Config.MaxEntries = l.StreamEntries
		return stream(r.Context(), w, &view, p, l.TransferIdle)
	}
	o := domain.ListingOptions{Sort: q.Get("sort"), Order: q.Get("order"), Type: q.Get("type"), Limit: l.Page}
	var err error
	if q.Has("limit") {
		o.Limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || o.Limit > l.MaxPage {
			return domain.ErrInvalid
		}
	}
	if q.Has("offset") {
		o.Offset, err = strconv.Atoi(q.Get("offset"))
		if err != nil {
			return domain.ErrInvalid
		}
	}
	query := ""
	maxHits := root.Config.MaxEntries
	if r.URL.Path == "/v1/search" {
		query = strings.TrimSpace(q.Get("q"))
		if query == "" {
			return domain.ErrInvalid
		}
		maxHits = l.SearchHits
	}
	ctx, cancel := context.WithTimeout(r.Context(), l.ScanTime)
	defer cancel()
	page, err := root.List(ctx, p, query, o, maxHits)
	if err != nil {
		return err
	}
	release()
	c := http.NewResponseController(w)
	defer onCancel(r.Context(), func() { _ = c.SetWriteDeadline(time.Now()) })()
	send(progressWriter{w, c, l.TransferIdle}, 200, page)
	return nil
}

func stream(ctx context.Context, w http.ResponseWriter, root *domain.Root, p string, idle time.Duration) error {
	w.Header().Set("Content-Type", "application/x-ndjson")
	c := http.NewResponseController(w)
	defer onCancel(ctx, func() { _ = c.SetWriteDeadline(time.Now()) })()
	enc := json.NewEncoder(progressWriter{w, c, idle})
	count := 0
	err := root.Scan(ctx, p, false, func(_ string, n domain.Node) error {
		count++
		if err := enc.Encode(api.StreamEntry{Entry: &n}); err != nil {
			return err
		}
		if count == 1 || count%128 == 0 {
			return c.Flush()
		}
		return nil
	})
	if err != nil {
		if count == 0 {
			return err
		}
		f := classify(err)
		_ = enc.Encode(api.StreamEntry{Failure: &api.Error{Error: f.name, Message: strings.ReplaceAll(f.name, "_", " ")}})
	} else {
		_ = enc.Encode(api.StreamEntry{Done: true})
	}
	return nil
}
