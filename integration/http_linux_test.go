//go:build linux

package integration_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	adapter "github.com/k2b-dev/filegate/v8/adapter/http"
	"github.com/k2b-dev/filegate/v8/domain"
	"github.com/k2b-dev/filegate/v8/infra/filesystem"
	sdk "github.com/k2b-dev/filegate/v8/sdk/filegate"
)

const token = "test-only-secret"

type server struct {
	*httptest.Server
	c   *sdk.Client
	now atomic.Int64
}

func serve(t *testing.T, x *fixture, tus bool) *server {
	t.Helper()
	s := &server{Server: httptest.NewUnstartedServer(nil)}
	s.now.Store(1700000000)
	l := adapter.Defaults()
	l.Uploads = 1
	l.Downloads = 1
	h, e := adapter.New(x.r, adapter.Options{Token: token, PublicURL: "http://" + s.Listener.Addr().String(), Origins: []string{"https://example.org"}, Limits: l, Tus: tus, Now: func() time.Time { return time.Unix(s.now.Load(), 0) }})
	if e != nil {
		t.Fatal(e)
	}
	s.Config.Handler = h
	s.Start()
	t.Cleanup(s.Close)
	s.c, e = sdk.New(s.URL, token, nil)
	if e != nil {
		t.Fatal(e)
	}
	return s
}

func send(t *testing.T, method, link, body string, status int, headers ...string) http.Header {
	t.Helper()
	req, err := http.NewRequest(method, link, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != status {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("%s got %d want %d %s", method, res.StatusCode, status, b)
	}
	return res.Header
}

func TestTusProtocol(t *testing.T) {
	x := setup(t)
	s := serve(t, x, true)
	u, err := s.c.CreateUpload(ctx, "out", 3, sdk.WriteOptions{}, sdk.LeaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	v := "Tus-Resumable"
	mime := "application/offset+octet-stream"
	head := send(t, "HEAD", u.URL, "", 200, v, "1.0.0")
	if head.Get("Upload-Offset") != "0" || head.Get("Upload-Length") != "3" || head.Get("Cache-Control") != "no-store" {
		t.Fatal(head)
	}
	if send(t, "HEAD", u.URL, "", 412, v, "2.0.0").Get("Tus-Version") != "1.0.0" {
		t.Fatal("version")
	}
	send(t, "GET", u.URL, "", 403, v, "1.0.0")
	send(t, "HEAD", u.URL, "", 400, "X-Filegate-Execution", "{}")
	send(t, "PATCH", u.URL, "x", 415, v, "1.0.0")
	patch := func(data, offset string, status int) http.Header {
		return send(t, "PATCH", u.URL, data, status, v, "1.0.0", "Content-Type", mime, "Upload-Offset", offset)
	}
	patch("xxx", "1", 409)
	patch("xxxx", "0", 413)
	patch("xx", "9223372036854775808", 400)
	if h := patch("ab", "0", 204); h.Get("Upload-Offset") != "2" || h.Get("Upload-Expires") == "" {
		t.Fatal(h)
	}
	send(t, "POST", u.URL, "c", 204, v, "1.0.0", "X-HTTP-Method-Override", "PATCH", "Content-Type", mime, "Upload-Offset", "2")
	if send(t, "HEAD", u.URL, "", 200, v, "1.0.0").Get("Upload-Offset") != "3" {
		t.Fatal("offset")
	}
	s.now.Add(61)
	send(t, "OPTIONS", u.URL, "", 204, "Origin", "https://example.org")
	send(t, "HEAD", u.URL, "", 401, v, "1.0.0")
	if _, err = s.c.Commit(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if got := read(t, x.r, "out"); got != "abc" {
		t.Fatal(got)
	}
	empty, err := s.c.CreateUpload(ctx, "empty", 0, sdk.WriteOptions{}, sdk.LeaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.c.Commit(ctx, empty.ID); err != nil {
		t.Fatal(err)
	}
}

func TestGoResumeAndStream(t *testing.T) {
	x := setup(t)
	s := serve(t, x, true)
	u, err := s.c.CreateUpload(ctx, "a\xff", 9, sdk.WriteOptions{}, sdk.LeaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	data := strings.NewReader("abcdefghi")
	err = sdk.Resume(child, u.URL, data, 9, sdk.TransferOptions{ChunkSize: 3, Progress: func(_, n int64) {
		if n == 3 {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Interrupt the next PATCH while its unconfirmed tail is on disk.
	c, err := net.Dial("tcp", s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "PATCH %s HTTP/1.1\r\nHost: local\r\nContent-Type: application/offset+octet-stream\r\nTus-Resumable: 1.0.0\r\nUpload-Offset: 3\r\nContent-Length: 3\r\n\r\nXX", u.URL)
	item := filepath.Join(x.stage, "tus-"+u.ID, "data/item")
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, e := os.Stat(item)
		if e != nil {
			t.Fatal(e)
		}
		if st.Size() == 5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("unconfirmed bytes did not reach staging")
		}
		time.Sleep(time.Millisecond)
	}
	c.Close()
	s.Close()
	if e := restart(t, x, 1700000001); e != nil {
		t.Fatal(e)
	}
	s = serve(t, x, true)
	s.now.Add(61)
	expired, err := s.c.Renew(ctx, u.ID, sdk.LeaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.now.Add(61)
	first := int64(-1)
	err = sdk.Resume(ctx, expired.URL, data, 9, sdk.TransferOptions{ChunkSize: 3, ConfirmSource: func(src io.ReaderAt) error {
		if src != data {
			return errors.New("wrong source")
		}
		return nil
	}, Renew: func(c context.Context) (string, error) {
		l, e := s.c.Renew(c, u.ID, sdk.LeaseOptions{})
		return l.URL, e
	}, Progress: func(_, n int64) {
		if first < 0 {
			first = n
		}
	}})
	if err != nil || first != 3 {
		t.Fatal(first, err)
	}
	if _, err = s.c.Commit(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	seen := 0
	if err = s.c.Stream(ctx, ".", func(n sdk.Node) error {
		seen++
		if n.RawPath() != "a\xff" {
			return fmt.Errorf("wrong path %q", n.RawPath())
		}
		lease, err := s.c.DirectDownload(ctx, n.RawPath(), sdk.LeaseOptions{})
		if err != nil {
			return err
		}
		send(t, "GET", lease.URL, "", 206, "Range", "bytes=0-2")
		return nil
	}); err != nil || seen != 1 {
		t.Fatal(err, seen)
	}
	if read(t, x.r, "a\xff") != "abcdefghi" {
		t.Fatal("bytes")
	}
}

func TestReadOnlyAndExternalChanges(t *testing.T) {
	x := setup(t)
	s := serve(t, x, false)
	if _, err := s.c.CreateUpload(ctx, "path", 4, sdk.WriteOptions{}, sdk.LeaseOptions{}); err == nil {
		t.Fatal("tus enabled")
	}
	grant, err := s.c.DirectUpload(ctx, "out", 3, sdk.WriteOptions{}, sdk.LeaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	x.r.Config.ReadOnly = true
	s = serve(t, x, false)
	_, suffix, ok := strings.Cut(grant.URL, "/v1/")
	if !ok {
		t.Fatal("grant")
	}
	send(t, "PUT", s.URL+"/v1/"+suffix, "abc", 403)
	if _, e := s.c.Mkdir(ctx, "dir", sdk.DirectoryOptions{}); e == nil {
		t.Fatal("read-only mkdir")
	}
	if _, e := s.c.DirectUpload(ctx, "path", 4, sdk.WriteOptions{}, sdk.LeaseOptions{}); e == nil {
		t.Fatal("read-only issuance")
	}
	root := x.data
	if err = os.Mkdir(filepath.Join(root, ".filegate"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("external", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "external"), []byte("visible"), 0600); err != nil {
		t.Fatal(err)
	}
	page, err := s.c.List(ctx, ".", sdk.ListingOptions{Sort: "name"})
	if err != nil || len(page.Items) != 2 || page.Items[1].Type != "symlink" {
		t.Fatal(page, err)
	}
	for _, p := range []string{"link", "../token", ".filegate/x", "/etc/passwd"} {
		res, e := s.c.ContentRaw(ctx, p, nil)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		if res.StatusCode < 400 {
			t.Fatalf("served %s", p)
		}
	}
	if err = os.Rename(filepath.Join(root, "external"), filepath.Join(root, "other")); err != nil {
		t.Fatal(err)
	}
	if _, err = s.c.Stat(ctx, "external"); err == nil {
		t.Fatal("stale")
	}
	if _, err = s.c.Stat(ctx, "other"); err != nil {
		t.Fatal(err)
	}
}

func TestDirectLinkScope(t *testing.T) {
	x := setup(t)
	s := serve(t, x, false)
	u, e := s.c.DirectUpload(ctx, "out", 3, sdk.WriteOptions{}, sdk.LeaseOptions{})
	if e != nil {
		t.Fatal(e)
	}
	send(t, "PUT", u.URL+"?overwrite=true", "abc", 400)
	send(t, "PUT", u.URL, "ab", 400)
	send(t, "GET", u.URL, "", 403)
	send(t, "PUT", u.URL, "abc", 201)
	send(t, "PUT", u.URL, "xyz", 409)
	l, e := s.c.DirectDownload(ctx, "out", sdk.LeaseOptions{})
	if e != nil {
		t.Fatal(e)
	}
	send(t, "GET", l.URL, "", 416, "Range", "bytes=4-")
	send(t, "HEAD", l.URL, "", 200)
	for _, other := range []struct {
		x   *fixture
		key string
	}{{x, "rotated"}, {setup(t), token}} {
		h, e := adapter.New(other.x.r, adapter.Options{Token: other.key, PublicURL: s.URL, Limits: adapter.Defaults()})
		if e != nil {
			t.Fatal(e)
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, httptest.NewRequest("GET", l.URL, nil))
		if res.Code != 401 {
			t.Fatal(res.Code)
		}
	}
	s.now.Add(61)
	send(t, "HEAD", l.URL, "", 401)
	for _, route := range []string{"entries?path=.&stream=maybe", "entries?path=.&limit=1&limit=2", "stat?path=.&bogus=x", "content?path=out&overwrite=true"} {
		send(t, "GET", s.URL+"/v1/"+route, "", 400, "Authorization", "Bearer "+token)
	}
}

func TestUploadStallReleasesSlot(t *testing.T) {
	x := setup(t)
	l := adapter.Defaults()
	l.Uploads = 1
	l.TransferIdle = 750 * time.Millisecond
	h, e := adapter.New(x.r, adapter.Options{Token: token, Limits: l})
	if e != nil {
		t.Fatal(e)
	}
	s := httptest.NewServer(h)
	defer s.Close()
	conn, e := net.Dial("tcp", s.Listener.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "PUT /v1/content?path=stall HTTP/1.1\r\nHost: local\r\nAuthorization: Bearer %s\r\nExpect: 100-continue\r\nContent-Length: 10\r\n\r\n", token)
	r := bufio.NewReader(conn)
	res, e := http.ReadResponse(r, nil)
	if e != nil || res.StatusCode != 100 {
		t.Fatal(res, e)
	}
	res.Body.Close()
	auth := []string{"Authorization", "Bearer " + token}
	if header := send(t, "PUT", s.URL+"/v1/content?path=other", "ok", 503, auth...); header.Get("Retry-After") != "2" {
		t.Fatal(header)
	}
	res, e = http.ReadResponse(r, nil)
	if e != nil || res.StatusCode != 408 {
		t.Fatal(res, e)
	}
	res.Body.Close()
	send(t, "PUT", s.URL+"/v1/content?path=other", "ok", 201, auth...)
	if _, e = x.r.Stat("stall"); !os.IsNotExist(e) {
		t.Fatal(e)
	}
}

func TestHTTP2InterruptedPatch(t *testing.T) {
	x := setup(t)
	u, e := x.r.CreateUpload("out", 6, domain.WriteOptions{})
	if e != nil {
		t.Fatal(e)
	}
	s := httptest.NewUnstartedServer(nil)
	s.EnableHTTP2 = true
	h, e := adapter.New(x.r, adapter.Options{Token: token, PublicURL: "https://" + s.Listener.Addr().String(), Limits: adapter.Defaults(), Tus: true})
	if e != nil {
		t.Fatal(e)
	}
	s.Config.Handler = h
	s.StartTLS()
	defer s.Close()
	c, e := sdk.New(s.URL, token, s.Client())
	if e != nil {
		t.Fatal(e)
	}
	lease, e := c.Renew(ctx, u.ID, sdk.LeaseOptions{})
	if e != nil {
		t.Fatal(e)
	}
	body, writer := io.Pipe()
	defer writer.Close()
	req, e := http.NewRequest("PATCH", lease.URL, body)
	if e != nil {
		t.Fatal(e)
	}
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Upload-Offset", "0")
	fail := make(chan error, 1)
	go func() {
		res, e := s.Client().Do(req)
		if res != nil {
			res.Body.Close()
		}
		fail <- e
	}()
	if _, e = writer.Write([]byte("bad")); e != nil {
		t.Fatal(e)
	}
	writer.CloseWithError(io.ErrUnexpectedEOF)
	if e = <-fail; e == nil {
		t.Fatal("interruption accepted")
	}
	if e = sdk.Resume(ctx, lease.URL, strings.NewReader("abcdef"), 6, sdk.TransferOptions{HTTP: s.Client(), ChunkSize: 3, RetryDelays: []time.Duration{0, 0}}); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Commit(ctx, u.ID); e != nil || read(t, x.r, "out") != "abcdef" {
		t.Fatal(e)
	}
}

func TestOpenPatchTakeover(t *testing.T)              { testOpenPatch(t, false) }
func TestExecutionOpenPatchSingleWorker(t *testing.T) { testOpenPatch(t, true) }
func testOpenPatch(t *testing.T, execution bool) {
	for _, abort := range []bool{false, true} {
		var x *fixture
		if execution {
			x = executionFixture(t)
			x.files.(interface{ ConfigureWorkers(int, time.Duration) }).ConfigureWorkers(1, time.Minute)
		} else {
			x = setup(t)
		}
		s := serve(t, x, true)
		if execution {
			var e error
			s.c, e = s.c.WithExecution(sdk.ExecutionIdentity{UID: executionUID, GID: executionGID})
			if e != nil {
				t.Fatal(e)
			}
		}
		u, e := s.c.CreateUpload(ctx, "out", 6, sdk.WriteOptions{}, sdk.LeaseOptions{})
		if e != nil {
			t.Fatal(e)
		}
		c, e := net.Dial("tcp", s.Listener.Addr().String())
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(c, "PATCH %s HTTP/1.1\r\nHost: local\r\nContent-Type: application/offset+octet-stream\r\nTus-Resumable: 1.0.0\r\nUpload-Offset: 0\r\nExpect: 100-continue\r\nContent-Length: 6\r\n\r\n", u.URL)
		reader := bufio.NewReader(c)
		res, e := http.ReadResponse(reader, nil)
		if e != nil || res.StatusCode != 100 {
			t.Fatal(res, e)
		}
		res.Body.Close()
		fmt.Fprint(c, "old")
		h := send(t, "HEAD", u.URL, "", 200, "Tus-Resumable", "1.0.0")
		if h.Get("Upload-Offset") != "0" {
			t.Fatal(h)
		}
		s.now.Add(61)
		h = send(t, "HEAD", u.URL, "", 401, "Tus-Resumable", "1.0.0")
		if h.Get("Tus-Resumable") != "1.0.0" {
			t.Fatal(h)
		}
		lease, e := s.c.Renew(ctx, u.ID, sdk.LeaseOptions{})
		if e != nil {
			t.Fatal(e)
		}
		if abort {
			if e = s.c.Abort(ctx, u.ID); e != nil {
				t.Fatal(e)
			}
			send(t, "HEAD", lease.URL, "", 404, "Tus-Resumable", "1.0.0")
		} else {
			local, cancel := context.WithTimeout(ctx, 6*time.Second)
			e = sdk.Resume(local, lease.URL, strings.NewReader("abcdef"), 6, sdk.TransferOptions{RetryDelays: []time.Duration{}})
			cancel()
			if e != nil {
				t.Fatal(e)
			}
			if _, e = s.c.Commit(ctx, u.ID); e != nil || read(t, x.r, "out") != "abcdef" {
				t.Fatal(e)
			}
		}
		c.Close()
	}
}

func TestKeepAliveStallAndEarlyRejection(t *testing.T) {
	x := setup(t)
	l := adapter.Defaults()
	l.TransferIdle = 250 * time.Millisecond
	h, e := adapter.New(x.r, adapter.Options{Token: token, Limits: l})
	if e != nil {
		t.Fatal(e)
	}
	s := httptest.NewServer(h)
	defer s.Close()
	for _, tc := range []struct {
		q    string
		code int
	}{{"path=stall", 408}, {"bad=key", 400}} {
		c, e := net.Dial("tcp", s.Listener.Addr().String())
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(4 * time.Second))
		fmt.Fprintf(c, "PUT /v1/content?%s HTTP/1.1\r\nHost: local\r\nAuthorization: Bearer %s\r\nContent-Length: 1000\r\n\r\nabc", tc.q, token)
		res, e := http.ReadResponse(bufio.NewReader(c), nil)
		if e != nil || res.StatusCode != tc.code || !res.Close {
			t.Fatal(res, e)
		}
		res.Body.Close()
	}
	shutdown, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := s.Config.Shutdown(shutdown); err != nil {
		t.Fatal(err)
	}
}

type stalledPage struct {
	*httptest.ResponseRecorder
	writing, release chan struct{}
	deadline         bool
}

func (p *stalledPage) SetWriteDeadline(t time.Time) error { p.deadline = !t.IsZero(); return nil }
func (p *stalledPage) Write(b []byte) (int, error) {
	select {
	case <-p.writing:
	default:
		close(p.writing)
	}
	<-p.release
	return p.ResponseRecorder.Write(b)
}
func TestMaterializedPageReleasesSlot(t *testing.T) {
	x := setup(t)
	l := adapter.Defaults()
	l.Scans = 1
	h, e := adapter.New(x.r, adapter.Options{Token: token, Limits: l})
	if e != nil {
		t.Fatal(e)
	}
	req := func() *http.Request {
		r := httptest.NewRequest("GET", "/v1/entries", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	p := &stalledPage{ResponseRecorder: httptest.NewRecorder(), writing: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(p, req()) }()
	<-p.writing
	other := httptest.NewRecorder()
	h.ServeHTTP(other, req())
	close(p.release)
	<-done
	if !p.deadline || other.Code != 200 {
		t.Fatal(p.deadline, other.Code)
	}
}

func TestCopyAndDeleteShareCapacity(t *testing.T) {
	x := setup(t)
	put(t, x.r, "src", "content", domain.WriteOptions{})
	put(t, x.r, "other", "unrelated", domain.WriteOptions{})
	block, release := make(chan struct{}), make(chan struct{})
	x.r.Files = &directoryFiles{Files: x.files, beforeRename: func(_, target string) error {
		if target == "copy" {
			close(block)
			<-release
		}
		return nil
	}}
	l := adapter.Defaults()
	l.Mutations = 1
	h, e := adapter.New(x.r, adapter.Options{Token: token, Limits: l})
	if e != nil {
		t.Fatal(e)
	}
	s := httptest.NewServer(h)
	defer s.Close()
	c, e := sdk.New(s.URL, token, nil)
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, e := c.Copy(ctx, "src", "copy", true); done <- e }()
	select {
	case <-block:
	case e := <-done:
		t.Fatalf("copy returned before publish: %v", e)
	}
	e = c.Remove(ctx, "src", true)
	single := c.Remove(ctx, "other", false)
	close(release)
	if single != nil {
		t.Fatal(single)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var failure *sdk.Error
	if !errors.As(e, &failure) || failure.Status != 503 || failure.Code != "mutation_capacity" || failure.RetryAfter != time.Duration(l.RetryAfter)*time.Second {
		t.Fatal(e)
	}
	if e = c.Remove(ctx, "src", true); e != nil {
		t.Fatal(e)
	}
}

func TestExecutionDownloadReleasesWorker(t *testing.T) {
	x := executionFixture(t)
	x.files.(interface{ ConfigureWorkers(int, time.Duration) }).ConfigureWorkers(1, time.Minute)
	put(t, x.r, "data", "file", domain.WriteOptions{})
	h, err := adapter.New(x.r, adapter.Options{Token: token, Limits: adapter.Defaults()})
	if err != nil {
		t.Fatal(err)
	}
	get := func(route string) *http.Request {
		req := httptest.NewRequest("GET", route, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Filegate-Execution", `{"uid":21001,"gid":21002}`)
		return req
	}
	p := &stalledPage{ResponseRecorder: httptest.NewRecorder(), writing: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(p, get("/v1/content?path=data")) }()
	<-p.writing
	other := httptest.NewRecorder()
	h.ServeHTTP(other, get("/v1/stat?path=data"))
	close(p.release)
	<-done
	if p.Code != 200 || other.Code != 200 || !p.deadline {
		t.Fatal(p.Code, other.Code, p.deadline)
	}
}

func TestStreamSlotIndependentOfSortedPages(t *testing.T) {
	x := setup(t)
	put(t, x.r, "file", "abc", domain.WriteOptions{})
	l := adapter.Defaults()
	l.Scans = 1
	l.Streams = 1
	h, e := adapter.New(x.r, adapter.Options{Token: token, Limits: l})
	if e != nil {
		t.Fatal(e)
	}
	get := func(route string) *http.Request {
		r := httptest.NewRequest("GET", route, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	p := &stalledPage{ResponseRecorder: httptest.NewRecorder(), writing: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(p, get("/v1/entries?stream=true")) }()
	<-p.writing
	other := httptest.NewRecorder()
	h.ServeHTTP(other, get("/v1/entries"))
	stream := httptest.NewRecorder()
	h.ServeHTTP(stream, get("/v1/entries?stream=true"))
	close(p.release)
	<-done
	if !p.deadline || other.Code != 200 || stream.Code != 503 {
		t.Fatal(p.deadline, other.Code, stream.Code)
	}
}

func TestHTTP2BodyTimeout(t *testing.T) {
	x := setup(t)
	l := adapter.Defaults()
	l.TransferIdle = 250 * time.Millisecond
	h, e := adapter.New(x.r, adapter.Options{Token: token, Limits: l})
	if e != nil {
		t.Fatal(e)
	}
	s := httptest.NewUnstartedServer(h)
	s.EnableHTTP2 = true
	s.StartTLS()
	defer s.Close()
	reader, writer := io.Pipe()
	defer writer.Close()
	local, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(local, "PUT", s.URL+"/v1/content?path=stall", reader)
	if e != nil {
		t.Fatal(e)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, e := s.Client().Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	if res.ProtoMajor != 2 || res.StatusCode != 408 {
		t.Fatal(res.Status, res.Proto)
	}
}

func TestMalformedRequestBody(t *testing.T) {
	x := setup(t)
	s := serve(t, x, false)
	c, err := net.Dial("tcp", s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "PUT /v1/content?path=bad HTTP/1.1\r\nHost: local\r\nAuthorization: Bearer %s\r\nTransfer-Encoding: chunked\r\n\r\ninvalid\r\n", token)
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatal(res.Status)
	}
	if _, err = x.r.Stat("bad"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestInterruptedStreamBeforeFirstEntry(t *testing.T) {
	x := setup(t)
	put(t, x.r, "entry", "abc", domain.WriteOptions{})
	h, err := adapter.New(x.r, adapter.Options{Token: token, Limits: adapter.Defaults()})
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancelCause(r.Context())
		cancel(http.ErrServerClosed)
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	defer s.Close()
	req, err := http.NewRequest("GET", s.URL+"/v1/entries?stream=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 503 || !strings.Contains(string(b), `"error":"interrupted"`) || res.Header.Get("Retry-After") == "" {
		t.Fatal(res.Status, string(b), err)
	}
}

// Interrupt an admitted mutation at its final worker call. The HTTP context
// stops the traversal, while the worker must still return a definite result.
type interruptExecution struct {
	*filesystem.Files
	cancel context.CancelCauseFunc
}

func (f interruptExecution) WithExecution(ctx context.Context, uid, gid uint32, groups []uint32) (domain.Files, func(), error) {
	files, closeWorker, err := f.Files.WithExecution(ctx, uid, gid, groups)
	if err != nil {
		return nil, nil, err
	}
	return interruptMutation{files.(domain.ExecutionFiles), ctx, f.cancel}, closeWorker, nil
}

type interruptMutation struct {
	domain.ExecutionFiles
	worker context.Context
	cancel context.CancelCauseFunc
}

func (f interruptMutation) RemoveObserved(name string, parent, entry os.FileInfo) error {
	f.cancel(http.ErrServerClosed)
	if f.worker.Err() != nil {
		return domain.ErrUncertain
	}
	return f.ExecutionFiles.RemoveObserved(name, parent, entry)
}

func (f interruptMutation) Rename(a, b string, replace bool) error {
	if a == "src" {
		f.cancel(context.Canceled)
	} else {
		f.cancel(http.ErrServerClosed)
	}
	if f.worker.Err() != nil {
		return domain.ErrUncertain
	}
	return f.ExecutionFiles.Rename(a, b, replace)
}

func TestExecutionInterruptDuringMutation(t *testing.T) {
	for _, op := range []string{"delete", "copy", "move"} {
		t.Run(op, func(t *testing.T) {
			x := executionFixture(t)
			if err := os.Mkdir(x.data+"/src", 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(x.data+"/src", 0777); err != nil {
				t.Fatal(err)
			}
			executionFile(t, x, "src/leaf", 0644)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			x.r.Files = interruptExecution{x.files.(*filesystem.Files), cancel}
			h, err := adapter.New(x.r, adapter.Options{Token: token, Limits: adapter.Defaults()})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(ctx, "DELETE", "/v1/entries?path=src&recursive=true", nil)
			if op != "delete" {
				body := fmt.Sprintf(`{"path":"src","target":{"path":"dst"},"recursive":%t}`, op == "copy")
				req = httptest.NewRequestWithContext(ctx, "POST", "/v1/"+op, strings.NewReader(body))
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-Filegate-Execution", `{"uid":21001,"gid":21002}`)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if op == "move" {
				if w.Code != 200 || !errors.Is(context.Cause(ctx), context.Canceled) {
					t.Fatal(w.Code, w.Body.String())
				}
				if _, err := os.Stat(x.data + "/dst/leaf"); err != nil {
					t.Fatal(err)
				}
				return
			}
			if w.Code != 503 || !strings.Contains(w.Body.String(), `"error":"interrupted"`) || !strings.Contains(w.Body.String(), `"completed":1`) || w.Header().Get("Retry-After") == "" {
				t.Fatal(w.Code, w.Body.String())
			}
			dir := "src"
			if op == "copy" {
				dir = "dst"
			}
			if entries, err := os.ReadDir(x.data + "/" + dir); err != nil || len(entries) != 0 {
				t.Fatal(entries, err)
			}
		})
	}
}

func TestTusOverridePreservesRequestMethod(t *testing.T) {
	x := setup(t)
	s := serve(t, x, true)
	u, err := s.c.CreateUpload(ctx, "out", 1, sdk.WriteOptions{}, sdk.LeaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", u.URL, nil)
	r.Header.Set("X-HTTP-Method-Override", "HEAD")
	r.Header.Set("Tus-Resumable", "1.0.0")
	w := httptest.NewRecorder()
	s.Config.Handler.ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Upload-Offset") != "0" || r.Method != "POST" {
		t.Fatal(w.Code, r.Method, w.Body.String())
	}
}
