package profiles

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/destinations"
)

// Resolved is an enabled profile with its name.
type Resolved struct {
	Name    string
	Profile config.Profile
}

// Set is the set of profiles enabled for a run, with resolved Go TLS
// binaries and effective endpoint/provider configuration.
type Set struct {
	resolved         map[string]Resolved
	names            []string
	gotls            []string
	endpointPatterns []string
	providers        map[string]string
	destinations     *destinations.Labeler
}

// DestinationLabel tells what kind of service a host is.
func (s *Set) DestinationLabel(host string) string { return s.destinations.Label(host) }

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return append([]string(nil), in...)
}

func cloneProfile(p config.Profile) config.Profile {
	out := p
	if p.Enabled != nil {
		enabled := *p.Enabled
		out.Enabled = &enabled
	}
	out.Executables = cloneStrings(p.Executables)
	out.GoTLS = cloneStrings(p.GoTLS)
	out.Endpoints = cloneStrings(p.Endpoints)
	if len(p.Providers) > 0 {
		out.Providers = make(map[string]string, len(p.Providers))
		for k, v := range p.Providers {
			out.Providers[k] = v
		}
	}
	return out
}

func cloneMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Resolve returns the profiles enabled for a run. When selected is non-empty,
// only the selected profiles are enabled (even if disabled in config); an
// unknown selected name returns an error. Otherwise profiles enabled by
// config are used.
func Resolve(cfg config.Config, selected []string, lookup func(string) (string, error)) (*Set, error) {
	if lookup == nil {
		lookup = DefaultLookup
	}
	selectedSet := make(map[string]bool, len(selected))
	for _, name := range selected {
		if _, ok := cfg.Profiles[name]; !ok {
			return nil, fmt.Errorf("unknown profile %q", name)
		}
		selectedSet[name] = true
	}

	allNames := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		allNames = append(allNames, name)
	}
	sort.Strings(allNames)

	s := &Set{
		destinations:     destinations.New(cfg.Destinations),
		resolved:         make(map[string]Resolved),
		endpointPatterns: cloneStrings(cfg.EndpointPatterns),
		providers:        cloneMap(cfg.Providers),
	}
	gotlsSet := make(map[string]bool)
	addGoTLS := func(path string) {
		if path == "" {
			return
		}
		clean := cleanAbsPath(path)
		if gotlsSet[clean] {
			return
		}
		gotlsSet[clean] = true
		s.gotls = append(s.gotls, clean)
	}

	for _, name := range allNames {
		p := cloneProfile(cfg.Profiles[name])
		enabled := p.IsEnabled()
		if len(selectedSet) > 0 {
			enabled = selectedSet[name]
		}
		if !enabled {
			continue
		}

		if len(p.GoTLS) > 0 {
			for _, entry := range p.GoTLS {
				for _, path := range resolveGoTLSEntry(entry, lookup) {
					addGoTLS(path)
				}
			}
		} else {
			for _, entry := range p.Executables {
				for _, path := range resolveExecutableCandidates(entry, lookup) {
					if _, err := buildinfo.ReadFile(path); err == nil {
						addGoTLS(path)
					}
				}
			}
		}

		s.resolved[name] = Resolved{Name: name, Profile: p}
		s.names = append(s.names, name)
	}
	sort.Strings(s.names)
	sort.Strings(s.gotls)
	return s, nil
}

func hasGlobMeta(pattern string) bool {
	return strings.ContainsAny(pattern, "*?[")
}

func cleanAbsPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(path)
}

func resolveGoTLSEntry(entry string, lookup func(string) (string, error)) []string {
	if entry == "" {
		return nil
	}
	if hasGlobMeta(entry) {
		matches, err := filepath.Glob(entry)
		if err != nil || len(matches) == 0 {
			return nil
		}
		out := make([]string, 0, len(matches))
		for _, match := range matches {
			if info, err := os.Stat(match); err == nil && !info.IsDir() {
				out = append(out, match)
			}
		}
		return out
	}
	path, err := lookup(entry)
	if err != nil || path == "" {
		return nil
	}
	return []string{path}
}

func resolveExecutableCandidates(entry string, lookup func(string) (string, error)) []string {
	if entry == "" {
		return nil
	}
	if hasGlobMeta(entry) {
		matches, err := filepath.Glob(entry)
		if err != nil {
			return nil
		}
		out := make([]string, 0, len(matches))
		for _, match := range matches {
			if info, err := os.Stat(match); err == nil && !info.IsDir() {
				out = append(out, match)
			}
		}
		return out
	}
	path, err := lookup(entry)
	if err != nil || path == "" {
		return nil
	}
	return []string{path}
}

// Names returns the enabled profile names in ascending order.
func (s *Set) Names() []string {
	if s == nil {
		return nil
	}
	return cloneStrings(s.names)
}

// Get returns the enabled resolved profile with the given name.
func (s *Set) Get(name string) (Resolved, bool) {
	if s == nil {
		return Resolved{}, false
	}
	r, ok := s.resolved[name]
	return r, ok
}

// GoTLSBinaries returns the deduplicated absolute Go TLS binary paths in
// ascending order.
func (s *Set) GoTLSBinaries() []string {
	if s == nil {
		return nil
	}
	return cloneStrings(s.gotls)
}

// EffectiveEndpoints returns the profile's endpoint patterns when set,
// otherwise the global patterns. An empty name returns the global patterns.
func (s *Set) EffectiveEndpoints(name string) []string {
	if s == nil {
		return nil
	}
	if name != "" {
		if r, ok := s.resolved[name]; ok && len(r.Profile.Endpoints) > 0 {
			return cloneStrings(r.Profile.Endpoints)
		}
	}
	return cloneStrings(s.endpointPatterns)
}

// EffectiveProviders returns a copy of the global provider labels with the
// profile's overrides applied. An empty name returns the global labels.
func (s *Set) EffectiveProviders(name string) map[string]string {
	if s == nil {
		return map[string]string{}
	}
	out := cloneMap(s.providers)
	if name != "" {
		if r, ok := s.resolved[name]; ok {
			for k, v := range r.Profile.Providers {
				out[k] = v
			}
		}
	}
	return out
}

// DefaultLookup resolves names on PATH and returns existing paths as-is.
func DefaultLookup(name string) (string, error) {
	if info, err := os.Stat(name); err == nil && !info.IsDir() {
		return name, nil
	}
	return exec.LookPath(name)
}
