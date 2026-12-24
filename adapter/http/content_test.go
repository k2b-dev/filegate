package httpadapter

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *deadlineRecorder) SetWriteDeadline(t time.Time) error { w.deadline = t; return nil }

func TestCancellationBetweenWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	out, stop := newProgressWriter(ctx, w, time.Minute)
	if _, err := out.Write([]byte("before")); err != nil {
		t.Fatal(err)
	}
	cancel()
	if n, err := out.Write([]byte("after")); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal(n, err)
	}
	stop()
	if w.Body.String() != "before" {
		t.Fatal(w.Body.String())
	}
}

type blockedWriter struct {
	*deadlineRecorder
	started, expired chan struct{}
}

func (w *blockedWriter) SetWriteDeadline(d time.Time) error {
	w.deadline = d
	if !d.IsZero() && !d.After(time.Now()) {
		close(w.expired)
	}
	return nil
}

func (w *blockedWriter) Write([]byte) (int, error) {
	close(w.started)
	select {
	case <-w.expired:
		return 0, os.ErrDeadlineExceeded
	case <-time.After(3 * time.Second):
		return 0, errors.New("write still blocked after cancellation")
	}
}

func TestCancellationDuringWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	w := &blockedWriter{&deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}, make(chan struct{}), make(chan struct{})}
	out, stop := newProgressWriter(ctx, w, time.Minute)
	defer stop()
	done := make(chan error, 1)
	go func() { _, err := out.Write([]byte("data")); done <- err }()
	<-w.started
	cancel()
	if err := <-done; !errors.Is(err, os.ErrDeadlineExceeded) || w.deadline.IsZero() || w.deadline.After(time.Now()) {
		t.Fatal(err, w.deadline)
	}
}
