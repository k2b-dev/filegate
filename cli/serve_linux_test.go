//go:build linux

package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	httpadapter "github.com/k2b-dev/filegate/v8/adapter/http"
	"github.com/k2b-dev/filegate/v8/domain"
	"github.com/k2b-dev/filegate/v8/infra/filesystem"
)

func shutdownServer(t *testing.T, h http.Handler) (*httptest.Server, context.CancelCauseFunc) {
	t.Helper()
	ctx, interrupt := context.WithCancelCause(t.Context())
	s := httptest.NewUnstartedServer(h)
	s.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	s.Start()
	t.Cleanup(s.Close)
	return s, interrupt
}

func TestShutdownPhases(t *testing.T) {
	for _, phase := range []string{"drain", "interrupt", "forced"} {
		t.Run(phase, func(t *testing.T) {
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			s, interrupt := shutdownServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				if phase == "interrupt" {
					<-r.Context().Done()
				} else {
					<-release
				}
				if context.Cause(r.Context()) == http.ErrServerClosed {
					w.WriteHeader(503)
				} else {
					w.WriteHeader(204)
				}
			}))
			defer unblock()
			if phase == "drain" {
				s.Config.RegisterOnShutdown(unblock)
			}
			result := make(chan int, 1)
			go func() {
				resp, err := s.Client().Get(s.URL)
				if err != nil {
					result <- 0
					return
				}
				resp.Body.Close()
				result <- resp.StatusCode
			}()
			select {
			case <-started:
			case status := <-result:
				t.Fatal("request did not reach the handler", status)
			}
			total, cleanup := 2*time.Second, time.Second
			if phase == "interrupt" {
				cleanup = total - 100*time.Millisecond
			}
			if phase == "forced" {
				total, cleanup = 300*time.Millisecond, 200*time.Millisecond
			}
			err := shutdown(s.Config, interrupt, total, cleanup)
			status := <-result
			if !strings.Contains(logs.String(), "draining active requests") || strings.Contains(logs.String(), "interrupting remaining requests") != (phase != "drain") {
				t.Fatal(logs.String())
			}
			if phase == "forced" {
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "check affected paths") || status != 0 {
					t.Fatal(status, err)
				}
				return
			}
			if err != nil || (phase == "drain" && status != 204) || (phase == "interrupt" && status != 503) {
				t.Fatal(status, err)
			}
		})
	}
}

func TestShutdownUnblocksStalledDownload(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(dir + "/large")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(1 << 30); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := filesystem.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { files.Close() })
	root := &domain.Root{Files: files, Config: domain.RootConfig{Path: dir, ReadOnly: true}}
	h, err := httpadapter.New(root, httpadapter.Options{Token: "test", Limits: httpadapter.Defaults()})
	if err != nil {
		t.Fatal(err)
	}
	s, interrupt := shutdownServer(t, h)
	req, err := http.NewRequest("GET", s.URL+"/v1/content?path=large", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test")
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	if _, err = io.CopyN(io.Discard, resp.Body, 1); err != nil {
		t.Fatal(err)
	}
	// Keep the socket open without consuming any further response data.
	if err = shutdown(s.Config, interrupt, 3*time.Second, 2900*time.Millisecond); err != nil {
		t.Fatal(err)
	}
}
