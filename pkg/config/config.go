package config

import (
	"log/slog"
	"os"

	"gopkg.in/yaml.v3"
)

type Container struct {
	Name       string            `yaml:"container"`
	PluginName string            `yaml:"plugin"`
	Options    map[string]string `yaml:"options"`
	Pin        string            `yaml:"pin"`
}

type Output struct {
	PluginName string            `yaml:"plugin"`
	Options    map[string]string `yaml:"options"`
}

type Config struct {
	Containers map[string]Container `yaml:"containers"`
	Output     Output               `yaml:"output"`
}

// LoadConfigOrDie reads and parses the YAML config file, exiting on error.
func LoadConfigOrDie(path string) Config {
	var c Config
	buf, err := os.ReadFile(path)
	if err == nil {
		err = yaml.Unmarshal(buf, &c)
	}
	if err != nil {
		slog.Error("failed to load config", "path", path, "err", err)
		os.Exit(1)
	}
	return c
}
