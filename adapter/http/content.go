package httpadapter

import (
	"context"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/k2b-dev/filegate/v8/domain"
)

// Wait for an in-flight cancellation callback before the HTTP handler exits.
func onCancel(ctx context.Context, fn func()) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(done); fn() })
	return func() {
		if !stop() {
			<-done
		}
	}
}

type progressReader struct {
	io.Reader
	controller  *http.ResponseController
	idle        time.Duration
	remaining   int64
	mu          sync.Mutex
	interrupted bool
	stopped     chan struct{}
}

func (b *progressReader) Interrupt() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.interrupted = true
	_ = b.controller.SetReadDeadline(time.Now())
	return b.stopped
}

func (b *progressReader) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.interrupted {
		b.mu.Unlock()
		return 0, domain.ErrBusy
	}
	_ = b.controller.SetReadDeadline(time.Now().Add(b.idle))
	b.mu.Unlock()
	n, err := b.Reader.Read(p)
	b.remaining -= int64(n)
	if err == io.EOF {
		b.remaining = 0
	} else if err != nil && classify(err).code == 500 {
		// Framing and connection errors originate in the request body.
		// Never apply this mapping to a failed file write.
		return n, domain.ErrInvalid
	}
	return n, err
}

func (h *Handler) body(w http.ResponseWriter, r *http.Request) (*progressReader, func()) {
	c := http.NewResponseController(w)
	b := &progressReader{Reader: r.Body, controller: c, idle: h.opts.Limits.TransferIdle, remaining: r.ContentLength, stopped: make(chan struct{})}
	stop := onCancel(r.Context(), func() { b.Interrupt() })
	return b, func() {
		stop()
		if b.remaining == 0 {
			_ = c.SetReadDeadline(time.Time{})
		} else if r.ProtoMajor == 1 {
			w.Header().Set("Connection", "close")
		}
	}
}

type progressWriter struct {
	http.ResponseWriter
	ctx        context.Context
	started    bool
	mu         sync.Mutex
	controller *http.ResponseController
	idle       time.Duration
}

func newProgressWriter(ctx context.Context, w http.ResponseWriter, idle time.Duration) (*progressWriter, func()) {
	out := &progressWriter{ResponseWriter: w, ctx: ctx, controller: http.NewResponseController(w), idle: idle}
	return out, onCancel(ctx, func() {
		out.mu.Lock()
		defer out.mu.Unlock()
		// Before the first write the handler can still send a normal error.
		if out.started {
			_ = out.controller.SetWriteDeadline(time.Now())
		}
	})
}

func (w *progressWriter) Write(p []byte) (int, error) {
	// Serialize deadline changes, never the potentially blocking write.
	w.mu.Lock()
	if err := w.ctx.Err(); err != nil {
		w.mu.Unlock()
		return 0, err
	}
	w.started = true
	_ = w.controller.SetWriteDeadline(time.Now().Add(w.idle))
	w.mu.Unlock()
	return w.ResponseWriter.Write(p)
}

func (h *Handler) content(w http.ResponseWriter, r *http.Request, root *domain.Root, p string, closeWorker func()) error {
	f, err := root.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	closeWorker()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	name := strings.ToValidUTF8(path.Base(p), "�")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Type", "application/octet-stream")
	out, stop := newProgressWriter(r.Context(), w, h.opts.Limits.TransferIdle)
	defer stop()
	http.ServeContent(out, r, name, st.ModTime(), f)
	return nil
}

type exactReader struct {
	r         io.Reader
	remaining int64
}

func (b *exactReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.remaining -= int64(n)
	if b.remaining < 0 || err == io.EOF && b.remaining != 0 {
		return n, domain.ErrInvalid
	}
	return n, err
}

func (h *Handler) put(w http.ResponseWriter, r *http.Request, root *domain.Root, p string, size int64, o domain.WriteOptions) error {
	if r.ContentLength > root.MaxBytes {
		return domain.ErrLimit
	}
	incoming, done := h.body(w, r)
	defer done()
	var body io.Reader = incoming
	if size >= 0 {
		if r.ContentLength >= 0 && r.ContentLength != size {
			return domain.ErrInvalid
		}
		body = &exactReader{body, size}
	}
	n, err := root.Put(r.Context(), p, body, o)
	if err != nil {
		return err
	}
	send(w, 201, n)
	return nil
}
