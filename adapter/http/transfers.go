package httpadapter

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	api "github.com/k2b-dev/filegate/v8/api/v1"
	"github.com/k2b-dev/filegate/v8/domain"
)

type grant struct {
	Method   string
	Path     []byte
	UploadID string
	Size     int64
	Actor    *domain.ExecutionIdentity
	Options  domain.WriteOptions
	Until    int64
}

func (h *Handler) mac(payload string) []byte {
	mac := hmac.New(sha256.New, []byte(h.opts.Token))
	io.WriteString(mac, "filegate/v8/direct\x00"+h.binding+"\x00"+payload)
	return mac.Sum(nil)
}

func (h *Handler) expiry(q api.LeaseOptions) (time.Time, error) {
	if h.opts.PublicURL == "" {
		return time.Time{}, domain.ErrDisabled
	}
	l := h.opts.Limits
	if q.ExpiresIn < 0 || int64(q.ExpiresIn) > int64(l.MaxLease/time.Second) {
		return time.Time{}, domain.ErrInvalid
	}
	duration := time.Duration(q.ExpiresIn) * time.Second
	if duration == 0 {
		duration = l.Lease
	}
	return h.opts.Now().Add(duration).UTC(), nil
}

func (h *Handler) issue(g grant, end time.Time) api.DirectURL {
	g.Until = end.UnixMilli()
	data, _ := json.Marshal(g)
	payload := base64.RawURLEncoding.EncodeToString(data)
	sig := base64.RawURLEncoding.EncodeToString(h.mac(payload))
	return api.DirectURL{Method: g.Method, URL: h.opts.PublicURL + "/v1/direct/" + payload + "." + sig, Expires: time.UnixMilli(g.Until).UTC()}
}

func (h *Handler) verify(raw string, preflight bool) (grant, error) {
	var g grant
	payload, sig, _ := strings.Cut(raw, ".")
	got, err := base64.RawURLEncoding.Strict().DecodeString(sig)
	if h.opts.PublicURL == "" || err != nil || !hmac.Equal(got, h.mac(payload)) {
		return g, failure{401, "invalid_capability"}
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || json.Unmarshal(data, &g) != nil {
		return g, domain.ErrInvalid
	}
	if !preflight && g.Until <= h.opts.Now().UnixMilli() {
		return g, failure{401, "expired_capability"}
	}
	return g, nil
}

func (h *Handler) transfers(w http.ResponseWriter, r *http.Request, root *domain.Root) error {
	if r.URL.Path != "/v1/uploads/direct" && r.URL.Path != "/v1/downloads/direct" && (!h.opts.Tus || root.Config.ReadOnly) {
		return domain.ErrDisabled
	}
	actor := root.Execution()
	route := r.Method + " " + r.URL.Path
	switch route {
	case "POST /v1/downloads/direct":
		var q api.DownloadRequest
		if err := h.decode(w, r, &q); err != nil {
			return err
		}
		p, err := q.Decode()
		if err != nil {
			return err
		}
		end, err := h.expiry(q.LeaseOptions)
		if err != nil {
			return err
		}
		f, err := root.Open(p)
		if err != nil {
			return err
		}
		f.Close()
		send(w, 201, h.issue(grant{Method: "GET", Path: []byte(p), Actor: actor}, end))
		return nil
	case "POST /v1/uploads/direct", "POST /v1/uploads":
		var q api.DirectRequest
		if err := h.decode(w, r, &q); err != nil {
			return err
		}
		if q.Size == nil || *q.Size < 0 {
			return domain.ErrInvalid
		}
		if *q.Size > root.MaxBytes {
			return domain.ErrLimit
		}
		p, err := q.Decode()
		if err != nil {
			return err
		}
		p, err = root.WriteTarget(p, q.WriteOptions)
		if err != nil {
			return err
		}
		end, err := h.expiry(q.LeaseOptions)
		if err != nil {
			return err
		}
		if r.URL.Path == "/v1/uploads/direct" {
			send(w, 201, h.issue(grant{Method: "PUT", Path: []byte(p), Size: *q.Size, Actor: actor, Options: q.WriteOptions}, end))
			return nil
		}
		u, err := root.CreateUpload(p, *q.Size, q.WriteOptions)
		if err != nil {
			return err
		}
		send(w, 201, api.Created{ID: u.ID, UploadExpires: u.Expires, DirectURL: h.issue(grant{Method: "PATCH", UploadID: u.ID, Actor: actor}, end)})
		return nil
	}
	id, op, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/uploads/"), "/")
	switch r.Method + " " + op {
	case "GET ":
		u, err := root.Upload(id)
		if err != nil {
			return err
		}
		send(w, 200, u)
	case "DELETE ":
		ctx, cancel := context.WithTimeout(r.Context(), h.opts.Limits.Takeover)
		defer cancel()
		if err := root.InterruptReceive(ctx, id, nil); err != nil {
			return err
		}
		if err := root.AbortUpload(id); err != nil {
			return err
		}
		w.WriteHeader(204)
	case "POST lease":
		var q api.LeaseOptions
		if err := h.decode(w, r, &q); err != nil {
			return err
		}
		end, err := h.expiry(q)
		if err != nil {
			return err
		}
		if _, err = root.Upload(id); err != nil {
			return err
		}
		send(w, 201, h.issue(grant{Method: "PATCH", UploadID: id, Actor: actor}, end))
	case "POST commit":
		var q struct{}
		if err := h.decode(w, r, &q); err != nil {
			return err
		}
		n, err := root.CommitUpload(id)
		if err != nil {
			return err
		}
		send(w, 201, n)
	default:
		return failure{404, "not_found"}
	}
	return nil
}

func (h *Handler) direct(w http.ResponseWriter, r *http.Request) error {
	if _, ok := r.Header[http.CanonicalHeaderKey(ExecutionHeader)]; ok || r.URL.RawQuery != "" {
		return domain.ErrInvalid
	}
	g, err := h.verify(strings.TrimPrefix(r.URL.Path, "/v1/direct/"), r.Method == "OPTIONS" && len(r.Header.Values("X-HTTP-Method-Override")) == 0)
	if g.Method == "PATCH" && r.Method != "OPTIONS" {
		w.Header().Set("Tus-Resumable", "1.0.0")
	}
	if err != nil {
		return err
	}
	tus := g.Method == "PATCH"
	// The override applies only to tus dispatch. Keep the original request
	// method for middleware and diagnostics.
	method := r.Method
	if values := r.Header.Values("X-HTTP-Method-Override"); len(values) > 0 {
		if !tus || len(values) != 1 {
			return domain.ErrInvalid
		}
		method = values[0]
	}
	if tus {
		if !h.opts.Tus || h.root.Config.ReadOnly {
			return domain.ErrDisabled
		}
		versionOK := len(r.Header.Values("Tus-Resumable")) == 1 && r.Header.Get("Tus-Resumable") == "1.0.0"
		if method == "OPTIONS" || !versionOK {
			w.Header().Set("Tus-Version", "1.0.0")
			w.Header().Set("Tus-Extension", "expiration")
			w.Header().Set("Tus-Max-Size", strconv.FormatInt(h.root.UploadMax(), 10))
		}
		if method != "OPTIONS" {
			w.Header().Set("Tus-Resumable", "1.0.0")
			if !versionOK {
				return failure{412, "unsupported_version"}
			}
		}
	}
	if method == "OPTIONS" {
		w.WriteHeader(204)
		return nil
	}
	if method != g.Method && !(method == "HEAD" && (tus || g.Method == "GET")) {
		return failure{403, "operation_not_allowed"}
	}
	if tus {
		receiver, err := h.root.Receiver(g.Actor)
		if err != nil {
			return err
		}
		return h.tus(w, r, receiver, g.UploadID, method)
	}
	release, err := h.admit(g.Method+" /v1/content", r)
	if err != nil {
		return err
	}
	defer release()
	root, close, err := h.root.WithExecution(r.Context(), g.Actor)
	if err != nil {
		return err
	}
	defer close()
	switch g.Method {
	case "GET":
		return h.content(w, r, root, string(g.Path), close)
	case "PUT":
		return h.put(w, r, root, string(g.Path), g.Size, g.Options)
	}
	return domain.ErrInvalid
}

func (h *Handler) tus(w http.ResponseWriter, r *http.Request, root domain.UploadReceiver, id, method string) error {
	u, err := root.Upload(id)
	if err != nil {
		return err
	}
	expires := func(t time.Time) { w.Header().Set("Upload-Expires", t.UTC().Format(http.TimeFormat)) }
	expires(u.Expires)
	if method == "HEAD" {
		w.Header().Set("Upload-Length", strconv.FormatInt(u.Size, 10))
		w.Header().Set("Upload-Offset", strconv.FormatInt(u.Offset, 10))
		w.WriteHeader(200)
		return nil
	}
	if len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/offset+octet-stream" {
		return failure{415, "unsupported_media_type"}
	}
	if len(r.Header.Values("Upload-Offset")) != 1 {
		return domain.ErrInvalid
	}
	offset, err := strconv.ParseUint(r.Header.Get("Upload-Offset"), 10, 63)
	if err != nil {
		return domain.ErrInvalid
	}
	pos := int64(offset)
	if pos != u.Offset {
		return domain.ErrOffset
	}
	if r.ContentLength > u.Size-pos {
		return domain.ErrLimit
	}
	if r.ContentLength != 0 {
		ctx, cancel := context.WithTimeout(r.Context(), h.opts.Limits.Takeover)
		defer cancel()
		if err = root.InterruptReceive(ctx, id, &pos); err != nil {
			return err
		}
	}
	if err = take(h.uploads, "upload"); err != nil {
		return err
	}
	body, done := h.body(w, r)

	defer func() { <-h.uploads; close(body.stopped) }()
	defer done()
	u, err = root.Append(r.Context(), id, int64(offset), r.ContentLength, body)
	if err != nil {
		return err
	}
	expires(u.Expires)
	w.Header().Set("Upload-Offset", strconv.FormatInt(u.Offset, 10))
	w.WriteHeader(204)
	return nil
}
