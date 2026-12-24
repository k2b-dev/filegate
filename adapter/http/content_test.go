package httpadapter

import (
	"context"
	"errors"
	"net/http/httptest"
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
