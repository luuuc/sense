// Package config loads Sense's project-level configuration from
// .sense/config.yml. Missing file is fine — defaults apply.
package config

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const DefaultMaxFileSizeKB = 512

type Config struct {
	Ignore     []string         `yaml:"ignore"`
	Scan       ScanConfig       `yaml:"scan"`
	Embeddings EmbeddingsConfig `yaml:"embeddings"`
}

type ScanConfig struct {
	MaxFileSizeKB int `yaml:"max_file_size_kb"`
}

type EmbeddingsConfig struct {
	Enabled *bool `yaml:"enabled"`
}

// EmbeddingsEnabled returns whether embedding generation is active.
// Default is true; set embeddings.enabled: false in config.yml or
// SENSE_EMBEDDINGS=false to disable.
func (c *Config) EmbeddingsEnabled() bool {
	if c.Embeddings.Enabled != nil {
		return *c.Embeddings.Enabled
	}
	return true
}

// IsEmbeddingsEnabled checks the SENSE_EMBEDDINGS env var first, then
// falls back to the config file. Used by packages that can't import cli.
// A non-empty env var wins (anything but "false"/"0" is true). A missing or
// unparseable config defaults to enabled, so a typo in config.yml never
// silently turns embeddings off.
func IsEmbeddingsEnabled(root string) bool {
	if env := os.Getenv("SENSE_EMBEDDINGS"); env != "" {
		return !strings.EqualFold(env, "false") && env != "0"
	}
	cfg, err := Load(root)
	return err != nil || cfg.EmbeddingsEnabled()
}

// Load reads .sense/config.yml under root. A missing file returns
// defaults. An unparseable file returns an error. Unknown keys are ignored, as
// are watch and scan.watch_debounce_ms, which older versions read.
func Load(root string) (*Config, error) {
	c := &Config{
		Scan: ScanConfig{MaxFileSizeKB: DefaultMaxFileSizeKB},
	}

	path := filepath.Join(root, ".sense", "config.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return c, nil
		}
		return nil, err
	}

	if err := yaml.Unmarshal(data, c); err != nil {
		return nil, err
	}

	if c.Scan.MaxFileSizeKB <= 0 {
		c.Scan.MaxFileSizeKB = DefaultMaxFileSizeKB
	}

	return c, nil
}
