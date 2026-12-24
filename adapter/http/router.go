package httpadapter

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	api "github.com/k2b-dev/filegate/v8/api/v1"
	"github.com/k2b-dev/filegate/v8/domain"
)

type Limits struct {
	JSONBytes     int64         `yaml:"json_bytes"`
	Uploads       int           `yaml:"uploads"`
	Downloads     int           `yaml:"downloads"`
	Mutations     int           `yaml:"mutations"`
	MutationTime  time.Duration `yaml:"mutation_time"`
	StreamEntries int           `yaml:"stream_entries"`
	Takeover      time.Duration `yaml:"takeover_timeout"`
	Streams       int           `yaml:"streams"`
	Scans         int           `yaml:"scans"`
	MaxPage       int           `yaml:"max_page"`
	Page          int           `yaml:"page"`
	SearchHits    int           `yaml:"search_hits"`
	ScanTime      time.Duration `yaml:"scan_time"`
	TransferIdle  time.Duration `yaml:"transfer_idle"`
	RetryAfter    int           `yaml:"retry_after"`
	Lease         time.Duration `yaml:"lease"`
	MaxLease      time.Duration `yaml:"max_lease"`
}

func Defaults() Limits {
	return Limits{
		JSONBytes: 65536, Uploads: 16, Downloads: 64, Scans: 4, Streams: 4, Mutations: 2, MutationTime: time.Hour, StreamEntries: 1000000, Takeover: 2 * time.Second,
		MaxPage: 1000, Page: 100, SearchHits: 1000, ScanTime: 30 * time.Second,
		TransferIdle: 5 * time.Minute, RetryAfter: 2, Lease: time.Minute, MaxLease: 5 * time.Minute,
	}
}

type Options struct {
	Token, PublicURL, Version string
	Origins                   []string
	Limits                    Limits
	Tus                       bool
	Now                       func() time.Time
}

type Handler struct {
	root                                          *domain.Root
	opts                                          Options
	binding                                       string
	uploads, downloads, scans, streams, mutations chan struct{}
	statusMu                                      sync.RWMutex
	status                                        api.System
}

func New(root *domain.Root, o Options) (*Handler, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	binding, err := root.Binding()
	if err != nil {
		return nil, err
	}
	if o.Token == "" {
		return nil, domain.ErrInvalid
	}
	l := o.Limits
	return &Handler{root: root, opts: o, binding: binding, uploads: make(chan struct{}, l.Uploads), downloads: make(chan struct{}, l.Downloads), scans: make(chan struct{}, l.Scans), streams: make(chan struct{}, l.Streams), mutations: make(chan struct{}, l.Mutations),
		status: api.System{Version: o.Version, ReadOnly: root.Config.ReadOnly, Execution: root.Config.Execution, Direct: o.PublicURL != "", Tus: o.Tus}}, nil
}

func (h *Handler) Maintain() error {
	err := h.root.Cleanup()
	h.statusMu.Lock()
	defer h.statusMu.Unlock()
	h.status.MaintenanceError = ""
	if err != nil {
		h.status.MaintenanceError = "upload cleanup failed"
	}
	return err
}

func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

type failure struct {
	code int
	name string
}

func (f failure) Error() string { return f.name }
func classify(err error) failure {
	var f failure
	var big *http.MaxBytesError
	switch {
	case errors.As(err, &f):
		return f
	case errors.Is(err, domain.ErrUncertain):
		return failure{500, "outcome_unknown"}
	case errors.Is(err, domain.ErrInvalidACL):
		return failure{400, "invalid_acl"}
	case errors.Is(err, domain.ErrInvalid), errors.Is(err, os.ErrInvalid), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ELOOP):
		return failure{400, "invalid_argument"}
	case errors.Is(err, domain.ErrDisabled):
		return failure{403, "disabled"}
	case errors.Is(err, domain.ErrDirectoryPublish):
		return failure{403, "directory_publication_denied"}
	case errors.Is(err, os.ErrPermission):
		return failure{403, "forbidden"}
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return failure{404, "not_found"}
	case errors.Is(err, domain.ErrOffset):
		return failure{409, "offset_mismatch"}
	case errors.Is(err, domain.ErrBusy):
		return failure{423, "upload_busy"}
	case errors.Is(err, domain.ErrConflict), errors.Is(err, os.ErrExist), errors.Is(err, syscall.ENOTEMPTY):
		return failure{409, "conflict"}
	case errors.Is(err, domain.ErrLimit), errors.As(err, &big):
		return failure{413, "limit_exceeded"}
	case errors.Is(err, domain.ErrUploadCapacity):
		return failure{503, "upload_capacity"}
	case errors.Is(err, syscall.EROFS):
		return failure{403, "read_only"}
	case errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.EINVAL):
		return failure{400, "invalid_argument"}
	case errors.Is(err, syscall.EOPNOTSUPP), errors.Is(err, syscall.ENOSYS):
		return failure{501, "unsupported_operation"}
	case errors.Is(err, domain.ErrExecutionInterrupted):
		return failure{503, "execution_interrupted"}
	case errors.Is(err, domain.ErrExecutionCapacity):
		return failure{503, "execution_capacity"}
	case errors.Is(err, domain.ErrACLUnsupported):
		return failure{501, "acl_not_supported"}
	case errors.Is(err, syscall.EXDEV), errors.Is(err, domain.ErrCrossDevice):
		return failure{409, "cross_device"}
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return failure{507, "insufficient_storage"}
	case errors.Is(err, context.Canceled):
		return failure{503, "interrupted"}
	case os.IsTimeout(err), errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return failure{408, "timeout"}
	}
	return failure{500, "internal_error"}
}

func (h *Handler) decode(w http.ResponseWriter, r *http.Request, target any) error {
	reader, done := h.body(w, r)
	defer done()
	body, err := io.ReadAll(http.MaxBytesReader(w, io.NopCloser(reader), h.opts.Limits.JSONBytes))
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if !utf8.Valid(body) || !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) || d.Decode(target) != nil || d.Decode(new(any)) != io.EOF {
		return domain.ErrInvalid
	}
	return nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	head := w.Header()
	// Bound even requests rejected before their body is consumed.
	if r.ContentLength != 0 {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.opts.Limits.TransferIdle))
	}

	head.Set("Cache-Control", "no-store")
	head.Set("Referrer-Policy", "no-referrer")
	head.Set("X-Content-Type-Options", "nosniff")
	head.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	direct := strings.HasPrefix(r.URL.Path, "/v1/direct/")
	if direct {
		head.Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" && slices.Contains(h.opts.Origins, origin) {
			head.Set("Access-Control-Allow-Origin", origin)
			head.Set("Access-Control-Allow-Methods", "GET, HEAD, PUT, PATCH, POST, OPTIONS")
			head.Set("Access-Control-Allow-Headers", "Content-Type, Range, Tus-Resumable, Upload-Offset, X-HTTP-Method-Override")
			head.Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Content-Disposition, Retry-After, Tus-Resumable, Upload-Offset, Upload-Length, Upload-Expires, Tus-Version, Tus-Extension, Tus-Max-Size")
			if r.Method == "OPTIONS" && r.Header.Get("Access-Control-Request-Method") != "" {
				w.WriteHeader(204)
				return
			}
		}
	}
	if r.Method == "GET" && r.URL.Path == "/health" {
		send(w, 200, map[string]bool{"ready": true})
		return
	}
	var err error
	if direct {
		err = h.direct(w, r)
	} else if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.opts.Token)) != 1 {
		err = failure{401, "unauthorized"}
	} else {
		err = h.backend(w, r)
	}
	if err != nil {
		if r.ProtoMajor == 1 && r.ContentLength != 0 {
			head.Set("Connection", "close")
			_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		}
		f := classify(err)
		if context.Cause(r.Context()) == http.ErrServerClosed && (f.code == 408 || f.code == 423 || f.name == "execution_interrupted") {
			f = classify(context.Canceled)
		}
		if f.code == 500 {
			route := "backend"
			if direct {
				route = "direct"
			} else if strings.HasPrefix(r.URL.Path, "/v1/uploads") {
				route = "uploads"
			} else if strings.HasPrefix(r.URL.Path, "/v1/") {
				route = strings.SplitN(strings.TrimPrefix(r.URL.Path, "/v1/"), "/", 2)[0]
			}
			cause := fmt.Sprintf("%T", err)
			var errno syscall.Errno
			if errors.As(err, &errno) {
				cause = errno.Error()
			}
			slog.Error("Filegate request failed", "method", r.Method, "route", route, "code", f.name, "cause", cause)
		}
		if f.code == 503 || f.code == 423 {
			head.Set("Retry-After", strconv.Itoa(h.opts.Limits.RetryAfter))
		}
		body := api.Error{Error: f.name, Message: strings.ReplaceAll(f.name, "_", " ")}
		var partial *domain.PartialError
		if errors.As(err, &partial) {
			body.Completed = partial.Completed
		}
		send(w, f.code, body)
	}
}

func (h *Handler) backend(w http.ResponseWriter, r *http.Request) error {
	if r.URL.RawQuery != "" && (r.URL.Path == "/v1/system" || strings.HasPrefix(r.URL.Path, "/v1/uploads") || r.URL.Path == "/v1/downloads/direct") {
		return domain.ErrInvalid
	}
	actor, err := requestExecution(r)
	if err != nil {
		return err
	}
	if r.URL.Path == "/v1/system" && r.Method == "GET" {
		if actor != nil {
			return domain.ErrInvalid
		}
		h.statusMu.RLock()
		s := h.status
		h.statusMu.RUnlock()
		if msg := h.root.MaintenanceError(); msg != "" {
			s.MaintenanceError = msg
		}
		send(w, 200, s)
		return nil
	}
	release, err := h.admit(r.Method+" "+r.URL.Path, r)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	// Keep the worker alive until the handler closes it. Recursive operations
	// still check the request context between entries, so an in-flight call
	// can finish and its result counts toward the partial response.
	commit := r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/v1/uploads/") && strings.HasSuffix(r.URL.Path, "/commit")
	route := r.Method + " " + r.URL.Path
	if commit || route == "POST /v1/move" || route == "POST /v1/directories" ||
		route == "PATCH /v1/ownership" || route == "PUT /v1/acl" || route == "DELETE /v1/acl" ||
		route == "DELETE /v1/entries" || route == "POST /v1/copy" {
		ctx = context.WithoutCancel(ctx)
	}
	root, close, err := h.root.WithExecution(ctx, actor)
	if err != nil {
		return err
	}
	defer close()
	if strings.HasPrefix(r.URL.Path, "/v1/uploads") || r.URL.Path == "/v1/downloads/direct" {
		return h.transfers(w, r, root)
	}
	return h.files(w, r, root, release, close)
}

func take(slots chan struct{}, name string) error {
	select {
	case slots <- struct{}{}:
		return nil
	default:
		return failure{503, name + "_capacity"}
	}
}

// Reserve capacity before starting a Unix worker. Early release is safe for
// materialized listings, while streams keep their slot until completion.
func (h *Handler) admit(route string, r *http.Request) (func(), error) {
	var slots chan struct{}
	var kind string
	switch route {
	case "GET /v1/entries", "GET /v1/search":
		slots, kind = h.scans, "scan"
		if route == "GET /v1/entries" && r.URL.Query().Get("stream") == "true" {
			slots, kind = h.streams, "stream"
		}
	case "GET /v1/content", "HEAD /v1/content":
		slots, kind = h.downloads, "download"
	case "PUT /v1/content":
		slots, kind = h.uploads, "upload"
	case "POST /v1/copy", "DELETE /v1/entries":
		if r.Method == "DELETE" && r.URL.Query().Get("recursive") != "true" {
			return func() {}, nil
		}
		slots, kind = h.mutations, "mutation"
	default:
		return func() {}, nil
	}
	if err := take(slots, kind); err != nil {
		return nil, err
	}
	return sync.OnceFunc(func() { <-slots }), nil
}
