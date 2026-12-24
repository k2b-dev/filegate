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

func TestRenewalAndTypedFailure(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/expired" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Tus-Resumable", "1.0.0")
		w.Header().Set("Upload-Offset", "0")
		w.Header().Set("Upload-Length", "0")
	}))
	defer s.Close()
	for _, status := range []int{403, 404, 423, 503} {
		calls := 0
		err := Resume(context.Background(), s.URL+"/expired", strings.NewReader(""), 0, TransferOptions{
			RetryDelays: []time.Duration{0, 0},
			Renew: func(context.Context) (string, error) {
				calls++
				if calls == 1 {
					return "", &Error{Status: status}
				}
				return s.URL, nil
			},
		})
		if status == 423 || status == 503 {
			if calls != 2 || err != nil {
				t.Fatal(status, calls, err)
			}
		} else if failure, ok := err.(*TransferError); !ok || failure.Retryable || failure.Status != status || calls != 1 {
			t.Fatal(status, calls, err)
		}
	}
}

type earlyResponse struct{ body io.ReadCloser }

func (e *earlyResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	r := &http.Response{StatusCode: 200, Header: make(http.Header), Body: http.NoBody}
	if req.Method == "HEAD" {
		r.Header.Set("Tus-Resumable", "1.0.0")
		r.Header.Set("Upload-Length", "3")
		r.Header.Set("Upload-Offset", "0")
	} else {
		e.body = req.Body
		r.StatusCode = 403
	}
	return r, nil
}
func TestEarlyResponseFencesProgress(t *testing.T) {
	transport := new(earlyResponse)
	err := Resume(context.Background(), "https://example.org/link", strings.NewReader("abc"), 3, TransferOptions{HTTP: &http.Client{Transport: transport}, Progress: func(sent, confirmed int64) {
		if sent != 0 {
			t.Errorf("late progress %d", sent)
		}
	}})
	if err == nil || transport.body == nil {
		t.Fatal(err)
	}
	defer transport.body.Close()
	if n, e := transport.body.Read(make([]byte, 3)); n != 0 || e != io.ErrClosedPipe {
		t.Fatal(n, e)
	}
}

func TestRenewalAfterExhaustedTransportBudget(t *testing.T) {
	for _, n := range []int{0, 3} {
		for _, denied := range []bool{false, true} {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if int(calls.Add(1)) <= n {
					w.WriteHeader(503)
					return
				}
				if denied || r.URL.Path == "/old" {
					w.WriteHeader(401)
					return
				}
				w.Header().Set("Tus-Resumable", "1.0.0")
				w.Header().Set("Upload-Offset", "0")
				w.Header().Set("Upload-Length", "0")
			}))
			renewals := 0
			err := Resume(context.Background(), server.URL+"/old", strings.NewReader(""), 0, TransferOptions{
				RetryDelays: make([]time.Duration, n),
				Renew:       func(context.Context) (string, error) { renewals++; return server.URL + "/fresh", nil },
			})
			server.Close()
			if renewals != 1 || (err != nil) != denied || int(calls.Load()) != n+2 {
				t.Fatal(n, denied, renewals, err, calls.Load())
			}
		}
	}
}

func TestRenewalAfterRepeatedExpiryAtSameOffset(t *testing.T) {
	for _, budget := range []int{2, 3} {
		var patches atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != fmt.Sprint("/", patches.Load()) {
				w.WriteHeader(401)
				return
			}
			w.Header().Set("Tus-Resumable", "1.0.0")
			if r.Method == "HEAD" {
				w.Header().Set("Upload-Offset", "0")
				w.Header().Set("Upload-Length", "1")
				return
			}
			if patches.Add(1) < 3 {
				w.WriteHeader(408)
				return
			}
			w.Header().Set("Upload-Offset", "1")
			w.WriteHeader(204)
		}))
		renewals := 0
		err := Resume(context.Background(), server.URL+"/0", strings.NewReader("x"), 1, TransferOptions{
			RetryDelays: make([]time.Duration, budget),
			Renew:       func(context.Context) (string, error) { renewals++; return fmt.Sprint(server.URL, "/", renewals), nil },
		})
		server.Close()
		if patches.Load() != int32(budget) || renewals != budget-1 || (err == nil) != (budget == 3) {
			t.Fatal(budget, patches.Load(), renewals, err)
		}
	}
}
