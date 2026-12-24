//go:build linux

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k2b-dev/filegate/v8/infra/filesystem"
)

func TestConfigExamples(t *testing.T) {
	dir := t.TempDir()
	data, private := filepath.Join(dir, "cloud"), filepath.Join(dir, "private")
	for _, name := range []string{data, private} {
		if e := os.Mkdir(name, 0700); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(dir+"/token", []byte(strings.Repeat("x", 32)), 0600); e != nil {
		t.Fatal(e)
	}
	example := func(name string) string {
		text, e := os.ReadFile("../packaging/config/" + name + ".yaml")
		if e != nil {
			t.Fatal(e)
		}
		return strings.NewReplacer("/srv/filegate", dir, "/etc/filegate", dir).Replace(string(text))
	}
	load := func(text string) (Config, error) {
		if e := os.WriteFile(dir+"/config", []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
		return LoadConfig(dir + "/config")
	}
	minimal, full := example("conf"), example("writable.example")
	c, e := load(minimal)
	if e != nil || !c.ReadOnly || c.Server.Listen != "127.0.0.1:8080" || c.Execution || c.Tus.Enabled || c.Staging != "" {
		t.Fatal(c, e)
	}
	c, e = load(full)
	if e != nil || c.ReadOnly || !c.Tus.Enabled || c.Limits != defaults().Limits || c.Tus.UploadLimits != defaults().Tus.UploadLimits {
		t.Fatal(c, e)
	}
	if children, e := os.ReadDir(private); e != nil || len(children) > 0 {
		t.Fatal("validate changed staging", e)
	}
	f, e := filesystem.Open(data)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if e = f.AttachStage(private); e != nil {
		t.Fatal(e)
	}
	if _, e = load(full); e != nil {
		t.Fatal("validate against running service", e)
	}
	other, e := filesystem.Open(data)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	if other.AttachStage(private) == nil {
		t.Fatal("second writer")
	}
	for _, extra := range []string{"roots: []", "index: true", "state_dir: /old", "versioning: {}", "managed: true"} {
		if _, e = load(minimal + extra); e == nil || !strings.Contains(e.Error(), "migration") {
			t.Error(extra, e)
		}
	}
	for _, text := range []string{
		minimal + "tus: {enabled: true}",
		minimal + "staging_dir: " + private,
		minimal + "---\n{}",
		minimal + "server: {listen: 'localhost:999999'}",
		minimal + "server: {public_url: 'https://example.org/path'}",
		minimal + "server: {shutdown_cleanup: -1s}",
		minimal + "server: {shutdown_timeout: 2s, shutdown_cleanup: 2s}",
		minimal + "limits: {page: 5000}",
		minimal + "limits: {mutations: 0}",
		minimal + "limits: {stream_entries: 0}",
		minimal + "limits: {takeover_timeout: 0s}",
		minimal + "limits: {mutation_time: -1s}",
		minimal + "limits: {lease: 10m}",
		minimal + "limits: {file_bytes: 9223372036854775808}",
		strings.ReplaceAll(full, private, data),
	} {
		if _, e = load(text); e == nil {
			t.Error("accepted invalid configuration", text)
		}
	}
	if e = os.Chmod(private, 0755); e != nil {
		t.Fatal(e)
	}
	if _, e = load(full); e == nil {
		t.Fatal("unsafe staging permissions")
	}
}
