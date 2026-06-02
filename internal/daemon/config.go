package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"sync-drive/internal/atomicfile"
	"sync-drive/internal/client"
)

type Config struct {
	ServerURL string         `json:"server_url"`
	Token     string         `json:"token"`
	Interval  string         `json:"interval"`
	Debounce  string         `json:"debounce"`
	Folders   []FolderConfig `json:"folders"`
}

type FolderConfig struct {
	Name       string            `json:"name"`
	LocalPath  string            `json:"local_path"`
	RemotePath string            `json:"remote_path"`
	Mode       client.FolderMode `json:"mode"`
	Enabled    bool              `json:"enabled"`
}

func DefaultConfig() Config {
	return Config{
		ServerURL: "http://localhost:8080",
		Interval:  "30s",
		Debounce:  "800ms",
		Folders:   []FolderConfig{},
	}
}

func DefaultConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "syncdrive", "config.json"), nil
}

func LoadConfig(path string) (Config, error) {
	if path == "" {
		var err error
		path, err = DefaultConfigPath()
		if err != nil {
			return Config{}, err
		}
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		cfg := DefaultConfig()
		return cfg, SaveConfig(path, cfg)
	}
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return Config{}, err
	}
	return normalize(cfg), nil
}

func SaveConfig(path string, cfg Config) error {
	if path == "" {
		var err error
		path, err = DefaultConfigPath()
		if err != nil {
			return err
		}
	}
	cfg = normalize(cfg)
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, bytes.NewReader(b), 0o600)
}

func (c Config) IntervalDuration() time.Duration {
	d, err := time.ParseDuration(c.Interval)
	if err != nil || d <= 0 {
		return 30 * time.Second
	}
	return d
}

func (c Config) DebounceDuration() time.Duration {
	d, err := time.ParseDuration(c.Debounce)
	if err != nil || d <= 0 {
		return 800 * time.Millisecond
	}
	return d
}

func normalize(cfg Config) Config {
	def := DefaultConfig()
	if cfg.ServerURL == "" {
		cfg.ServerURL = def.ServerURL
	}
	if cfg.Interval == "" {
		cfg.Interval = def.Interval
	}
	if cfg.Debounce == "" {
		cfg.Debounce = def.Debounce
	}
	for i := range cfg.Folders {
		if cfg.Folders[i].Mode == "" {
			cfg.Folders[i].Mode = client.ModeTwoWay
		}
	}
	return cfg
}
