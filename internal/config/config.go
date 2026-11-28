// Package config loads and validates the server and client JSON configs.
//
// Configuration comes only from the file named with -c; no environment
// variables are consulted and no other flags carry configuration.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"remoterun/internal/wire"
)

// Defaults for server settings.
const (
	DefaultTimeout        = 60
	DefaultMaxTimeout     = 3600
	DefaultMaxOutputBytes = 2 << 20 // 2 MiB
	DefaultMaxTransfer    = 1 << 30 // 1 GiB
	DefaultMaxConnections = 16
)

// Defaults for client settings.
const (
	DefaultClientTimeout = 120
	DefaultChunkSize     = 61440
	MinChunkSize         = 1024
	MaxChunkSize         = wire.MaxChunk
)

// Server is the validated configuration of a server instance.
type Server struct {
	Listen   string
	PSK      string
	Debug    bool
	Settings ServerSettings

	// Host and Port are derived from Listen.
	Host string
	Port int
}

// ServerSettings tunes execution and transfers on the server.
type ServerSettings struct {
	DefaultTimeout   int      `json:"default_timeout"`
	MaxTimeout       int      `json:"max_timeout"`
	MaxOutputBytes   int      `json:"max_output_bytes"`
	MaxTransferBytes int64    `json:"max_transfer_bytes"`
	MaxConnections   int      `json:"max_connections"`
	Root             string   `json:"root"`
	Shell            string   `json:"shell"`
	ForwardAllow     []string `json:"forward_allow"`
}

// ServerEntry is one target from the client config.
type ServerEntry struct {
	Tag     string
	Address string
	PSK     string

	// Host and Port are derived from Address.
	Host string
	Port int
}

// Endpoint returns the dialable host:port.
func (e ServerEntry) Endpoint() string {
	return net.JoinHostPort(e.Host, strconv.Itoa(e.Port))
}

// Client is the validated configuration of a client instance.
type Client struct {
	Servers  []ServerEntry
	Debug    bool
	Settings ClientSettings
}

// ClientSettings tunes the CLI side.
type ClientSettings struct {
	TimeoutSeconds int    `json:"timeout_seconds"`
	ChunkSize      int    `json:"chunk_size"`
	Output         string `json:"output"`
}

// Pick returns the server entry with the given tag.
func (c *Client) Pick(tag string) (ServerEntry, error) {
	for _, s := range c.Servers {
		if s.Tag == tag {
			return s, nil
		}
	}
	tags := make([]string, 0, len(c.Servers))
	for _, s := range c.Servers {
		tags = append(tags, s.Tag)
	}
	return ServerEntry{}, fmt.Errorf("unknown tag %q (available: %s)", tag, strings.Join(tags, ", "))
}

type rawServer struct {
	Listen   string          `json:"listen"`
	PSK      string          `json:"psk"`
	Debug    bool            `json:"debug"`
	Settings *ServerSettings `json:"settings"`
}

type rawClient struct {
	Servers  []rawEntry      `json:"servers"`
	Debug    bool            `json:"debug"`
	Settings *ClientSettings `json:"settings"`
}

type rawEntry struct {
	Tag     string `json:"tag"`
	Address string `json:"address"`
	PSK     string `json:"psk"`
}

// LoadServer reads and validates a server configuration file.
func LoadServer(path string) (*Server, error) {
	var raw rawServer
	if err := readJSON(path, &raw); err != nil {
		return nil, fmt.Errorf("server config: %w", err)
	}
	if raw.Listen == "" {
		return nil, errors.New("server config: 'listen' is required")
	}
	if raw.PSK == "" {
		return nil, errors.New("server config: 'psk' is required")
	}
	host, port, err := parseTCPURL(raw.Listen, true)
	if err != nil {
		return nil, fmt.Errorf("server config: %w", err)
	}

	s := Server{
		Listen: raw.Listen,
		PSK:    raw.PSK,
		Debug:  raw.Debug,
		Host:   host,
		Port:   port,
		Settings: ServerSettings{
			DefaultTimeout:   DefaultTimeout,
			MaxTimeout:       DefaultMaxTimeout,
			MaxOutputBytes:   DefaultMaxOutputBytes,
			MaxTransferBytes: DefaultMaxTransfer,
			MaxConnections:   DefaultMaxConnections,
			Shell:            "auto",
		},
	}
	if raw.Settings != nil {
		in := *raw.Settings
		if in.DefaultTimeout != 0 {
			s.Settings.DefaultTimeout = in.DefaultTimeout
		}
		if in.MaxTimeout != 0 {
			s.Settings.MaxTimeout = in.MaxTimeout
		}
		if in.MaxOutputBytes != 0 {
			s.Settings.MaxOutputBytes = in.MaxOutputBytes
		}
		if in.MaxTransferBytes != 0 {
			s.Settings.MaxTransferBytes = in.MaxTransferBytes
		}
		if in.MaxConnections != 0 {
			s.Settings.MaxConnections = in.MaxConnections
		}
		if in.Root != "" {
			s.Settings.Root = in.Root
		}
		if in.Shell != "" {
			s.Settings.Shell = in.Shell
		}
		s.Settings.ForwardAllow = in.ForwardAllow
	}
	if err := validateServer(&s); err != nil {
		return nil, err
	}
	return &s, nil
}

func validateServer(s *Server) error {
	set := &s.Settings
	if set.DefaultTimeout < 1 {
		return errors.New("server config: settings.default_timeout must be >= 1")
	}
	if set.MaxTimeout < set.DefaultTimeout {
		return errors.New("server config: settings.max_timeout must be >= default_timeout")
	}
	if set.MaxOutputBytes < 1024 {
		return errors.New("server config: settings.max_output_bytes must be >= 1024")
	}
	if set.MaxTransferBytes < 1 {
		return errors.New("server config: settings.max_transfer_bytes must be >= 1")
	}
	if set.MaxConnections < 1 || set.MaxConnections > 1024 {
		return errors.New("server config: settings.max_connections must be in 1..1024")
	}
	switch set.Shell {
	case "auto", "pwsh", "powershell", "cmd", "bash", "sh":
	default:
		if !filepath.IsAbs(set.Shell) {
			return fmt.Errorf("server config: unsupported settings.shell %q", set.Shell)
		}
	}
	if set.Root != "" {
		abs, err := filepath.Abs(set.Root)
		if err != nil {
			return fmt.Errorf("server config: settings.root: %w", err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return fmt.Errorf("server config: settings.root: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("server config: settings.root %q is not a directory", abs)
		}
		set.Root = abs
	}
	for _, rule := range set.ForwardAllow {
		if strings.TrimSpace(rule) == "" {
			return errors.New("server config: settings.forward_allow contains an empty rule")
		}
	}
	return nil
}

// LoadClient reads and validates a client configuration file.
func LoadClient(path string) (*Client, error) {
	var raw rawClient
	if err := readJSON(path, &raw); err != nil {
		return nil, fmt.Errorf("client config: %w", err)
	}
	if len(raw.Servers) == 0 {
		return nil, errors.New("client config: 'servers' must contain at least one entry")
	}
	c := &Client{
		Debug: raw.Debug,
		Settings: ClientSettings{
			TimeoutSeconds: DefaultClientTimeout,
			ChunkSize:      DefaultChunkSize,
			Output:         "text",
		},
	}
	if raw.Settings != nil {
		in := *raw.Settings
		if in.TimeoutSeconds != 0 {
			c.Settings.TimeoutSeconds = in.TimeoutSeconds
		}
		if in.ChunkSize != 0 {
			c.Settings.ChunkSize = in.ChunkSize
		}
		if in.Output != "" {
			c.Settings.Output = in.Output
		}
	}
	seen := make(map[string]bool, len(raw.Servers))
	for i, e := range raw.Servers {
		if strings.TrimSpace(e.Tag) == "" {
			return nil, fmt.Errorf("client config: servers[%d]: 'tag' is required", i)
		}
		if seen[e.Tag] {
			return nil, fmt.Errorf("client config: duplicate tag %q", e.Tag)
		}
		seen[e.Tag] = true
		if e.Address == "" {
			return nil, fmt.Errorf("client config: servers[%d] (%s): 'address' is required", i, e.Tag)
		}
		if e.PSK == "" {
			return nil, fmt.Errorf("client config: servers[%d] (%s): 'psk' is required", i, e.Tag)
		}
		host, port, err := parseTCPURL(e.Address, false)
		if err != nil {
			return nil, fmt.Errorf("client config: servers[%d] (%s): %w", i, e.Tag, err)
		}
		c.Servers = append(c.Servers, ServerEntry{
			Tag:     e.Tag,
			Address: e.Address,
			PSK:     e.PSK,
			Host:    host,
			Port:    port,
		})
	}
	if c.Settings.TimeoutSeconds < 1 {
		return nil, errors.New("client config: settings.timeout_seconds must be >= 1")
	}
	if c.Settings.ChunkSize < MinChunkSize || c.Settings.ChunkSize > MaxChunkSize {
		return nil, fmt.Errorf("client config: settings.chunk_size must be in %d..%d", MinChunkSize, MaxChunkSize)
	}
	switch c.Settings.Output {
	case "text", "json":
	default:
		return nil, fmt.Errorf("client config: settings.output must be \"text\" or \"json\", got %q", c.Settings.Output)
	}
	return c, nil
}

func readJSON(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Tolerate a UTF-8 BOM, as the reference implementation does.
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func parseTCPURL(raw string, allowZero bool) (string, int, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", 0, fmt.Errorf("invalid address %q: %w", raw, err)
	}
	if u.Scheme != "tcp" {
		return "", 0, fmt.Errorf("invalid address %q: scheme must be \"tcp\"", raw)
	}
	host := u.Hostname()
	if host == "" {
		return "", 0, fmt.Errorf("invalid address %q: host is required", raw)
	}
	portStr := u.Port()
	if portStr == "" {
		return "", 0, fmt.Errorf("invalid address %q: port is required", raw)
	}
	port, err := strconv.Atoi(portStr)
	minPort := 1
	if allowZero {
		minPort = 0
	}
	if err != nil || port < minPort || port > 65535 {
		return "", 0, fmt.Errorf("invalid address %q: port must be %d..65535", raw, minPort)
	}
	return host, port, nil
}
