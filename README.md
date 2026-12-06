# probe

A small Go CLI that checks whether my production sites are up and healthy. It
runs every check concurrently and reports, per site:

- HTTP status code
- time to the first response byte
- DNS lookup time
- days left on the TLS certificate
- an overall status: `ok`, `slow` (first byte over 2s) or `fail` (error, wrong
  status, or a TLS certificate that expires in under 14 days)

A network error or a 5xx response gets one retry after 500ms; a 4xx does not.

## Install

```sh
go install github.com/djolex999/probe/cmd/probe@latest
```

## Usage

```sh
probe check sites.yaml
probe check sites.yaml --json
```

`--json` may come before or after the file name.

`sites.yaml` lists the sites and an optional timeout (default `5s`). See
[`sites.example.yaml`](sites.example.yaml):

```yaml
timeout: 5s
sites:
  - name: pripremi
    url: https://pripremi.rs
  - name: site
    url: https://djmarkovic.com
    expect_status: 200
  - name: vir
    url: https://virwiki.dev
```

`expect_status` defaults to `200`.

Redirects are followed automatically, so the status code, latency, DNS time and
TLS details describe the final hop after every redirect. This means
`expect_status: 301` can never match: a redirecting site is judged by where it
lands.

### Table output

The table is aligned with `text/tabwriter`. The `ATTEMPTS` column appears only
when a site was retried, and `ERR` only when at least one site failed.

Illustrative output — your values will differ:

```text
NAME      STATUS  CODE  LATENCY  DNS   TLS DAYS  ATTEMPTS  ERR
pripremi  ok      200   184ms    12ms  71        1         -
site      slow    200   2413ms   8ms   45        1         -
vir       fail    -     0ms      0ms   -         2         Get "https://virwiki.dev": context deadline exceeded
```

A site that times out takes about twice the configured timeout plus the 500ms
retry delay, because the timed-out request is retried once.

### JSON output

One JSON array with stable snake_case keys. Durations are integer
**milliseconds**.

Illustrative output — your values will differ:

```json
[
  {
    "name": "pripremi",
    "url": "https://pripremi.rs",
    "status": "ok",
    "status_code": 200,
    "latency_ms": 184,
    "dns_ms": 12,
    "tls_days_left": 71,
    "attempts": 1
  },
  {
    "name": "vir",
    "url": "https://virwiki.dev",
    "status": "fail",
    "status_code": 0,
    "latency_ms": 0,
    "dns_ms": 0,
    "tls_days_left": -1,
    "err": "Get \"https://virwiki.dev\": context deadline exceeded",
    "attempts": 2
  }
]
```

`tls_days_left` is `-1` for plain HTTP, and `err` is omitted when a site is
healthy.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Every site is `ok` or `slow` |
| `1` | At least one site is `fail` |
| `2` | Invalid config, unreadable file, or bad command-line usage |

## Project structure

```text
probe/
  cmd/probe/          command line: flags, signal handling, exit code
  internal/config/    parse and validate sites.yaml
  internal/check/     HTTP request, timings, TLS, retry, classification
  internal/report/    table and JSON output, exit code helper
  sites.example.yaml
  README.md
```

`main.go` stays thin: the testable `run` function takes its arguments and
output writers, and `main` only calls `os.Exit(run(...))`.

## What I learned

TODO: fill this in. Write down what was new or surprising about goroutines,
context deadlines, `http.Client.Timeout`, `httptrace`, error wrapping, or
testing with `httptest`, in your own words.
