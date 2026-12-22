// Package destinations tells what kind of service a host is.
package destinations

import (
	"maps"
	"net"
	"strings"
)

const (
	Inference   = "inference"
	Telemetry   = "telemetry"
	CodeHosting = "code_hosting"
	Packages    = "packages"
	Other       = "other"
)

// builtin entries stand for the host and everything below it.
var builtin = map[string]string{
	"ab.chatgpt.com":        Telemetry,
	"amplitude.com":         Telemetry,
	"datadoghq.com":         Telemetry,
	"datadoghq.eu":          Telemetry,
	"google-analytics.com":  Telemetry,
	"growthbook.io":         Telemetry,
	"honeycomb.io":          Telemetry,
	"launchdarkly.com":      Telemetry,
	"mixpanel.com":          Telemetry,
	"nr-data.net":           Telemetry,
	"play.googleapis.com":   Telemetry,
	"posthog.com":           Telemetry,
	"segment.com":           Telemetry,
	"segment.io":            Telemetry,
	"sentry.io":             Telemetry,
	"statsig.anthropic.com": Telemetry,
	"statsig.com":           Telemetry,
	"statsigapi.net":        Telemetry,

	"bitbucket.org":         CodeHosting,
	"codeberg.org":          CodeHosting,
	"dev.azure.com":         CodeHosting,
	"github.com":            CodeHosting,
	"githubusercontent.com": CodeHosting,
	"gitlab.com":            CodeHosting,
	"sr.ht":                 CodeHosting,

	"alpinelinux.org":       Packages,
	"anaconda.org":          Packages,
	"brew.sh":               Packages,
	"crates.io":             Packages,
	"debian.org":            Packages,
	"docker.com":            Packages,
	"docker.io":             Packages,
	"ghcr.io":               Packages,
	"jsr.io":                Packages,
	"npmjs.com":             Packages,
	"npmjs.org":             Packages,
	"nuget.org":             Packages,
	"packagist.org":         Packages,
	"plugins.gradle.org":    Packages,
	"proxy.golang.org":      Packages,
	"pypi.org":              Packages,
	"pythonhosted.org":      Packages,
	"repo.maven.apache.org": Packages,
	"repo1.maven.org":       Packages,
	"rubygems.org":          Packages,
	"static.rust-lang.org":  Packages,
	"sum.golang.org":        Packages,
	"ubuntu.com":            Packages,
	"yarnpkg.com":           Packages,
}

// Labeler labels hosts with the built-in list and the user's own entries.
type Labeler struct {
	labels map[string]string
}

// New returns a labeler. Custom entries map a host, which includes the hosts
// below it, to any label.
func New(custom map[string]string) *Labeler {
	labels := maps.Clone(builtin)
	for host, label := range custom {
		labels[normalize(host)] = strings.TrimSpace(label)
	}
	return &Labeler{labels: labels}
}

func normalize(host string) string {
	host = strings.TrimSpace(host)
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// Label returns the label of the most specific entry for host.
func (l *Labeler) Label(host string) string {
	for name := normalize(host); name != ""; {
		if label := l.labels[name]; label != "" {
			return label
		}
		_, name, _ = strings.Cut(name, ".")
	}
	return Other
}
