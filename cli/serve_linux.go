//go:build linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	httpadapter "github.com/k2b-dev/filegate/v8/adapter/http"
	"github.com/k2b-dev/filegate/v8/domain"
	"github.com/k2b-dev/filegate/v8/infra/filesystem"
)

func checkLayout(c Config) error {
	if c.Execution && os.Geteuid() != 0 {
		return fmt.Errorf("execution requires a root service")
	}
	files, err := filesystem.Open(c.Root)
	if err != nil {
		return err
	}
	defer files.Close()
	if c.ReadOnly {
		return nil
	}
	return files.CheckStage(c.Staging)
}

func serve(parent context.Context, c Config) error {
	token, e := c.token()
	if e != nil {
		return e
	}
	files, e := filesystem.Open(c.Root)
	if e != nil {
		return e
	}
	defer files.Close()
	files.ConfigureWorkers(c.Workers, c.WorkerTimeout)
	if !c.ReadOnly {
		if e = files.AttachStage(c.Staging); e != nil {
			return e
		}
	}
	root := &domain.Root{
		Files: files, MaxBytes: c.Limits.FileBytes,
		Config: domain.RootConfig{
			Path: c.Root, ReadOnly: c.ReadOnly, Execution: c.Execution,
			MaxDepth: c.Limits.Depth, MaxEntries: c.Limits.Entries, MaxCopyBytes: c.Limits.CopyBytes,
		},
	}
	var limits domain.UploadLimits
	if c.Tus.Enabled {
		limits = c.Tus.UploadLimits
	}
	if e = root.Start(limits, time.Now); e != nil {
		return e
	}
	h, e := httpadapter.New(root, httpadapter.Options{Token: token, PublicURL: c.Server.PublicURL, Origins: c.Server.AllowedOrigins, Version: Version, Tus: c.Tus.Enabled, Limits: c.Limits.Limits})
	if e != nil {
		return e
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: c.Server.HeaderTimeout, IdleTimeout: c.Server.IdleTimeout, MaxHeaderBytes: c.Server.HeaderBytes}
	listener, e := net.Listen("tcp", c.Server.Listen)
	if e != nil {
		return e
	}
	ctx, stop := signal.NotifyContext(parent, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	requests, interrupt := context.WithCancelCause(context.WithoutCancel(parent))
	defer interrupt(http.ErrServerClosed)
	srv.BaseContext = func(net.Listener) context.Context { return requests }
	var tick <-chan time.Time
	if c.Tus.Enabled {
		t := time.NewTicker(c.Tus.Cleanup)
		defer t.Stop()
		tick = t.C
	}
	result := make(chan error, 1)
	go func() { result <- srv.Serve(listener) }()
	for {
		select {
		case <-tick:
			if e := h.Maintain(); e != nil {
				log.Printf("cannot clean private uploads: %v", e)
			}
		case e = <-result:
			if errors.Is(e, http.ErrServerClosed) {
				return nil
			}
			return e
		case <-ctx.Done():
			return shutdown(srv, interrupt, c.Server.Shutdown, c.Server.ShutdownCleanup)
		}
	}
}

// Stop admission first. Reserve the tail of the same deadline for handlers
// to flush mutations, close workers and report any partial result.
func shutdown(srv *http.Server, interrupt context.CancelCauseFunc, total, cleanup time.Duration) error {
	if cleanup == 0 {
		cleanup = total / 5
	}
	log.Printf("shutdown: draining active requests for up to %s", total-cleanup)
	end := time.Now().Add(total)
	drain, cancel := context.WithDeadline(context.Background(), end.Add(-cleanup))
	defer cancel()
	if err := srv.Shutdown(drain); !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	log.Printf("shutdown: interrupting remaining requests, allowing up to %s for cleanup", cleanup)
	interrupt(http.ErrServerClosed)
	final, stop := context.WithDeadline(context.Background(), end)
	defer stop()
	if err := srv.Shutdown(final); err != nil {
		_ = srv.Close()
		return fmt.Errorf("shutdown forced after %s, check affected paths before retrying: %w", total, err)
	}
	return nil
}
