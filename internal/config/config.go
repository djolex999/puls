// Package config parses and validates the probe sites.yaml configuration.
//
// Load is the only exported function. Validation failures wrap ErrInvalid so
// callers can tell a bad config file apart from an I/O failure.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// ErrInvalid is the sentinel error wrapped by every validation failure.
//
// WHY: a sentinel lets callers use errors.Is(err, ErrInvalid) instead of
// matching error strings, so the messages stay free to change.
var ErrInvalid = errors.New("invalid config")

const (
	defaultTimeout      = 5 * time.Second
	defaultExpectStatus = 200
)

// Config is the parsed and validated contents of a sites.yaml file.
type Config struct {
	// Timeout is the maximum duration of a single site check.
	Timeout time.Duration

	// Sites lists the sites to check, in file order.
	Sites []Site
}

// Site describes one site that probe checks.
type Site struct {
	// Name is a short label used in output.
	Name string

	// URL is the absolute http or https address to check.
	URL string

	// ExpectStatus is the HTTP status treated as healthy.
	ExpectStatus int
}

// rawConfig mirrors the YAML file. It exists because time.Duration cannot be
// decoded from strings like "5s" and ExpectStatus must distinguish absent from 0.
type rawConfig struct {
	Timeout string    `yaml:"timeout"`
	Sites   []rawSite `yaml:"sites"`
}

type rawSite struct {
	Name         string `yaml:"name"`
	URL          string `yaml:"url"`
	ExpectStatus *int   `yaml:"expect_status"`
}

// Load reads path, decodes it as YAML, validates it and returns a Config.
//
// Validation failures wrap ErrInvalid; a file that cannot be read is reported
// as a plain I/O error so the two cases stay distinguishable.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		// WHY: an unreadable file is an I/O failure, not an invalid config, so
		// it deliberately does not wrap ErrInvalid.
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}

	var raw rawConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	// WHY KnownFields: a misspelled key such as expect_stauts would otherwise
	// be ignored and silently fall back to its default.
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		// WHY: an empty file decodes to io.EOF, which means the same thing as a
		// file with no sites, so it gets the same invalid-config error.
		if errors.Is(err, io.EOF) {
			return nil, invalidf("no sites configured")
		}
		// WHY: two %w verbs keep both errors.Is(err, ErrInvalid) and the
		// underlying YAML error reachable via errors.As.
		return nil, fmt.Errorf("%w: parse %s: %w", ErrInvalid, path, err)
	}

	return raw.build()
}

// build validates the decoded YAML and converts it into the public Config.
func (r rawConfig) build() (*Config, error) {
	timeout := defaultTimeout
	if r.Timeout != "" {
		// WHY: time.Duration is an integer, so YAML would reject "5s" if the
		// field were typed as a duration; decode the string and parse it here.
		d, err := time.ParseDuration(r.Timeout)
		if err != nil {
			return nil, invalidf("timeout %q is not a valid duration like \"5s\"", r.Timeout)
		}
		if d <= 0 {
			return nil, invalidf("timeout must be positive, got %v", d)
		}
		timeout = d
	}

	if len(r.Sites) == 0 {
		return nil, invalidf("no sites configured")
	}

	sites := make([]Site, 0, len(r.Sites))
	for i, rs := range r.Sites {
		site, err := rs.build(i)
		if err != nil {
			return nil, err
		}
		sites = append(sites, site)
	}

	return &Config{Timeout: timeout, Sites: sites}, nil
}

// build validates one site. index is used in messages when the name is missing.
func (s rawSite) build(index int) (Site, error) {
	if s.Name == "" {
		return Site{}, invalidf("site %d: name is required", index)
	}
	if s.URL == "" {
		return Site{}, invalidf("site %d (%q): url is required", index, s.Name)
	}

	u, err := url.Parse(s.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Site{}, invalidf("site %d (%q): url %q must be an absolute http or https URL", index, s.Name, s.URL)
	}

	// WHY: a *int lets the default apply only when the key is absent, not when
	// the user explicitly wrote 0.
	status := defaultExpectStatus
	if s.ExpectStatus != nil {
		status = *s.ExpectStatus
		// WHY: HTTP status codes are three digits; a value outside 100-599 can
		// never match a real response.
		if status < 100 || status > 599 {
			return Site{}, invalidf("site %d (%q): expect_status %d must be between 100 and 599", index, s.Name, status)
		}
	}

	return Site{Name: s.Name, URL: s.URL, ExpectStatus: status}, nil
}

// invalidf builds a validation error that wraps ErrInvalid.
func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}
