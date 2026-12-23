package probes

import (
	"path/filepath"
	"strings"

	"github.com/nlm/aicapture/internal/config"
)

type Target struct {
	Name     string
	Module   string
	ELFPath  string
	Optional bool
}

func Targets(cfg config.Config, gotls []string) []Target {
	var out []Target
	if cfg.Probes.TLS {
		out = append(out, Target{Name: "tls", Module: "tls", Optional: false})
	}
	seen := make(map[string]bool)
	for _, p := range gotls {
		if strings.TrimSpace(p) == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		abs = filepath.Clean(abs)
		if seen[abs] {
			continue
		}
		seen[abs] = true
		out = append(out, Target{Name: "gotls:" + abs, Module: "gotls", ELFPath: abs, Optional: true})
	}
	if cfg.Probes.GnuTLS {
		out = append(out, Target{Name: "gnutls", Module: "gnutls", Optional: true})
	}
	return out
}

func BuildArgs(t Target, cfg config.Config) []string {
	args := []string{t.Module}
	if t.ELFPath != "" {
		args = append(args, "--elfpath", t.ELFPath)
	}
	args = append(args, "--model", "text", "--text-source", "pcapng", "--text-raw")
	if cfg.Interface != "" {
		args = append(args, "-i", cfg.Interface)
	}
	if cfg.Filter != "" {
		args = append(args, cfg.Filter)
	}
	return args
}
