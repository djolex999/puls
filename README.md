# puls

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
go install github.com/djolex999/puls/cmd/puls@latest
```

## Docker

Build a small static image:

```sh
docker build -t puls .
```

`puls` reads its config from a file, so mount one into the container. The image
never contains `sites.yaml` — a real config may name internal hosts and is
mounted read-only at run time:

```sh
docker run --rm -v "$PWD/sites.example.yaml:/config/sites.yaml:ro" puls
```

The default command is `check /config/sites.yaml`. Arguments after the image
name replace that command, so pass the full one to change the file or flags:

```sh
docker run --rm -v "$PWD/sites.yaml:/config/sites.yaml:ro" \
  puls check /config/sites.yaml --json
```

For Telegram alerts, forward the two variables from your shell (no values are
stored in the image) and add `--telegram`:

```sh
docker run --rm \
  -v "$PWD/sites.yaml:/config/sites.yaml:ro" \
  -e PULS_TELEGRAM_TOKEN \
  -e PULS_TELEGRAM_CHAT_ID \
  puls check /config/sites.yaml --telegram
```

`-e NAME` without `=value` takes the value from your environment, so export
them first as in [Telegram alerts](#telegram-alerts).

The runtime is `gcr.io/distroless/static-debian12:nonroot`, which includes CA
certificates (needed for HTTPS) and runs as a non-root user. The binary is
built with `CGO_ENABLED=0`, so it is static and needs no libc.

## Usage

```sh
puls check sites.yaml
puls check sites.yaml --json
puls check sites.yaml --telegram
```

`--json` and `--telegram` may come before or after the file name.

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

## Telegram alerts

`--telegram` sends one plain-text Telegram message per failed site after the
report is printed. `ok` and `slow` sites send nothing.

The bot token and chat id come only from the environment, never from
`sites.yaml`:

```sh
export PULS_TELEGRAM_TOKEN="<bot token from @BotFather>"
export PULS_TELEGRAM_CHAT_ID="<chat id>"
puls check sites.yaml --telegram
```

If either variable is empty, `puls` names the missing one, exits 2, and runs no
checks. A message looks like:

```text
puls: vir is DOWN (https://virwiki.dev) - context deadline exceeded
```

Telegram rate-limits bots. On `429 Too Many Requests`, `puls` reads
`parameters.retry_after` (falling back to the `Retry-After` header, then one
second), waits at most 30 seconds, and retries that one message once. A second
429 is an error, and so is any other non-2xx response.

A notification failure is printed to stderr as a warning and does not change
the exit code: the run still exits 1 when a site failed and 0 when none did.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Every site is `ok` or `slow` |
| `1` | At least one site is `fail` |
| `2` | Invalid config, unreadable file, or bad command-line usage |

## Project structure

```text
puls/
  cmd/puls/          command line: flags, signal handling, exit code
  internal/config/    parse and validate sites.yaml
  internal/check/     HTTP request, timings, TLS, retry, classification
  internal/notify/    Telegram alerts for failed sites
  internal/report/    table and JSON output, exit code helper
  sites.example.yaml
  README.md
```

`main.go` stays thin: the testable `run` function takes its arguments and
output writers, and `main` only calls `os.Exit(run(...))`.

## What I learned

I did not write this code by hand. A cheap AI worker (DeepSeek, run through
Claude Code) generated it in parts, and I reviewed each part, ran the checks
and had Claude Opus review the whole thing afterwards. So what follows is what
I learned from reading and reviewing real Go, not from writing it from scratch.

**Errors as values.** `config.Load` never panics. A bad config returns an
error that wraps the sentinel `ErrInvalid` with `%w`, so `main` can ask
`errors.Is(err, config.ErrInvalid)` instead of matching strings. An unreadable
file deliberately does not wrap it, so "your file is wrong" and "I could not
read your file" stay distinguishable.

**Why the config has a second set of structs.** YAML cannot decode `"5s"` into
a `time.Duration`, so `rawConfig` reads a string and `build()` parses it.
`ExpectStatus` is an `*int` so that "key absent" (default 200) differs from an
explicit `0`.

**Silent defaults hide typos.** The first version ignored unknown YAML keys, so
`timout: 5s` quietly became the 5s default. The review caught it, and
`KnownFields(true)` now turns it into an error.

**Context deadlines versus `http.Client.Timeout`.** Each attempt gets its own
`context.WithTimeout`. The deadline covers DNS, connect, TLS and the wait for
the first byte, and Ctrl-C can cancel everything through the parent context.
`Client.Timeout` applies per call and the caller cannot cancel it. The worker
first explained this wrongly in a comment, and the review corrected it.

**Retry rules.** One retry after 500ms on a network error or a 5xx, never on a
4xx, because a 5xx can be transient and a 4xx means the request itself is
wrong. The retry pause also listens to the context, so a cancelled run does not
wait it out.

**A goroutine per site without a mutex.** `CheckAll` pre-sizes the result
slice, and goroutine `i` writes only `results[i]`. Different elements are
different memory, so there is no race and the YAML order is kept for free. A
test checks the order and that the total time is well below the sum of the
delays, which is what shows the checks really run concurrently. With 10,000
sites I would need a worker pool or a semaphore.

**`httptrace` callbacks can outlive the request.** Opus pointed out that after
a timeout `client.Do` returns while the transport may still be dialling, so the
DNS and first-byte callbacks can fire later. The timings are now atomics. Opus
based this on reading the Go transport source; I have not reproduced it. The
race detector does not show it, and no test covers it.

**`encoding/json` writes a `time.Duration` as nanoseconds.** A field tagged
`latency_ms` would have printed nanoseconds. The `report` package converts to
milliseconds in a private struct, and the tags on `check.Result` are now
`json:"-"`.

**Testing the network without the network.** `httptest` servers cover 200, 404
(no retry), 500 twice (retried once, then fail), 500 then 200, a handler that
outlasts the timeout, a closed listener, and a TLS server. A short-lived
certificate generated in the test covers the "under 14 days" failure. The retry
delay is a package variable so tests do not wait 500ms.

**Not covered.** DNS failures are never exercised by tests, because `httptest`
URLs are IP addresses. Redirects are followed, so TLS and status describe the
final hop. The slow-path test really sleeps 2.1s. Ctrl-C makes every site
`fail` and the run exits 1. I accepted these trade-offs for v1.
