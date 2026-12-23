package filegate

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type tail struct{ start int64 }

func (r tail) ReadAt(p []byte, off int64) (int, error) {
	if off != r.start {
		return 0, fmt.Errorf("read unexpected offset %d", off)
	}
	return copy(p, "end"), io.EOF
}

func TestResumeLargeOffsetAfterLostResponse(t *testing.T) {
	start := int64(1<<32) + 123
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Tus-Resumable", "1.0.0")
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("credentials on direct request")
		}
		w.Header().Set("Upload-Length", fmt.Sprint(start+3))
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Upload-Offset", fmt.Sprint(start))
		case 2:
			b, e := io.ReadAll(r.Body)
			if e != nil || string(b) != "end" || r.Header.Get("Upload-Offset") != fmt.Sprint(start) {
				t.Error(string(b), e)
			}
			w.WriteHeader(503)
		case 3:
			w.Header().Set("Upload-Offset", fmt.Sprint(start+3))
		default:
			t.Error("unexpected retry")
		}
	}))
	defer server.Close()
	if e := Resume(context.Background(), server.URL, tail{start}, start+3, TransferOptions{ConfirmSource: func(io.ReaderAt) error { return nil }, RetryDelays: []time.Duration{0}}); e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 3 {
		t.Fatal(calls.Load())
	}
}

func TestTransferErrorsOmitSignedURL(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer s.Close()
	err := Resume(context.Background(), s.URL+"/private-capability", strings.NewReader("x"), 1, TransferOptions{})
	if err == nil || strings.Contains(err.Error(), "private-capability") {
		t.Fatal("unredacted error")
	}
}
