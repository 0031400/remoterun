package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadServerDefaults(t *testing.T) {
	path := writeConfig(t, `{"listen":"tcp://0.0.0.0:40000","psk":"secret"}`)
	s, err := LoadServer(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Host != "0.0.0.0" || s.Port != 40000 {
		t.Fatalf("host/port = %s/%d", s.Host, s.Port)
	}
	if s.Settings.DefaultTimeout != DefaultTimeout || s.Settings.MaxConnections != DefaultMaxConnections {
		t.Fatalf("defaults not applied: %+v", s.Settings)
	}
	if s.Settings.Shell != "auto" {
		t.Fatalf("shell = %q", s.Settings.Shell)
	}
}

func TestLoadServerOverrides(t *testing.T) {
	path := writeConfig(t, `{
		"listen":"tcp://127.0.0.1:1234",
		"psk":"secret",
		"debug":true,
		"settings":{"default_timeout":5,"max_timeout":10,"max_connections":2,"shell":"bash","forward_allow":["127.0.0.1:80"]}
	}`)
	s, err := LoadServer(path)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Debug || s.Settings.DefaultTimeout != 5 || s.Settings.MaxTimeout != 10 || s.Settings.MaxConnections != 2 {
		t.Fatalf("unexpected settings: %+v", s)
	}
	if s.Settings.Shell != "bash" {
		t.Fatalf("unexpected settings: %+v", s.Settings)
	}
}

func TestLoadServerErrors(t *testing.T) {
	cases := map[string]string{
		"missing listen":    `{"psk":"x"}`,
		"missing psk":       `{"listen":"tcp://127.0.0.1:1"}`,
		"bad scheme":        `{"listen":"udp://127.0.0.1:1","psk":"x"}`,
		"no port":           `{"listen":"tcp://127.0.0.1","psk":"x"}`,
		"port range":        `{"listen":"tcp://127.0.0.1:70000","psk":"x"}`,
		"bad shell":         `{"listen":"tcp://127.0.0.1:1","psk":"x","settings":{"shell":"fish"}}`,
		"max under default": `{"listen":"tcp://127.0.0.1:1","psk":"x","settings":{"default_timeout":10,"max_timeout":5}}`,
		"bad connections":   `{"listen":"tcp://127.0.0.1:1","psk":"x","settings":{"max_connections":-1}}`,
		"unknown field":     `{"listen":"tcp://127.0.0.1:1","psk":"x","bogus":1}`,
		"size too small":    `{"listen":"tcp://127.0.0.1:1","psk":"x","settings":{"max_output_bytes":"100B"}}`,
		"bad size":          `{"listen":"tcp://127.0.0.1:1","psk":"x","settings":{"max_transfer_bytes":"2XB"}}`,
	}
	for name, body := range cases {
		if _, err := LoadServer(writeConfig(t, body)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestLoadServerRoot(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, `{"listen":"tcp://127.0.0.1:1","psk":"x","settings":{"root":`+quote(dir)+`}}`)
	s, err := LoadServer(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Settings.Root != dir {
		t.Fatalf("root = %q, want %q", s.Settings.Root, dir)
	}

	bad := writeConfig(t, `{"listen":"tcp://127.0.0.1:1","psk":"x","settings":{"root":`+quote(filepath.Join(dir, "missing"))+`}}`)
	if _, err := LoadServer(bad); err == nil {
		t.Fatal("expected an error for a missing root")
	}
}

func TestLoadClient(t *testing.T) {
	path := writeConfig(t, `{
		"servers":[
			{"tag":"dev","address":"tcp://10.0.0.1:40000","psk":"a"},
			{"tag":"home","address":"tcp://[::1]:40001","psk":"b"}
		],
		"settings":{"chunk_size":"32KB","output":"json"}
	}`)
	c, err := LoadClient(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Servers) != 2 || c.Servers[1].Host != "::1" || c.Servers[1].Port != 40001 {
		t.Fatalf("servers = %+v", c.Servers)
	}
	if c.Settings.ChunkSize != 32768 || c.Settings.Output != "json" {
		t.Fatalf("settings = %+v", c.Settings)
	}
	if got := c.Servers[0].Endpoint(); got != "10.0.0.1:40000" {
		t.Fatalf("endpoint = %q", got)
	}
	if e, err := c.Pick("home"); err != nil || e.Tag != "home" {
		t.Fatalf("Pick(home) = %+v, %v", e, err)
	}
	if _, err := c.Pick("nope"); err == nil || !strings.Contains(err.Error(), "dev") {
		t.Fatalf("Pick(nope) err = %v", err)
	}
}

func TestLoadClientErrors(t *testing.T) {
	cases := map[string]string{
		"no servers":  `{"servers":[]}`,
		"missing tag": `{"servers":[{"address":"tcp://1.1.1.1:1","psk":"x"}]}`,
		"dup tag":     `{"servers":[{"tag":"a","address":"tcp://1.1.1.1:1","psk":"x"},{"tag":"a","address":"tcp://1.1.1.1:2","psk":"x"}]}`,
		"missing psk": `{"servers":[{"tag":"a","address":"tcp://1.1.1.1:1"}]}`,
		"chunk high":  `{"servers":[{"tag":"a","address":"tcp://1.1.1.1:1","psk":"x"}],"settings":{"chunk_size":70000}}`,
		"chunk low":   `{"servers":[{"tag":"a","address":"tcp://1.1.1.1:1","psk":"x"}],"settings":{"chunk_size":16}}`,
		"chunk units": `{"servers":[{"tag":"a","address":"tcp://1.1.1.1:1","psk":"x"}],"settings":{"chunk_size":"64KB"}}`,
		"bad output":  `{"servers":[{"tag":"a","address":"tcp://1.1.1.1:1","psk":"x"}],"settings":{"output":"yaml"}}`,
	}
	for name, body := range cases {
		if _, err := LoadClient(writeConfig(t, body)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestBOMTolerated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	body := append([]byte("\xef\xbb\xbf"), []byte(`{"listen":"tcp://127.0.0.1:1","psk":"x"}`)...)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadServer(path); err != nil {
		t.Fatalf("BOM config rejected: %v", err)
	}
}

func quote(s string) string {
	return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"`
}
