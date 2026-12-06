package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// writeConfig writes body to a fresh sites.yaml inside t.TempDir and returns
// its path, so every test case owns its file and nothing is left behind.
func writeConfig(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "sites.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

// wantConfig builds the expected Config for a success case.
func wantConfig(timeout time.Duration, sites ...Site) *Config {
	return &Config{Timeout: timeout, Sites: sites}
}

func TestLoad(t *testing.T) {
	// Field names are all four characters so gofmt never needs to pad the
	// key: value pairs; fail is the sentinel the error must wrap and part is a
	// substring its message must contain.
	tests := []struct {
		name string
		yaml string
		want *Config
		fail error
		part string
	}{
		{
			name: "valid file",
			yaml: `timeout: 2s
sites:
  - name: pripremi
    url: https://pripremi.rs
  - name: vir
    url: https://virwiki.dev
    expect_status: 201
`,
			want: wantConfig(
				2*time.Second,
				Site{Name: "pripremi", URL: "https://pripremi.rs", ExpectStatus: 200},
				Site{Name: "vir", URL: "https://virwiki.dev", ExpectStatus: 201},
			),
		},
		{
			name: "defaults when timeout and expect_status are absent",
			yaml: `sites:
  - name: example
    url: https://example.com
`,
			want: wantConfig(
				5*time.Second,
				Site{Name: "example", URL: "https://example.com", ExpectStatus: 200},
			),
		},
		{
			name: "missing url",
			yaml: `sites:
  - name: no-url
`,
			fail: ErrInvalid,
			part: `site 0 ("no-url")`,
		},
		{
			name: "missing name",
			yaml: `sites:
  - url: https://example.com
`,
			fail: ErrInvalid,
			part: "site 0",
		},
		{
			name: "bad timeout",
			yaml: `timeout: soon
sites:
  - name: example
    url: https://example.com
`,
			fail: ErrInvalid,
			part: "timeout",
		},
		{
			name: "non-positive timeout",
			yaml: `timeout: 0s
sites:
  - name: example
    url: https://example.com
`,
			fail: ErrInvalid,
			part: "positive",
		},
		{
			name: "empty sites",
			yaml: `timeout: 5s
sites: []
`,
			fail: ErrInvalid,
			part: "no sites",
		},
		{
			name: "sites key absent",
			yaml: `timeout: 5s
`,
			fail: ErrInvalid,
			part: "no sites",
		},
		{
			name: "empty file",
			yaml: ``,
			fail: ErrInvalid,
			part: "no sites",
		},
		{
			name: "unknown site key",
			yaml: `sites:
  - name: example
    url: https://example.com
    expect_stauts: 200
`,
			fail: ErrInvalid,
			part: "expect_stauts",
		},
		{
			name: "unknown top-level key",
			yaml: `timout: 5s
sites:
  - name: example
    url: https://example.com
`,
			fail: ErrInvalid,
			part: "timout",
		},
		{
			name: "url is not http or https",
			yaml: `sites:
  - name: ftp-site
    url: ftp://example.com
`,
			fail: ErrInvalid,
			part: "http or https",
		},
		{
			name: "expect_status below 100",
			yaml: `sites:
  - name: zero
    url: https://example.com
    expect_status: 0
`,
			fail: ErrInvalid,
			part: "expect_status",
		},
		{
			name: "expect_status 99",
			yaml: `sites:
  - name: ninety-nine
    url: https://example.com
    expect_status: 99
`,
			fail: ErrInvalid,
			part: "expect_status",
		},
		{
			name: "expect_status above 599",
			yaml: `sites:
  - name: six-hundred
    url: https://example.com
    expect_status: 600
`,
			fail: ErrInvalid,
			part: "expect_status",
		},
		{
			name: "malformed yaml",
			yaml: `sites: [`,
			fail: ErrInvalid,
			part: "parse",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, tt.yaml)

			got, err := Load(path)

			if tt.fail != nil {
				if err == nil {
					t.Fatalf("Load() = %+v, want an error wrapping %v", got, tt.fail)
				}
				if !errors.Is(err, tt.fail) {
					t.Fatalf("Load() error = %v, want errors.Is(err, %v)", err, tt.fail)
				}
				if tt.part != "" && !strings.Contains(err.Error(), tt.part) {
					t.Fatalf("Load() error = %q, want it to contain %q", err, tt.part)
				}
				return
			}

			if err != nil {
				t.Fatalf("Load() unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Load() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestLoad_MissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist.yaml")

	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() = nil error, want an error for a missing file")
	}
	if errors.Is(err, ErrInvalid) {
		t.Fatalf("Load() error = %v, want an I/O error that is not ErrInvalid", err)
	}
}
