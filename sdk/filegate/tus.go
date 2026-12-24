package filegate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// TransferOptions controls a sequential upload. Renew must reauthorize the
// same upload ID. Progress reports bytes read locally and confirmed remotely.
type TransferOptions struct {
	HTTP          *http.Client
	ChunkSize     int64
	Timeout       time.Duration           // inactivity during a request
	ConfirmSource func(io.ReaderAt) error // required for an already populated upload
	RetryDelays   []time.Duration
	Renew         func(context.Context) (string, error)
	Progress      func(sent, confirmed int64)
}

// TransferError describes a rejected transfer or exhausted retry budget.
type TransferError struct {
	Status     int
	Retryable  bool
	RetryAfter time.Duration
}

func (e *TransferError) Error() string { return fmt.Sprintf("upload stopped (HTTP %d)", e.Status) }

func transferFailure(status int, delay time.Duration) *TransferError {
	retry := status == 0 || status == 409 || status == 423 || status == 408 || status == 429 || status >= 500
	return &TransferError{status, retry, delay}
}

func retryAfter(res *http.Response) time.Duration {
	if res == nil {
		return 0
	}
	h := res.Header.Get("Retry-After")
	if secs, e := strconv.ParseUint(h, 10, 32); e == nil {
		return time.Duration(secs) * time.Second
	}
	if at, e := http.ParseTime(h); e == nil {
		return max(0, time.Until(at))
	}
	return 0
}

type progress struct {
	mu          sync.Mutex
	closed      bool
	r           *io.SectionReader
	sourceErr   error
	start, sent int64
	fn          func(int64, int64)
	tick        func()
}

func (p *progress) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, io.ErrClosedPipe
	}
	n, err := p.r.Read(b)
	p.sent += int64(n)
	if err == io.EOF && p.sent < p.r.Size() {
		err = io.ErrUnexpectedEOF
	}
	if err != nil && err != io.EOF && p.sourceErr == nil {
		p.sourceErr = err
	}
	if n > 0 {
		p.tick()
	}
	if n > 0 && p.fn != nil {
		p.fn(p.start+p.sent, p.start)
	}
	return n, err
}

// net/http may finish writing asynchronously after an early response.
// Fence both the caller-owned source and callbacks before returning.
func (p *progress) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return nil
}

var errTransport = errors.New("transfer request failed")
var errOffset = errors.New("unexpected tus length or offset")

func request(ctx context.Context, client *http.Client, link string, data io.ReaderAt, offset, length int64, o TransferOptions) (*http.Response, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(o.Timeout, cancel)
	defer timer.Stop()
	method := "HEAD"
	var body io.Reader
	var stream *progress
	if offset >= 0 {
		method = "PATCH"
		stream = &progress{r: io.NewSectionReader(data, offset, length), start: offset, fn: o.Progress, tick: func() { timer.Reset(o.Timeout) }}
		body = stream
	}
	req, err := http.NewRequestWithContext(ctx, method, link, body)
	if err != nil || req.URL.User != nil || req.URL.Host == "" || (req.URL.Scheme != "https" && req.URL.Scheme != "http") {
		return nil, errors.New("invalid transfer URL")
	}
	req.Header.Set("Tus-Resumable", "1.0.0")
	if offset >= 0 {
		req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
		req.Header.Set("Content-Type", "application/offset+octet-stream")
		req.ContentLength = length
	}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	if stream != nil {
		// Close fences asynchronous reads, even when Do returned early.
		stream.Close()
		if stream.sourceErr != nil {
			return nil, stream.sourceErr
		}
	}
	if err != nil {
		return nil, errTransport
	}
	return resp, nil
}

// Resume transfers bytes only. The backend separately commits a complete
// upload. Callers must select the original data source on resumption.
func Resume(ctx context.Context, link string, data io.ReaderAt, size int64, o TransferOptions) error {
	if o.ChunkSize == 0 {
		o.ChunkSize = 8 << 20
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
	}
	if o.RetryDelays == nil {
		o.RetryDelays = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second}
	}
	if size < 0 || o.Timeout < 0 || o.ChunkSize < 1 || data == nil {
		return errors.New("invalid upload options")
	}
	for _, delay := range o.RetryDelays {
		if delay < 0 {
			return errors.New("invalid retry delay")
		}
	}
	client := transport(o.HTTP)
	offset, confirmed := int64(-1), int64(-1)
	attempts := 0
	renewed, firstUse := false, false
	for {
		length := int64(0)
		if offset >= 0 {
			length = min(o.ChunkSize, size-offset)
		}
		res, err := request(ctx, client, link, data, offset, length, o)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && !errors.Is(err, errTransport) {
			return err
		}
		status := 0
		if res != nil {
			status = res.StatusCode
		}
		if status == 200 || status == 204 {
			h := res.Header
			next, e := strconv.ParseInt(h.Get("Upload-Offset"), 10, 64)
			if h.Get("Tus-Resumable") != "1.0.0" || e != nil || next < 0 || next < confirmed || next > size {
				return errOffset
			}
			if offset < 0 {
				if h.Get("Upload-Length") != strconv.FormatInt(size, 10) {
					return errOffset
				}
			} else if status != 204 || next != offset+length {
				return errOffset
			}
			if confirmed < 0 && next > 0 {
				if o.ConfirmSource == nil {
					return errors.New("confirm the original upload source before resuming")
				}
				if err := o.ConfirmSource(data); err != nil {
					return err
				}
			}
			if next > confirmed {
				attempts = 0
				renewed = false
			}
			firstUse = false
			confirmed, offset = next, next
			if o.Progress != nil {
				o.Progress(next, next)
			}
			if offset == size {
				return nil
			}
			continue
		}
		failure := transferFailure(status, retryAfter(res))
		// Only a 401 on the very first use rejects a replacement outright.
		// An expired link after a transport retry can be renewed again.
		if status == 401 && o.Renew != nil && renewed && !firstUse && attempts < len(o.RetryDelays) {
			if err := waitRetry(ctx, max(o.RetryDelays[attempts], failure.RetryAfter)); err != nil {
				return err
			}
			attempts++
			renewed = false
		}
		for status == 401 && o.Renew != nil && !renewed {
			fresh, e := o.Renew(ctx)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if e == nil {
				renewed, firstUse = true, true
				link = fresh
				failure = nil
				break
			}
			var apiErr *Error
			var transferErr *TransferError
			var network net.Error
			switch {
			case errors.As(e, &apiErr):
				failure = transferFailure(apiErr.Status, apiErr.RetryAfter)
			case errors.As(e, &transferErr):
				failure = transferErr
			case errors.As(e, &network), errors.Is(e, io.ErrUnexpectedEOF):
				failure = transferFailure(0, 0)
			default:
				return e
			}
			if !failure.Retryable || attempts >= len(o.RetryDelays) {
				return failure
			}
			attempts++
			if err = waitRetry(ctx, max(o.RetryDelays[attempts-1], failure.RetryAfter)); err != nil {
				return err
			}
		}
		if failure != nil {
			if !failure.Retryable || attempts >= len(o.RetryDelays) {
				return failure
			}
			firstUse = false
			delay := max(o.RetryDelays[attempts], failure.RetryAfter)
			attempts++
			if err = waitRetry(ctx, delay); err != nil {
				return err
			}
		}
		offset = -1
	}
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}
