package filegate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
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

type progress struct {
	r           io.Reader
	start, sent int64
	fn          func(int64, int64)
	tick        func()
}

func (p *progress) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.sent += int64(n)
	if n > 0 {
		p.tick()
	}
	if n > 0 && p.fn != nil {
		p.fn(p.start+p.sent, p.start)
	}
	return n, err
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
	if offset >= 0 {
		method = "PATCH"
		body = &progress{r: io.NewSectionReader(data, offset, length), start: offset, fn: o.Progress, tick: func() { timer.Reset(o.Timeout) }}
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
	if err != nil {
		return nil, errTransport
	}
	resp.Body.Close()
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
			}
			confirmed, offset = next, next
			if o.Progress != nil {
				o.Progress(next, next)
			}
			if offset == size {
				return nil
			}
			continue
		}
		if attempts >= len(o.RetryDelays) {
			return fmt.Errorf("upload retry budget exhausted (HTTP %d)", status)
		}
		delay := o.RetryDelays[attempts]
		attempts++
		if status == 401 && o.Renew != nil {
			link, err = o.Renew(ctx)
			if err != nil {
				return err
			}
			delay = 0
		} else if status != 0 && status != 409 && status != 423 && status != 408 && status != 429 && status < 500 {
			return fmt.Errorf("upload rejected (HTTP %d)", status)
		}
		if res != nil {
			if secs, e := strconv.ParseUint(res.Header.Get("Retry-After"), 10, 32); e == nil {
				delay = max(delay, time.Duration(secs)*time.Second)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		offset = -1
	}
}
