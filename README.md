# quonfig

Go SDK for [Quonfig](https://quonfig.com) — Feature Flags, Live Config, and
Dynamic Log Levels.

> **Note:** This SDK is stable (v3) and follows [Semantic Versioning](https://semver.org): breaking changes to the public API land only in a major (`x.0.0`) release.

## Installation

```bash
go get github.com/quonfig/sdk-go/v3
```

## Quick Start

```go
import "github.com/quonfig/sdk-go/v3"

client, err := quonfig.NewClient(
    quonfig.WithSdkKey("your-sdk-key"),
)
if err != nil {
    log.Fatal(err)
}
defer client.Close()

// Feature flag
if on, _, _ := client.GetBoolValue("new-dashboard", nil); on {
    // show new dashboard
}

// Config value, with a default
limit, ok, _ := client.GetIntValue("rate-limit", nil)
if !ok {
    limit = 100
}
```

Upgrading from v2? See [UPGRADE to v3](CHANGELOG.md#upgrade-to-v3). From v1, see [UPGRADE to v2](CHANGELOG.md#upgrade-to-v2) first.

## Typed getters

Every `Get*Value(key, ctx)` returns `(value, ok, err)`. When `ok` is true,
`value` is the config's value. When `ok` is false there is no value; apply
your default. `err` says why:

| Situation | `ok` | `err` matches | Logged |
|---|---|---|---|
| Value of the getter's type | true | nil | no |
| Missing key, or no rule matched | false | `quonfig.ErrNotFound`, or nil | no |
| Value of another type (e.g. `GetBoolValue` on a string config) | false | `quonfig.ErrTypeMismatch` | once per key |
| Malformed stored or ENV_VAR value (an int `"twelve"`, a duration `"30s"`) | false | `quonfig.ErrUnableToCoerce` | once per key |
| ENV_VAR not set | false | `quonfig.ErrMissingEnvVar` | once per key |
| Secret cannot be decrypted | false | `quonfig.ErrUnableToDecrypt` | once per key |

Strings are never coerced: a stored `"false"` is a string, so
`GetBoolValue` reports a type mismatch instead of `false`. The only
conversions are between numbers, and only when exact: `GetFloatValue` reads an
int config (`30` -> `30.0`), and `GetIntValue` reads a double config holding a
whole number within +/-(2^53-1) (`3.0` -> `3`; `3.9` is a type mismatch, never
truncated).

`FeatureIsOn` never fails: it returns `(false, false)` for a missing key, a
flag with no matching rule, a non-bool value or any resolution error, and logs
once per key.

A missing or wrong keyset or an unset ENV_VAR therefore degrades to your
defaults with one WARN per key. If a broken config must stop your service,
check `err` and fail on it.

## Secrets

Secrets are documents in the workspace's `secrets/` directory. Each value is a
`qf1:<KEYSET>:<fingerprint>:<payload>` or `qf2:<KEYSET>:<fingerprint>:<payload>`
string encrypted to a public key. qf1 uses X25519; qf2 is post-quantum, using
the X-Wing KEM (X25519 and ML-KEM-768 together). Both then use HKDF-SHA256 and
AES-256-GCM. The SDK decrypts the value when you read the key, so a secret is
read like any string config:

```go
dsn, ok, err := client.GetStringValue("database.password", nil)
```

The private keys come from the environment variable the value names, for
example `QUONFIG_KEYSET` or `QUONFIG_KEYSET_PROD` (names match
`^QUONFIG_KEYSET(_[A-Z0-9]+)*$`). The value is one or more `qf1-priv-...` or
`qf2-priv-...` entries, in any mix and order, separated by commas; spaces,
tabs and newlines around an entry are ignored. An entry of a later key format
(`qf3-priv-...` and up) is skipped with one warning that names the keyset and
the entry's position and version, never the key. The SDK picks the key by the
value's keyset name, format and fingerprint (a qf1 value never uses a qf2 key
or the reverse) and reads no other variable. `WithEnvLookup` replaces the
environment lookup, as for ENV_VAR-provided values.

qf2 needs sdk-go v3.1.0 or later built with Go 1.24 or later (the `go`
directive in go.mod stays at 1.23; the qf2 code is compiled only on Go 1.24+,
which has `crypto/mlkem` and `crypto/sha3`). Built with Go 1.23, the SDK still
reads qf1 values, accepts `qf2-priv-` entries in a keyset (checking only their
form), and fails each qf2 read with `qf2 unsupported_runtime`, naming the Go
version it needs.

Before you put a `qf2-priv-` entry in a keyset variable, check that it was
pasted whole (52 characters). sdk-go v3.0.0 skips a malformed `qf2-priv-` entry
with a warning, but v3.1.0 and later reject it, and a keyset with a malformed
entry fails every secret on that keyset, qf1 values included.

- Keysets are read on the first read of a secret, never at startup. A runtime
  with no keyset (or the wrong one) starts and serves every other key; only
  the secret reads fail and your default applies. Detect the failure with
  `errors.Is(err, quonfig.ErrUnableToDecrypt)`. The message reads
  `unable_to_decrypt: config "<key>": qf1 <class>: ...`, with `qf2` for a
  qf2 value (for example `qf1 key_not_held` or `qf2 unsupported_runtime`)
  and names the keyset and the fingerprints this runtime
  holds versus the one needed. It never contains key material or the secret,
  and an invalid keyset name in a value is not echoed. The text is for
  people; match with `errors.Is`, not on the message.
- Each read of a secret decrypts it again (qf1: one X25519 plus AES-GCM,
  about 40-50 microseconds; qf2 adds an ML-KEM-768 decapsulation); the SDK
  does not cache plaintext. In a hot loop, read
  the secret once and keep the value.
- Runtimes that disallow X25519 (for example `GODEBUG=fips140=only`) cannot
  read secrets: each read fails with `ErrUnableToDecrypt` naming that
  restriction.
- Minimum version: older sdk-go releases do not read secrets. Over the wire
  an older release returns the raw `qf1:` string as the value of a secret
  key. In datadir mode an older release never opens `secrets/`: a key that
  exists only there is missing, and a key that still has an old copy in
  `configs/` is served from that copy. Upgrade every reader before relying on
  secrets.
- In datadir mode `secrets/` is read after the other directories, so a secret
  replaces a same-key document left in `configs/`.
- Telemetry reports a secret's evaluations with type `secret` and its value
  redacted (`*****` plus a short hash of the stored ciphertext), never the
  plaintext.

## Startup failure

`NewClient` blocks until the first config arrives (a healthy boot takes
about 100-300ms). While delivery is unreachable it retries with backoff for
up to `WithInitTimeout` (default 10s), logging at WARN. What happens next is
set by `WithOnInitFailure`:

| Value | At the timeout |
|---|---|
| `quonfig.InitFailureFail` (default) | `NewClient` returns `(nil, *quonfig.InitError)`. If every configured delivery leg rejects the SDK key (401, 403, 404 or 410), it returns at once. |
| `quonfig.InitFailureWait` | `NewClient` keeps blocking and retrying until a config arrives. |
| `quonfig.InitFailureContinue` | `NewClient` returns a client with no config. It keeps retrying in the background; getters answer `ok=false` with an error matching `quonfig.ErrNotFound` until it heals. |

```go
client, err := quonfig.NewClient(
    quonfig.WithSdkKey(key),
    quonfig.WithOnInitFailure(quonfig.InitFailureFail), // the default
    quonfig.WithInitTimeout(10*time.Second),
)
if err != nil {
    var ie *quonfig.InitError
    if errors.As(err, &ie) {
        log.Fatalf("quonfig: %s after %s: %v", ie.Reason, ie.Elapsed, err) // timeout | unavailable | unauthorized
    }
    log.Fatal(err)
}
```

`WithInitTimeout(0)` (or any value <= 0) means one attempt, then decide:
`NewClient` runs exactly one fetch attempt and, if it fails, applies the
policy at once. `InitFailureFail` returns the error, `InitFailureContinue`
returns a client on code defaults, and `InitFailureWait` keeps retrying. It
never means "no deadline".

The `InitError` text and the error it wraps name delivery hosts and HTTP
statuses only. They never carry URL credentials (`user:pass@`) or upstream
response bodies.

`errors.Is(err, quonfig.ErrInitializationTimeout)` is true when the legs hung
until the timeout. `client.Ready()` reports whether the client holds a config,
and `client.WaitForReady(ctx)` blocks until it does. Under
`InitFailureContinue`, wire a readiness probe to `Ready()`. The deprecated
`ReturnError` and `ReturnZeroValue` still work as aliases of `InitFailureFail`
and `InitFailureContinue`, and log a one-time WARN.

## Connection health

The SDK exposes two diagnostic getters so callers can surface freshness in
their own dashboards and alerts:

```go
state := client.ConnectionState()
// One of: Initializing | Connected | Disconnected | FallingBack

last := client.LastSuccessfulRefresh()
// time.Time — zero value before the first install.
```

`ConnectionState` reports the SSE transport state. `LastSuccessfulRefresh`
is the wall-clock time of the most recent installed config envelope, from
either path (SSE push or Layer 2 fallback poll).

### Do NOT wire these into a Kubernetes liveness probe

> Do not wire `LastSuccessfulRefresh()` or `ConnectionState()` directly into a Kubernetes liveness probe. These signals are diagnostic, not pass/fail. A liveness probe based on SDK freshness will amplify transient network blips into restart cascades.

The SDK intentionally does not expose a `Healthy()` primitive. A binary
health signal wired into a liveness probe will reboot pods every time the
SSE stream hiccups — turning a 60-second network blip into a fleet-wide
restart storm. If you need a threshold-based view of staleness, compose it
yourself from `LastSuccessfulRefresh()` (e.g. `time.Since(last) > 10 *
time.Minute`) and surface it as a metric or readiness signal, not a
liveness one.

## Fallback polling

By default the SDK opens an SSE stream and pairs it with a Layer 2 fallback
poller on a 60s interval — matching sdk-node/python/ruby/java. The poller
is idle while SSE is connected; it only engages after the stream has been
disconnected past `DefaultFallbackPollThreshold` (120s) and disengages once
SSE recovers. While engaged, `ConnectionState()` reports `FallingBack`.

Tune the poll cadence with `WithFallbackPoll(true, d)`:

```go
client, err := quonfig.NewClient(
    quonfig.WithSdkKey("your-sdk-key"),
    quonfig.WithFallbackPoll(true, 30*time.Second),
)
```

Opt out entirely (SSE-only, accept silent staleness during outages) with
`WithFallbackPoll(false, 0)`.

## Failover & `QUONFIG_DOMAIN`

By default the SDK derives every hostname from `QUONFIG_DOMAIN` (default
`quonfig.com`):

| Role                     | URL                              |
|--------------------------|----------------------------------|
| Config fetch (primary)   | `https://primary.quonfig.com`         |
| SSE stream (primary)     | `https://stream.primary.quonfig.com`  |
| Config fetch (secondary) | `https://secondary.quonfig.com`       |
| SSE stream (secondary)   | `https://stream.secondary.quonfig.com`|
| Telemetry                | `https://telemetry.quonfig.com`       |

Set `QUONFIG_DOMAIN` to move all of them together (e.g.
`QUONFIG_DOMAIN=quonfig-staging.com`). **Automatic failover and hedging between
the primary and the secondary are on by default** — the secondary runs on
separate infrastructure, and the SDK fails over to it if the primary is
unreachable and hedges to it if the primary is slow.

`WithAPIURLs` replaces the derived list wholesale. To keep automatic failover
with custom URLs, **pass both a primary and a secondary URL**:

```go
client, err := quonfig.NewClient(
    quonfig.WithSdkKey("your-sdk-key"),
    quonfig.WithAPIURLs([]string{
        "https://primary.your-proxy.example",
        "https://secondary.your-proxy.example",
    }),
)
```

A single URL disables failover, and the SDK logs a warning at init. See
[Reliability](https://docs.quonfig.com/docs/explanations/architecture/resiliency)
for the full model.

## Datadir mode: auto-reload on file changes

When you initialize the SDK with `WithDataDir("./path")`, configs are loaded
once from disk at `NewClient` time. Opt in to `WithDataDirAutoReload(true)`
to have the SDK watch the directory and re-read the envelope whenever files
change — an editor save, a `git pull`, or a build step.

```go
client, err := quonfig.NewClient(
    quonfig.WithDataDir("./workspace-data"),
    quonfig.WithEnvironment("development"),
    quonfig.WithDataDirAutoReload(true), // off by default — must be opted in
    quonfig.WithOnConfigUpdate(func() {
        log.Println("Quonfig configs reloaded from disk")
    }),
)
if err != nil {
    log.Fatal(err)
}

// Edit a file under ./workspace-data and OnConfigUpdate fires within ~200ms.

// On shutdown, Close stops the watcher and clears any pending debounce timer.
defer client.Close()
```

### When to enable

- Local development with the datadir checked out from git.
- Self-hosted servers that `git pull` the datadir on a schedule.
- CI jobs that mutate the datadir between assertions.

### When NOT to enable

- **Read-only / immutable filesystems** (some containers, AWS Lambda, scratch
  images). Watch registration may fail; the SDK degrades gracefully (logs the
  error and continues serving the envelope it loaded at `NewClient` time) but
  you are paying for nothing.
- **Build-time-embedded workflows** where the datadir is baked into the
  artifact and never changes at runtime. Watching wastes a file descriptor
  and a goroutine.
- **Production paths where reload timing matters** — e.g. you would rather
  pin the envelope you shipped with and roll forward through a redeploy
  than have it shift under traffic.

Default is `false`; datadir mode is silent until you opt in.

### Behavior contract

- **Parse-then-swap.** If the new envelope fails to parse (truncated write,
  mid-`git pull` state, invalid JSON), the SDK logs the error and **keeps
  serving the previous envelope**. `OnConfigUpdate` is _not_ fired on parse
  failure — only on a successful swap.
- **Debounced.** Bursts of filesystem events (atomic-rename editor saves,
  `git pull` touching dozens of files) coalesce into a single re-read.
  Default window: **200ms** (`DefaultDataDirAutoReloadDebounce`) — long
  enough to absorb the 3–5 events typical editors emit in <50ms, short
  enough that interactive edits feel immediate. Tune via
  `WithDataDirAutoReloadDebounce` if you need a different window.
- **Graceful degrade.** If watch registration fails (read-only fs,
  immutable container, missing directory, EMFILE), the SDK logs via the
  configured `WithLogger` and continues without watching — `NewClient`
  does **not** return an error from a failed registration.
- **Symlinks.** The watcher resolves `DataDir` to its real path at start
  via `filepath.EvalSymlinks`. Editing the file the symlink points at _is_
  detected; atomic flips that retarget the link itself are **not**.
- **Shutdown.** `client.Close()` stops the watcher goroutine, releases the
  underlying fsnotify handle, and clears any pending debounce timer. There
  is no separate handle to manage — the watcher lifecycle is tied to the
  client.

### Tuning the debounce window

```go
client, err := quonfig.NewClient(
    quonfig.WithDataDir("./workspace-data"),
    quonfig.WithDataDirAutoReload(true),
    quonfig.WithDataDirAutoReloadDebounce(1 * time.Second),
)
```

The default (200ms) is tuned for interactive editing. Raise it if you have
a noisy producer (continuously regenerating files) and would rather see one
reload per second than per save. Lower it only if you have measured that
200ms is meaningfully too slow for your use case.

See the [open-source / local how-to](https://docs.quonfig.com/docs/how-tos/open-source-local)
for the cross-SDK story (sdk-node, sdk-go, sdk-ruby, sdk-python, sdk-java).

## Developer context (`qfg login`)

By default `NewClient` reads the tokens file that `qfg login` writes
(`~/.quonfig/tokens.json`, or `tokens-<domain>.json` for a non-production
domain) and, when it holds a `userEmail`, adds `quonfig-user.email` to the
global context of every evaluation (and so to telemetry contexts). That happens
in any process on a machine where someone ran `qfg login`, production jobs
included; turn it off with `quonfig.WithQuonfigUserContext(false)` or
`QUONFIG_DEV_CONTEXT=false`.

## Telemetry

The SDK sends usage telemetry to the telemetry URL (`WithTelemetryURL`,
default `https://telemetry.quonfig.com`) so the Quonfig dashboard can show which
flags and configs are evaluated and with what contexts. Telemetry never affects
flag evaluation: every failure below is contained in the background submitter.
Telemetry runs only when an SDK key is set.

**What is sent.** Evaluation summaries (per flag/config: counts per rule and
value), context shapes (context field names and types), example contexts and
failover counters. Opt out with `WithCollectEvaluationSummaries(false)` and
`WithContextTelemetryMode(quonfig.ContextTelemetryShapes)` (no example
contexts) or `quonfig.ContextTelemetryNone` (no context data), or turn it all
off with `WithAllTelemetryDisabled()`. The default mode is
`ContextTelemetryPeriodicExample`.

**How it is sent.**

- One POST every `WithTelemetrySyncInterval` (60s), with at most one POST in
  flight. A tick that fires while a POST is still out is skipped and its data
  rolls into the next window.
- Each POST has an overall deadline of `WithTelemetryTimeout` (15s). It is set
  on the request context, so it holds even when you pass your own client with
  `WithHTTPClient`. The SDK's own telemetry client also bounds TCP connect and
  the TLS handshake at `WithTelemetryConnectTimeout` (5s); with
  `WithHTTPClient`, your client's transport decides that part.
- When a POST fails (timeout, network error, 408, 429 or 5xx), the serialized
  batch is kept byte-for-byte and resent unchanged, never merged with newer
  data, so the server can recognize a resend of a batch that did land. Up to
  `WithTelemetryMaxRetainedBatches` (5) batches /
  `WithTelemetryMaxRetainedBytes` (2MB) are kept for up to
  `WithTelemetryMaxRetainedAge` (5 min); beyond that the oldest is dropped, and
  a single batch larger than the byte cap is sent once and never kept. Resends
  happen no sooner than 30s after a failure and after any `Retry-After`
  (honored up to 10 minutes), oldest first, then the current window.
- A 401, 403 or 404 means the SDK key or telemetry URL is wrong: the SDK logs
  one error and disables telemetry for the rest of the process. Any other 4xx
  drops that one batch with an error (the server rejected the payload) and
  telemetry continues.

**Logging.** Telemetry logs through the `*slog.Logger` from `WithLogger`
(default `slog.Default()`). A failed POST logs at debug only. The first batch
actually dropped logs one warning with the last POST result and queue depth;
further drops log at debug with a summary warning at most every 10 minutes; the
first success after failures logs one info line.

**`Close()`.** `Close()` sends the current window once with a 5s deadline,
does not resend kept batches, and returns within that deadline even if the
telemetry endpoint hangs.

**Memory.** Everything is bounded: at most 10,000 evaluation-summary counters
(`WithTelemetryMaxEvaluationSummaries`), 10,000 context-shape fields
(`WithTelemetryMaxContextShapeFields`) and 10,000 example contexts
(`WithTelemetryMaxExampleContexts`) per window, with counters already seen
still counting at the cap; a 10,000-item record queue; and the 2MB retained
queue. Each distinct context is sent as an example at most once per hour; the
SDK remembers up to 100,000 recently sent contexts for this
(`WithTelemetryMaxExampleContextsSeen`), and when that is full a new context
waits until older entries expire.

```go
client, err := quonfig.NewClient(
    quonfig.WithSdkKey("your-sdk-key"),
    quonfig.WithTelemetrySyncInterval(60*time.Second),   // default 60s
    quonfig.WithTelemetryTimeout(15*time.Second),        // default 15s
    quonfig.WithTelemetryConnectTimeout(5*time.Second),  // default 5s
    quonfig.WithTelemetryMaxRetainedBatches(5),          // default 5
    quonfig.WithTelemetryMaxRetainedBytes(2*1024*1024),  // default 2MB
    quonfig.WithTelemetryMaxRetainedAge(5*time.Minute),  // default 5 min
    quonfig.WithTelemetryMaxEvaluationSummaries(10000),  // default 10,000
    quonfig.WithTelemetryMaxContextShapeFields(10000),   // default 10,000
    quonfig.WithTelemetryMaxExampleContexts(10000),      // default 10,000
    quonfig.WithTelemetryMaxExampleContextsSeen(100000), // default 100,000
)
```

## See also

- [CHANGELOG.md](./CHANGELOG.md)
- [CONTRIBUTING.md](./CONTRIBUTING.md)
- [SECURITY.md](./SECURITY.md)
- [QUALITY_AUDIT.md](./QUALITY_AUDIT.md) — independent AI-run code-quality audits of this SDK, with the exact prompt, model and commit for each
