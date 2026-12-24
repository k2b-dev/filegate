// Package cli runs the single-directory Filegate service.
package cli

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	httpadapter "github.com/k2b-dev/filegate/v8/adapter/http"
	"github.com/k2b-dev/filegate/v8/domain"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Server struct {
		Listen          string        `yaml:"listen"`
		PublicURL       string        `yaml:"public_url"`
		AllowedOrigins  []string      `yaml:"allowed_origins"`
		HeaderTimeout   time.Duration `yaml:"header_timeout"`
		IdleTimeout     time.Duration `yaml:"idle_timeout"`
		Shutdown        time.Duration `yaml:"shutdown_timeout"`
		ShutdownCleanup time.Duration `yaml:"shutdown_cleanup"`
		HeaderBytes     int           `yaml:"header_bytes"`
	} `yaml:"server"`
	Root          string        `yaml:"root"`
	Staging       string        `yaml:"staging_dir"`
	ReadOnly      bool          `yaml:"read_only"`
	Execution     bool          `yaml:"execution"`
	WorkerTimeout time.Duration `yaml:"worker_timeout"`
	Workers       int           `yaml:"workers"`
	Auth          struct {
		TokenFile string `yaml:"token_file"`
	} `yaml:"auth"`
	Limits struct {
		httpadapter.Limits `yaml:",inline"`
		FileBytes          int64 `yaml:"file_bytes"`
		CopyBytes          int64 `yaml:"copy_bytes"`
		Entries            int   `yaml:"entries"`
		Depth              int   `yaml:"depth"`
	} `yaml:"limits"`
	Tus struct {
		Enabled             bool          `yaml:"enabled"`
		Cleanup             time.Duration `yaml:"cleanup"`
		domain.UploadLimits `yaml:",inline"`
	} `yaml:"tus"`
}

func defaults() Config {
	c := Config{ReadOnly: true, Workers: 32, WorkerTimeout: 30 * time.Second}
	c.Server.Listen = "127.0.0.1:8080"
	c.Server.HeaderTimeout = 10 * time.Second
	c.Server.IdleTimeout = 90 * time.Second
	c.Server.Shutdown = time.Minute
	c.Server.HeaderBytes = 64 << 10
	c.Limits.Limits = httpadapter.Defaults()
	c.Limits.FileBytes = 10 << 30
	c.Limits.CopyBytes = 50 << 30
	c.Limits.Entries = 100000
	c.Limits.Depth = 128
	c.Tus.Cleanup = 5 * time.Minute
	c.Tus.UploadLimits = domain.UploadLimits{Count: 100, Bytes: 100 << 30, Lifetime: 24 * time.Hour}
	return c
}

func LoadConfig(file string) (Config, error) {
	c := defaults()
	f, e := os.Open(file)
	if e != nil {
		return c, e
	}
	defer f.Close()
	d := yaml.NewDecoder(f)
	d.KnownFields(true)
	if e = d.Decode(&c); e != nil {
		return c, fmt.Errorf("invalid configuration (v7 roots/state_dir require migration to a single root): %w", e)
	}
	if d.Decode(new(any)) != io.EOF {
		return c, fmt.Errorf("expected one YAML document")
	}
	return c, c.validate()
}

func origin(s string) bool {
	u, e := url.Parse(s)
	return e == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && s == u.Scheme+"://"+u.Host
}

func (c *Config) validate() error {
	_, port, e := net.SplitHostPort(c.Server.Listen)
	if e != nil {
		return e
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("invalid listen port")
	}
	if c.Server.PublicURL != "" && !origin(c.Server.PublicURL) {
		return fmt.Errorf("invalid public_url")
	}
	for _, s := range c.Server.AllowedOrigins {
		if !origin(s) {
			return fmt.Errorf("invalid origin")
		}
	}
	if c.ReadOnly && (c.Staging != "" || c.Tus.Enabled) {
		return fmt.Errorf("read_only excludes staging_dir and tus")
	}
	if c.Tus.Enabled && c.Server.PublicURL == "" {
		return fmt.Errorf("tus requires public_url")
	}
	dirs := []*string{&c.Root}
	if !c.ReadOnly {
		dirs = append(dirs, &c.Staging)
	}
	for _, p := range dirs {
		if !filepath.IsAbs(*p) {
			return fmt.Errorf("root and writable staging_dir must be absolute")
		}
		canonical, e := filepath.EvalSymlinks(*p)
		if e != nil {
			return e
		}
		st, e := os.Stat(canonical)
		if e != nil || !st.IsDir() {
			return fmt.Errorf("expected an existing directory")
		}
		*p = canonical
	}
	if !c.ReadOnly && overlap(c.Root, c.Staging) {
		return fmt.Errorf("staging_dir overlaps root")
	}
	if !filepath.IsAbs(c.Auth.TokenFile) {
		return fmt.Errorf("token path must be absolute")
	}
	token, e := filepath.EvalSymlinks(c.Auth.TokenFile)
	if e != nil {
		return e
	}
	if st, e := os.Stat(token); e != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("token must be a regular file")
	}
	if overlap(c.Root, token) || (!c.ReadOnly && overlap(c.Staging, token)) {
		return fmt.Errorf("token must be outside data and staging directories")
	}
	if c.Server.ShutdownCleanup < 0 || c.Server.ShutdownCleanup >= c.Server.Shutdown {
		return fmt.Errorf("shutdown_cleanup must be nonnegative and shorter than shutdown_timeout")
	}
	l := c.Limits
	if l.MaxPage < l.Page || l.Lease < time.Second || l.Lease > l.MaxLease || l.MaxLease%time.Second != 0 || l.Lease%time.Second != 0 {
		return fmt.Errorf("invalid page or lease limits")
	}
	for _, v := range []int{c.Workers, c.Server.HeaderBytes, l.Uploads, l.Downloads, l.Scans, l.Streams, l.StreamEntries, l.Mutations, l.MaxPage, l.Page, l.SearchHits, l.RetryAfter, l.Entries, l.Depth, c.Tus.Count} {
		if v <= 0 || v > 1<<30 {
			return fmt.Errorf("invalid capacity")
		}
	}
	for _, v := range []time.Duration{c.WorkerTimeout, c.Server.HeaderTimeout, c.Server.IdleTimeout, c.Server.Shutdown, l.TransferIdle, l.MutationTime, l.Takeover, l.ScanTime, c.Tus.Cleanup, c.Tus.Lifetime} {
		if v <= 0 {
			return fmt.Errorf("invalid duration")
		}
	}
	if l.FileBytes <= 0 || l.CopyBytes <= 0 || l.JSONBytes <= 0 || c.Tus.Bytes <= 0 {
		return fmt.Errorf("invalid byte limit")
	}
	return checkLayout(*c)
}

func overlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+string(os.PathSeparator)) || strings.HasPrefix(b, a+string(os.PathSeparator)) || a == "/" || b == "/"
}

func (c Config) token() (string, error) {
	f, e := os.Open(c.Auth.TokenFile)
	if e != nil {
		return "", e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, 4099))
	if e != nil {
		return "", e
	}
	s := strings.TrimSpace(string(b))
	if len(b) > 4098 || len(s) < 32 || len(s) > 4096 || strings.ContainsAny(s, "\r\n") {
		return "", fmt.Errorf("token file must contain one token of 32–4096 bytes")
	}
	return s, nil
}
