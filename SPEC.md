# probe: spec

A small Go CLI that checks whether my production sites are up and healthy. Built by hand to learn Go: no AI-written code, AI only for explaining concepts and reviewing after.

## Why

- I run several sites (pripremi.rs, djmarkovic.com, virwiki.dev, growthq.rs) and want one command that tells me if any of them is down, slow, or about to lose its TLS certificate.
- It teaches the parts of Go that infra and crawler teams use every day: `net/http`, goroutines, `context`, timeouts, errors as values, table tests.

## Scope

### v1 (one weekend)

```
probe check sites.yaml
probe check sites.yaml --json
```

`sites.yaml`:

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

For every site, concurrently:

| Field | How |
|---|---|
| status code | `net/http` GET, no body read beyond what is needed |
| total latency | time from request start to first byte |
| DNS time | `net/http/httptrace` (DNSStart / DNSDone) |
| TLS days left | `resp.TLS.PeerCertificates[0].NotAfter` |
| result | `ok`, `slow` (over 2s), `fail` (error, wrong status, TLS under 14 days) |

Rules:
- Each check runs in its own goroutine; results are collected over a channel or with a `sync.WaitGroup` and a slice guarded by a mutex. Output keeps the order of `sites.yaml`.
- Each request gets a `context.WithTimeout` from the config `timeout`.
- One retry on a network error or 5xx, after 500 ms. No retry on 4xx.
- Exit code: `0` if all `ok` or `slow`, `1` if any `fail`, `2` for a bad config.
- Default output: an aligned table (`text/tabwriter`). `--json`: one JSON array, stable field names.

### v2 (if there is time)

- GitHub Actions workflow on a cron (hourly) that runs `probe check` and fails the run when a site fails.
- `--telegram` sends one message per failed site (bot token and chat id from env vars, never in the YAML). Handle 429 with one wait-and-retry.
- A small `Dockerfile` (multi-stage, static binary).

### Out of scope

- A web UI, a database, history of past checks.
- Anything AWS. That comes later, separately.

## Structure

```
probe/
  cmd/probe/main.go        flags, load config, run, print, exit code
  internal/config/         parse and validate sites.yaml
  internal/check/          one check: request, timings, TLS, retry
  internal/report/         table and JSON output
  sites.example.yaml
  README.md
```

Keep `main.go` thin. All logic sits in `internal/` so it can be tested.

## Tests (required for v1)

Use `net/http/httptest`:
1. A server that returns 200: result `ok`.
2. A server that returns 500 twice: retried once, then `fail`.
3. A server that sleeps longer than the timeout: `fail` with a timeout error, and the test finishes fast.
4. A server that returns 404: `fail`, no retry.
5. Config: missing `url`, bad `timeout`, empty `sites` all return a clear error and exit code 2.
6. Ordering: three sites with different delays come back in YAML order.

Table tests (`[]struct{ name string; ... }` with `t.Run`) where it fits. `go test ./...` and `go vet ./...` must pass.

## Done when (v1)

- [ ] `go build ./...`, `go vet ./...`, `go test ./...` all pass.
- [ ] `probe check sites.example.yaml` prints the table for my real sites.
- [ ] `--json` output parses with `jq`.
- [ ] Exit codes match the rules above (checked by hand once and by tests).
- [ ] README: what it does, how to install (`go install`), example output, what I learned.
- [ ] Public repo `github.com/djolex999/probe`.

Only after this is the CV updated.

## Go concepts to read first (in this order)

1. A Tour of Go: basics, methods and interfaces, concurrency (go.dev/tour).
2. `net/http` client and `http.Client{Timeout}` vs `context` timeouts.
3. `context.WithTimeout` and why every outgoing request should take a context.
4. Goroutines, channels, `sync.WaitGroup`, `sync.Mutex`.
5. Errors as values, `errors.Is` / `errors.As`, wrapping with `%w`.
6. `net/http/httptest` and table-driven tests.
7. `net/http/httptrace` for DNS and connection timing.

## Interview questions this should prepare me for

- Why a goroutine per site, and what happens with 10,000 sites? (Answer: limit concurrency with a worker pool or a semaphore.)
- What is the difference between `http.Client.Timeout` and a context deadline?
- Why retry on 5xx but not on 4xx?
- How do you test code that talks to the network without the network?
- How would this become a crawler: politeness per host, robots.txt, backoff?
