package httpadapter

import (
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/k2b-dev/filegate/v8/domain"
)

type progressReader struct {
	io.Reader
	controller *http.ResponseController
	idle       time.Duration
}

func (b progressReader) Read(p []byte) (int, error) {
	_ = b.controller.SetReadDeadline(time.Now().Add(b.idle))
	return b.Reader.Read(p)
}

func (h *Handler) body(w http.ResponseWriter, r *http.Request) (io.Reader, func()) {
	c := http.NewResponseController(w)
	return progressReader{r.Body, c, h.opts.Limits.TransferIdle}, func() { _ = c.SetReadDeadline(time.Time{}) }
}

type progressWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	idle       time.Duration
}

func (w progressWriter) Write(p []byte) (int, error) {
	_ = w.controller.SetWriteDeadline(time.Now().Add(w.idle))
	return w.ResponseWriter.Write(p)
}

func (h *Handler) content(w http.ResponseWriter, r *http.Request, root *domain.Root, p string) error {
	if err := take(h.downloads, "download"); err != nil {
		return err
	}
	defer func() { <-h.downloads }()
	f, err := root.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	name := strings.ToValidUTF8(path.Base(p), "�")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Type", "application/octet-stream")
	c := http.NewResponseController(w)
	defer c.SetWriteDeadline(time.Time{})
	http.ServeContent(progressWriter{w, c, h.opts.Limits.TransferIdle}, r, name, st.ModTime(), f)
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
	if err := take(h.uploads, "upload"); err != nil {
		return err
	}
	defer func() { <-h.uploads }()
	if r.ContentLength > root.MaxBytes {
		return domain.ErrLimit
	}
	body, done := h.body(w, r)
	defer done()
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
