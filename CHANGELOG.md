# Changelog

All notable changes to the Quonfig Go SDK are documented here.

## Unreleased

## 3.1.0 - 2026-12-17

### Added

- Reads qf2 secrets (`qf2:<KEYSET>:<fingerprint>:<payload>`, post-quantum
  X-Wing: X25519 and ML-KEM-768) beside qf1 (qfg-71so0.3, qf2 spec
  `project/plans/secrets-qf2-spec.md`). A keyset variable may hold
  `qf1-priv-` and `qf2-priv-` entries in any mix; lookup is by keyset, format
  and fingerprint. qf2 needs Go 1.24 or later at build time; built with Go
  1.23 the SDK keeps reading qf1, holds `qf2-priv-` entries without using
  them, and fails each qf2 read with the new class `unsupported_runtime`. The
  `go` directive stays at 1.23 and no dependency is added.

### Changed

- A malformed `qf2-priv-` entry in a keyset variable is now `keyset_invalid`
  (it was skipped with a warning), which fails every secret on that keyset,
  qf1 values included. Check that a pasted `qf2-priv-` entry is whole (52
  characters) before upgrading. Only `qf3-priv-` and later are skipped now.
- `key_not_held` lists the held fingerprints with their format, for example
  `[b3f48931 (qf1)]`.

## 3.0.0 - 2026-12-14

v3.0.0 (qfg-8seuf.29.7). The module path is now `github.com/quonfig/sdk-go/v3`.

### BREAKING

- Module path `github.com/quonfig/sdk-go/v2` is now
  `github.com/quonfig/sdk-go/v3` (Go semantic import versioning).
- The old `decryptWith` secrets format is gone. `Value.DecryptWith` and
  `evalcore.Value.DecryptWith` are removed. The SDK no longer rejects a value
  that carries `decryptWith`: the field is now unknown and ignored like any
  other unknown field, so such a value is read as its stored value. qf1
  (`qf1:<KEYSET>:<fingerprint>:<payload>` in `secrets/`) is the only secrets
  format. `ErrUnableToDecrypt` no longer covers `decryptWith` values.

### Added

- The keyset env var may hold private keys of a later format (qf2 runway,
  qf1 spec 6.2 step 4, qfg-0wbpl.4). An entry matching
  `qfN-priv-<base64url>` with N >= 2 is skipped, not an error, and the client
  logs one WARN per parse naming the keyset and each skipped entry's position
  and version prefix (never the key). The qf1 entries keep working. A keyset
  that holds only later-format entries is present with no qf1 key, so a qf1
  value on it fails `qf1 key_not_held`. Any other malformed entry still makes
  the keyset `keyset_invalid`. v3.0.0 is the first sdk-go release safe to
  hold a qf2 key.

### UPGRADE to v3

1. Change every import from `github.com/quonfig/sdk-go/v2` to
   `github.com/quonfig/sdk-go/v3` and run `go get github.com/quonfig/sdk-go/v3`
   and `go mod tidy`.
2. Remove any use of `Value.DecryptWith` (it was deprecated in 2.2.0 and
   always empty for working secrets).
3. If a workspace still stores a `decryptWith` value, move it to `secrets/`
   with the `qfg` CLI first: v3 reads such a value as its stored string
   instead of failing it.

### Tests

- CI pins integration-test-data at `v2026.12.14`. The chaos harness accepts
  the `not_applicable` expectation key and implements Timeline rule 5: case 7
  of `00-boot-both-down-then-restore` (a getter on a client held while a
  `wait` init is pending) reports NOT_APPLICABLE with the scenario's reason,
  because `NewClient` returns no client object until init decides. The
  status is never PASS or SKIPPED and is counted on its own in the run
  summary. The probe no longer answers a `client.<getter>` leaf when there is
  no client object (it used to return the caller default, which passed case
  7 without calling the SDK); such a leaf now fails. Harness only; no library
  code changed.
- The chaos runner binds the client and sets `initState()` to `'returned'`
  in one locked step, and each tick reads both together, so no tick can see
  a client object while init is still pending (which would make case 7
  applicable and fail it). Harness only.
- CI pinned integration-test-data at `v2026.12.10` (drops the `decryptWith`
  cases, adds the qf1 future-entry vectors and pre-ready getter cases); the
  generated fixtures are regenerated from it. `scripts/generate-fixtures.sh`
  runs the generator and moves its sdk-go import to `/v3`, until the
  generator learns the module path.
- The evaluation golden hash is re-pinned: the only cases that moved are the
  generated values carrying `decryptWith`.
- Tests and tooling only; no library code changed (qfg-hcu43.1, qfg-hcu43.2).
- CI pinned integration-test-data at `v2026.12.09` (adds `bench/` and
  `corpus/golden-v1/`; nothing under `tests/` or `data/` changed).
- `TestGoldenCorpusV1` replays the shared golden corpus
  (`corpus/golden-v1`, 20,000 cases, 160,000 reads) through the public client
  with telemetry at default settings posting to a local sink, and pins the
  SHA-256 of this SDK's canonical output stream (produced on v2.2.1). It also
  compares every read with the corpus's expected outputs and logs the
  differences (report only). `QUONFIG_GOLDEN_V1_DUMP` and
  `QUONFIG_GOLDEN_V1_REPORT` write the stream and the report to files.
- `scripts/bench.sh` runs the canonical benchmark workload from
  integration-test-data `bench/` and prints the JSON lines its README
  defines. It is not a CI gate.
- CI: new `bench.yaml` workflow runs `scripts/bench.sh` every Monday at
  09:45 UTC and on demand (qfg-hcu43.8). It uploads the JSON lines as an
  artifact (kept 90 days), writes a table to the run summary and posts the
  headline numbers to Slack. It never runs on pull requests or pushes and is
  not a required check.
- `BenchmarkLogLevelLookup` and `TestLogLevelLookupAllocations` read the
  log-level scenario from integration-test-data `bench/` instead of an inline
  envelope; the allocation ceiling is unchanged.

## 2.2.1 - 2026-12-09

### Performance

- Evaluations do less work per call. On an M1 Max, a log-level lookup with a
  five-rule config dropped from about 1.4µs and 32 allocations to about 0.55µs
  and 13 (2.3µs to 0.9µs with context telemetry on). No public API or
  evaluation result changed; a seeded 20,000-case golden corpus pins the
  outputs (qfg-d20qz).
  - A config is converted to its evaluation form once per install, not once
    per evaluation.
  - The global and per-call contexts are read in place instead of being merged
    into a new `ContextSet` for each evaluation.
  - Typed getters (`GetStringValue`, `FeatureIsOn`, ...) no longer build the
    flag metadata that only `EvaluateDetails` returns.
  - Context telemetry skips the queue when the same context was already
    recorded in the current window and recording it again would change
    nothing. The posted telemetry is the same.

## 2.2.0 - 2026-11-30

qf1 secrets (qfg-8seuf.9; spec `project/plans/secrets-qf1-spec.md`).

### Added

- Secrets in the workspace's `secrets/` directory (datadir) and `type:
  "secret"` entries on the wire are read as qf1 values and decrypted on get
  with the private keys in the `QUONFIG_KEYSET*` env var each value names.
  A missing or invalid keyset, or a key this runtime does not hold, fails only
  that read with `ErrUnableToDecrypt` (message `unable_to_decrypt: config
  "<key>": qf1 <class>: ...`, naming the keyset and fingerprints), never
  startup (qfg-8seuf.9).
- `ConfigTypeSecret` (`"secret"`), also in `evalcore`. Datadir mode loads
  `secrets/` last, so a secret shadows a same-key document in `configs/`
  (qfg-8seuf.9).
- Telemetry reports secret evaluations with type `secret`, redacted over the
  stored ciphertext (qfg-8seuf.9).

### Changed (behaviour change, minor)

- Old-format values (`decryptWith`, the pre-qf1 secrets format) no longer
  decrypt. The SDK no longer has an old-format decryptor: reading such a
  value, from any typed getter, returns the zero value, `false` and an error
  wrapping `ErrUnableToDecrypt` whose message names `decryptWith`, and logs
  once per key that your default applies. Move such secrets to `secrets/`
  with the `qfg` CLI before upgrading (qfg-8seuf.9). Approved as a minor by
  Jeff (qfg-8seuf.9, 2026-11-30; prod corpus scan 2026-11-30: 0 customer
  workspaces hold decryptWith values).
- Upgrade note (minimum version): workspaces that store secrets in `secrets/`
  need sdk-go 2.2.0 or newer, in both API (delivery) and datadir mode. An
  older sdk-go does not read secrets. Over the wire it returns the raw `qf1:`
  string as the value of a secret key. In datadir mode it never opens
  `secrets/`: a key only there is missing, and a key with an old copy in
  `configs/` is served from that copy. Upgrade every reader before relying on
  secrets (qfg-8seuf.9).
- Detect a secret read failure with `errors.Is(err, ErrUnableToDecrypt)`; the
  message (`unable_to_decrypt: config "<key>": qf1 <class>: ...`) is for
  people. An invalid keyset name in a value is never echoed in it; valid names
  are cut at 64 characters (qfg-8seuf.9).

### Deprecated

- `Value.DecryptWith`: still decoded, so such values can be refused, but never
  honoured (qfg-8seuf.9).

### Removed

- The internal old-format decryptor (`internal/encryption`; not public API)
  (qfg-8seuf.9).

## 2.1.0 - 2026-10-29

Malformed data now has its own error code (qfg-wg1n). Error path only: a
well-formed value resolves exactly as before.

### Changed (edge-case behaviour change, minor)

- `EvaluateDetails` reports the new `ErrorCodeParseError` (`"PARSE_ERROR"`)
  instead of `ErrorCodeTypeMismatch` when a value is malformed: an `ENV_VAR`
  value that does not parse as the config's type (for example `twelve` for an
  int config). The value is still absent and the reason is still `ERROR`, so
  your default applies as before. Only the error code changes.
- The typed getters' errors are unchanged: a malformed `ENV_VAR` value or a
  malformed stored int, double or duration still wraps `ErrUnableToCoerce`,
  and a wrong-type read still wraps `ErrTypeMismatch`. Internally the first
  now maps to `PARSE_ERROR` and the second stays `TYPE_MISMATCH`.
- Upgrade note: code that compares `EvaluationDetails.ErrorCode` with
  `ErrorCodeTypeMismatch` to detect a malformed `ENV_VAR` value should compare
  with `ErrorCodeParseError`. openfeature-go 2.2.0 and later pass the new code
  straight through as OpenFeature `PARSE_ERROR`; openfeature-go 2.1.x does not
  know it and reports `GENERAL`, so upgrade the provider to 2.2.0 with this
  release. Shipped as a minor under the edge-case semver policy
  (malformed-value error path only; qfg-wg1n).

### Added

- `ErrorCodeParseError` (`"PARSE_ERROR"`).

### Fixed

- A 200 response that the reject-older guard drops as strictly older now
  rolls back its leg's ETag, as the gen<=0 case does, so a server that repairs
  the generation for the same sha no longer gets 304s that keep the client on
  old config (qfg-j7ui).

## 2.0.0 - 2026-10-23

The typed-getter contract (qfg-zvyy), shared by every Quonfig SDK and pinned
by the integration-test-data matrix (`getter.contract.*`). A typed read that
cannot return a value of the getter's type now reports no value instead of a
made-up one, so your default applies.

### UPGRADE to v2

1. **Module path.** v2 is a new Go module:

   ```bash
   go get github.com/quonfig/sdk-go/v2
   ```

   and change every import from `github.com/quonfig/sdk-go` (and its
   subpackages, such as `/evalcore`) to `github.com/quonfig/sdk-go/v2`. The
   package name is still `quonfig`, so no other code changes are needed for
   this step.

2. **Wrong-type reads return `ok=false`.** In v1 a typed getter on a config of
   another type returned the zero value with `ok=true` and no error, so the
   caller's default never applied: `GetBoolValue` on a string config returned
   `false`, `GetIntValue` on a string returned `0`, `GetStringValue` on an int
   returned its text. In v2 they return `(zero, false, err)` with `err`
   matching the new `quonfig.ErrTypeMismatch`. Code that applies its default
   when `ok` is false (the documented pattern) needs no change and now gets
   its default. Code that ignored `ok` keeps getting the zero value.

3. **No string coercion.** A stored string `"false"`, `"3"` or `"PT1S"` is a
   string: `GetBoolValue`, `GetIntValue`, `GetFloatValue` and
   `GetDurationValue` report a type mismatch. Store values with the config
   type you read them with.

4. **Numbers convert only when exact.** `GetIntValue` on a double config
   returns the value only when it is whole and within +/-(2^53-1) (`3.0` ->
   `3`). v1 truncated (`3.9` -> `3`); v2 reports a type mismatch.
   `GetFloatValue` on an int config still works (`30` -> `30.0`).

5. **Malformed stored ints and doubles.** A stored int or double that does not
   parse (for example `"twelve"`) used to drop the whole config at load, so
   reads saw `ErrNotFound`. The config now loads and the typed getter returns
   `ok=false` with `ErrUnableToCoerce`, the same as a malformed ENV_VAR value
   or duration.

6. **One WARN per key.** A type mismatch, a malformed value, an unset ENV_VAR
   or a decryption failure logs one WARN per key per client (it names the key,
   never the value). `FeatureIsOn` also logs once per key when it returns
   false because the key is missing or no rule matched. A wrong decryption key
   in production now degrades to your defaults with these WARNs; if that must
   be fatal, check `err` from the typed getter.

### Added

- `quonfig.ErrTypeMismatch`, returned (wrapped) by the typed getters on a
  wrong-type value. `EvaluateDetails` is untyped and unchanged.

### Changed

- `GetStringValue` reads string and log_level configs only;
  `GetBoolValue` bool; `GetStringSliceValue` string_list; `GetJSONValue` json;
  `GetDurationValue` duration; `GetIntValue` int (and exact doubles);
  `GetFloatValue` double and int. Anything else is `ErrTypeMismatch`.
- `FeatureIsOn` returns `(false, false)` for a non-bool value (v1 returned
  `(false, true)`).

## 1.10.0 - 2026-10-23

### Upgrade notes

- **UPGRADE: config responses over 16 MiB and SSE events over 4 MiB are now
  rejected (qfg-6vno.20.7).** An oversized `/api/v2/configs` body counts as a
  failed fetch (the client keeps its current config and fails over), and an
  oversized SSE event counts as a failed stream attempt (the fallback poller
  takes over). Real workspaces are far below these caps, so you should see no
  difference; a WARN names the source if one is ever hit.
- Callback panics in `OnConfigUpdate` and `OnSSEStateChange` are still
  recovered and logged at ERROR; only the log attributes and the internal
  counters changed (qfg-6vno.26). No public API changes.

### Changed

- A `/api/v2/configs` 200 response body over 16 MiB (16,777,216 bytes) is now
  a failed fetch leg, exactly like a 5xx: nothing is installed, no ETag is
  stored, and the hedge/failover legs proceed. A declared `Content-Length`
  over the cap fails at once; otherwise the SDK stops reading at the cap. One
  WARN per oversized episode names the source (redacted) and the cap; repeats
  log at DEBUG (Rule — size caps, qfg-6vno.20.7).
- An SSE event whose multi-line `data:` sums past 4 MiB is now treated like
  an over-long line (failed attempt, backoff, fallback poller engages), so
  the 4 MiB cap holds for the whole event, not only for each line
  (qfg-6vno.20.7).
- A recovered panic in a user callback (`OnConfigUpdate`,
  `OnSSEStateChange`) is no longer counted as a worker restart. It now
  counts in a new internal `quonfig_sdk_callback_errors_total{callback}`
  counter (`on_config_update`, `on_connection_state_change`), and the
  internal `worker_restart_total` drops the `callback_panic` reason, so it
  counts only real SSE/poller restarts (contract Test 5, qfg-6vno.26). Both
  counters are internal test seams; no public API changes. The ERROR log is
  unchanged except its attributes: `callback=<name>` replaces
  `layer`/`reason`.

### Tests

- Test 8 (auth-class) counts SSE attempts while auth-failed from the SDK's own
  connect-attempt counter instead of server-side hits. A request the SDK sent
  just before entering auth-failed could reach the test server after the entry
  ERROR on a loaded machine and fail the test (qfg-izfx).
- The chaos harness now reads every metric and state it asserts on from the
  SDK instead of its own bookkeeping, and fails (or SKIPs, with a reason) any
  chaos event it cannot apply instead of treating it as a no-op (qfg-6vno.1).
  To back this, the SSE worker keeps internal, unexported Layer 1 counters
  (connect attempts; restarts by reason). No public API or runtime behavior
  changes. The chaos and failover-chaos workflows now pin
  integration-test-data at the unit pin, and CI fails if the pins differ
  (qfg-6vno.7).
- integration-test-data pinned at v2026.10.22.2 (size caps rule / Test 10;
  restart-counter semantics / Test 5). The chaos probe reads
  `sdkMetric('quonfig_sdk_callback_errors_total', callback=...)` for scenario
  10 (qfg-6vno.26).

## 1.9.0 - 2026-10-21

### Upgrade notes

- **UPGRADE: `NewClient` now blocks until the first config arrives, and by
  default returns `(nil, err)` if none arrives within `InitTimeout`
  (qfg-9p4i.7).** This is a minor release by explicit decision (Jeff's semver
  override in project/plans/2026-10-05-init-failure-design.md, Decision 3; no
  `/v2` path).
  - Every successful boot now waits for the first config, about 100-300ms.
    Before, `NewClient` returned at once and the first getter waited.
  - With delivery unreachable, `NewClient` retries for up to `InitTimeout`
    (default 10s) and then returns `*quonfig.InitError`. Before, it returned
    a client whose getters failed with the transport error or
    `ErrInitializationTimeout`. Check the error from `NewClient`.
  - If every configured delivery leg rejects the SDK key (401, 403, 404 or
    410), `NewClient` fails at once.
  - To keep booting without config, pass
    `WithOnInitFailure(quonfig.InitFailureContinue)`: `NewClient` returns
    after `InitTimeout`, the client keeps retrying in the background, and
    getters return `ok=false` with an error matching `ErrNotFound` until it
    heals. `ReturnZeroValue` users get this behavior through the alias; their
    getters no longer surface a fast transport error.
  - Getters no longer block on initialization.

### Fixed (qfg-9p4i.17.1)

- Config-fetch errors (wrapped by `InitError`, returned by getters, logged by
  the fallback poller and supervisor) no longer include URL userinfo
  (`user:pass@`) or the upstream response body. They keep the host and the
  HTTP status.
- The auth-rejected init line names only the configured legs ("by primary"
  with one API URL) instead of always saying "by primary and secondary".
- Under `InitFailureWait`, the auth-rejected ERROR now fires the first time an
  attempt is rejected by every leg, not only when attempt 1 is.
- README and `OnInitFailure` docs list the full auth class (401, 403, 404,
  410) and document `InitTimeout <= 0` (one attempt, then decide).

### Added (minor)

- `InitFailureFail` (the default), `InitFailureWait` and
  `InitFailureContinue`. `ReturnError` and `ReturnZeroValue` are deprecated
  aliases of `InitFailureFail` and `InitFailureContinue`, and log a one-time
  WARN. `OnInitFailure.String()` returns `fail`, `wait` or `continue`.
  `WithOnInitFailure` rejects an unknown value.
- `*quonfig.InitError` with `Reason` (`timeout`, `unavailable`,
  `unauthorized`), `Elapsed`, `Attempts` and the last delivery error as
  `Unwrap()`. `errors.Is(err, ErrInitializationTimeout)` still holds on a hang.
- `Client.Ready()` and `Client.WaitForReady(ctx)`.
- Init logging per the cross-SDK contract: WARN on the first failed attempt
  and every 5s until the timeout, ERROR at a `fail` or `continue` timeout or a
  rejected key, WARN every 30s while `wait` blocks or a `continue` client is
  not connected (every 5 min after 5 min), and a WARN when it recovers. Lines
  start with `[quonfig]`, name each leg's host and error, never the SDK key,
  and carry `event=quonfig.init.<name>`.

### Fixed (patch)

- `ReturnZeroValue` (now `InitFailureContinue`) applies to every init
  failure, not only the timeout: a fast connection refusal no longer reaches
  getters as a raw transport error.
- A delivery outage at boot now logs at WARN and above (it logged nothing
  above INFO).
- `EvaluateDetails` on a client without config reports error code
  `PROVIDER_NOT_READY`.

### Tests

- integration-test-data pin bumped to v2026.10.21.1 (init-failure
  conformance cases and cross-platform init timings); `internal/fixtures`
  regenerated, with the hand-written `newInitFailureClient`.

## 1.8.0 - 2026-10-20

### Upgrade notes

- The who-matches changes in 1.7.0 and 1.8.0 were approved as minor releases
  under Decision 1 (qfg-goi1.5, qfg-goi1.9, qfg-goi1.10.9), per qfg-6vno.15.
- **UPGRADE: SSE reports `connected` at the first frame, not at the 200
  response (qfg-goi1.10.9).** A stream connection now counts as connected,
  for `Client.ConnectionState()`, the `WithSSEStateCallback` callback
  (`Options.OnSSEStateChange`) and `FallbackPollerActive()`, the reconnect
  backoff and the fallback poller, only after it delivers its first valid
  frame: a config envelope or a keepalive. Before, it counted as soon as the
  200 response headers arrived.
  - Against Quonfig's servers the headers and the first frame arrive
    together, so you should see no difference.
  - Behind a proxy or server that sends 200 headers early, `connected` is
    reported when the first frame arrives: at most one keepalive interval
    (30 s) later.
  - A connection that closes before any frame is now a failed attempt. The
    reconnect delay grows, the client reports disconnected, and the fallback
    poller takes over after its usual threshold.

  Before this change, a server that answered 200 and closed at once made the
  SDK reconnect in a tight loop and keep stale config indefinitely.

### Changed (minor)

- **SSE first-frame rule (qfg-goi1.10.39).** The connected edge moved from
  the 200 headers into the stream parser, at the first complete keepalive
  block or validated config envelope. Only a connection that delivered a
  frame resets the reconnect backoff and cancels/disengages the fallback
  poller. Covered by supervisor contract Test 9 (`sse_first_frame_test.go`).

### Fixed (patch)

- **`OnConfigUpdate` no longer deadlocks when it calls the client
  (qfg-eefx).** The callback ran while the client held its internal
  install lock, so calling `Refresh()` from inside it blocked forever. On the
  first install that also stopped SSE and the fallback poller from starting,
  so config stayed frozen for the life of the process. The callback now runs
  after the lock is released, as `Options.OnConfigUpdate` documents. Calls
  stay serialized and in install order, and a panic in the callback is still
  recovered and logged. One visible difference: an install triggered from
  inside the callback (for example by its own `Refresh()`) is delivered after
  the callback returns, not nested inside it.

### Tests

- integration-test-data pin bumped to v2026.10.16.4 (`test.yaml`); the two
  `get_or_raise` init-timeout cases now target `http://192.0.2.1:1` and stay
  green.

## 1.7.0 - 2026-10-16

### Upgrade notes

- **Operator semantics (qfg-goi1.5.2):** these change who matches. A context
  version of `"2"` or `"2.0"` (common for mobile app versions) used to fail
  every semver rule and now compares as `2.0.0`. A numeric context value >=
  1e6 now matches a `["1234567"]`-style list, and a list holding an exponent
  string (`"1.234567e+06"`) stops matching. Pass dates to
  `PROP_BEFORE`/`PROP_AFTER` as epoch milliseconds or ISO 8601 / RFC 3339 with
  `Z` or a numeric offset (sdk-go already required this; date-only and
  offset-less strings never match in any Quonfig SDK).
- **Auth-failure rule (qfg-goi1.10.23):** retry cadence and log levels change
  after a rejected 401/403/404/410 fetch cycle; a revoked key logs one config
  ERROR.
- **Weighted-rollout hashing (qfg-goi1.9):** this changes rollout assignments
  once for affected users. A Go-evaluated user whose hash property is a
  whole-number float of 1e6 or more (for example a JSON-decoded numeric id)
  may move to a different weighted variant on upgrade. Frontend users
  (browser/mobile, evaluated by api-delivery) with numeric hash properties >=
  1e6 are re-bucketed once when api-delivery picks up this release.
  Integer-typed properties and values below 1e6 are unaffected.

### Changed (minor)

- **String operators use one canonical form for numbers and bools (R1,
  qfg-goi1.5.2).** `*_ONE_OF`, starts/ends-with, contains and
  hierarchical-match now render an integral `float64`/`float32` with
  |n| < 2^53 as plain digits (`1234567`, `5000000000`, `1`), never Go's `%v`
  exponent form (`1.234567e+06`); bools stay `"true"`/`"false"`. Every number
  that arrives through JSON is a `float64` (every browser/mobile context via
  api-delivery), so `is one of ["1234567"]` on a numeric id >= 1e6 never
  matched before. Non-integral numbers are unchanged (`1.5`).
- **Abbreviated semver versions are accepted (Q5, qfg-goi1.5.2).**
  `PROP_SEMVER_*` reads `"2"` as `2.0.0` and `"2.0"` as `2.0.0`, matching
  LaunchDarkly, Statsig and `qfg verify`. A `v` prefix (`"v2.0.0"`) stays
  invalid, and prerelease/build metadata still need the full `x.y.z` form.
  Pinned by integration-test-data v2026.10.16.1.

- **A rejected SDK key slows down instead of retrying at the normal cadence
  (auth-failure rule, qfg-goi1.10.23).** When a fallback-poll cycle (or a
  poll with `WithSSE(false)`) gets no 200/304 on any leg and the primary leg
  answered 401, 403, 404 or 410, the client enters an internal auth-failed
  regime: SSE is stopped, the fallback poller stops, and the client sends one
  fetch probe across every leg every 150-300s (uniform, no doubling, never
  giving up; with `WithSSE(false)` the wait is the larger of that and the poll
  interval). It logs one ERROR naming the status and host (never the key) on
  entry, DEBUG per probe, and one INFO on exit. The first probe that gets a
  valid 200 or a 304 on any leg installs it, leaves auth-failed and restarts
  SSE from its base backoff. `ConnectionState()` reports `disconnected` while
  auth-failed (never `falling_back`); there is no new state or getter. A
  primary 503 with a secondary 401, a 200 on any leg, or an SSE 401 on its own
  never enters; SSE behavior and its log lines before entry are unchanged.
  Pinned by supervisor Test 8 (integration-test-data v2026.10.16).

- **Non-confidential ENV_VAR-provided values report their resolved value in
  evaluation-summary telemetry (qfg-goi1.10.16).** Telemetry used to record
  the stored provided descriptor for every ENV_VAR value, so a
  non-confidential env value never reached the dashboard. A provided value is
  now redacted only when it is marked `confidential: true` (redaction over the
  stored descriptor, never the env contents, as before); otherwise
  `selectedValue` carries the resolved value like any ordinary value. Matches
  sdk-node.

- **Weighted-rollout hashing renders whole-number floats as plain digits
  (qfg-goi1.9).** When `hashByPropertyName` pointed at a numeric property
  whose value was a whole-number `float64`/`float32` of 1e6 or more, the hash
  input used Go's `%v` form (`1.234567e+06`), so the user landed in a
  different bucket than in sdk-node and sdk-ruby (`1234567`). Whole-number
  floats below 1e21 now hash as plain decimal digits (`-0` as `0`). Integers,
  strings, fractional floats and other values hash exactly as before.

### Fixed (patch)

- **The fallback poller re-engages after a recovered panic (qfg-goi1.10.14).**
  If a poll panicked while the Layer 2 fallback poller was engaged, the
  supervisor restarted the poller but it kept its engaged flag, so it never
  polled again for the rest of the SSE outage. A restarted poller now starts
  disengaged, logs a WARN, and re-engages as normal.

## 1.6.0 - 2026-10-09

### Fixed

- **Telemetry no longer keeps references to nested context values
  (qfg-goi1.2.4).** Recording a context for telemetry copied only the top
  level of each named context, so a nested `map[string]interface{}` or slice
  was still the caller's object when the background flush ran `json.Marshal`
  on it. A caller that wrote to that map after the call returned crashed the
  process with `fatal error: concurrent map iteration and map write`. Nested
  `map[string]interface{}`, `[]interface{}` and `[]string` values are now
  deep-copied at record time. Evaluation results are unchanged. What
  happens next depends on the context telemetry mode (qfg-goi1.2.44):
  - **No context telemetry** (`ContextTelemetryNone`, including with
    evaluation summaries on): context values are not converted at all, as in
    1.5.0.
  - **`shapes_only`:** each value is replaced by a stand-in of the same field
    type, so the shapes are exactly the ones 1.5.0 sent, for every kind of
    value. No value is copied, and no `MarshalJSON`/`MarshalText` runs, as in
    1.5.0.
  - **`periodic_example` (the default):** these values still reach both
    context shapes and example contexts, copied or rendered at record time:
    scalars and named scalar types, `time.Time`, arrays and slices of
    scalars (`[2]int`, `[]int`, `[]int64`, `[]byte`, `type IDs []int64`),
    and non-pointer `encoding.TextMarshaler` values such as `uuid.UUID` and
    `netip.Addr`, rendered the way `json.Marshal` renders them
    (`MarshalJSON` wins over `MarshalText` when a type has both, and a
    `MarshalJSON` that returns `null` is sent as null). A `uuid.UUID` key is
    what makes an example context reportable. **Left out, though 1.5.0 sent
    them:** every map type other than `map[string]interface{}`
    (`map[string]string` included), slices and arrays whose elements are not
    scalars (`[]map[string]interface{}`, `[][]int`, `[]uuid.UUID`), structs
    that are not TextMarshalers, and pointers (including pointers to
    TextMarshalers). **Now left out, where 1.5.0 failed the whole telemetry
    flush on them:** channels, funcs, and TextMarshalers whose
    `MarshalJSON`/`MarshalText` returns an error. A context value's
    `MarshalJSON`/`MarshalText` now runs on every evaluation that records
    the context, on the evaluating goroutine. In 1.5.0 it ran at flush time
    on the telemetry goroutine, once per example context kept. A marshaler
    that panics now panics in the evaluating call; in 1.5.0 the same panic
    at flush crashed the process from the telemetry goroutine.
  - **A context value that contains itself no longer crashes the process
    (qfg-goi1.2.46).** In `periodic_example` mode the deep copy above
    recursed into a self-referential `map[string]interface{}` or
    `[]interface{}` until `fatal error: stack overflow`, which no `recover`
    can catch. The copy now drops the edge that closes the cycle and keeps
    the rest of the value; the same value reached twice without a cycle is
    still copied both times. In 1.5.0 such a value failed the telemetry
    flush with a `json.Marshal` error instead. This regression was never
    released.
- **ENV_VAR coercion errors no longer contain the env var's value
  (qfg-goi1.2.4).** When an ENV_VAR-provided value could not be converted to
  the config's type, the error quoted the raw value twice: in the message and
  inside the wrapped parse error (`strconv.ParseInt: parsing "..."`, and the
  duration parser's message). Env vars often hold secrets, and this error
  reaches getter callers, logs and OpenFeature error events. The message now
  names the env var, the target type and the config key, plus a reason only
  (`invalid syntax`, `value out of range`, `not valid JSON`, `not a valid ISO
  8601 duration`). `errors.Is(err, ErrUnableToCoerce)` still holds.
- **The SSE connect now gives up on a peer that never sends response headers
  (qfg-goi1.2.4).** The stream's inactivity watchdog was armed only after
  response headers arrived, so a peer that accepted the connection and never
  answered (a half-open load balancer, a stuck proxy) wedged real-time updates
  until `Close`. The SSE transport now sets `ResponseHeaderTimeout` to 90s.
  It is not shorter because api-delivery sends headers with the first event,
  which on a cold workspace is the 30s heartbeat. It is a separate value from
  the stream's read timeout, not derived from it: latency adds to the wait
  for headers but not to the gaps between stream bytes, so a header timeout
  equal to the read timeout could stop a slow but live stream from ever
  connecting (qfg-d1o9).
- **A rejected SDK key on the SSE stream is logged at WARN (qfg-goi1.2.4).**
  A 401 or 403 from the stream endpoint was logged at Debug only, so a bad or
  revoked key was invisible at the default log level. The first 401/403 now
  logs one WARN (status and URL, never the key); repeats of the same status
  stay quiet until a successful connect re-arms it. Other non-200 statuses
  stay at Debug. Retry behavior is unchanged.
- **A panic in the `WithSSEStateCallback` callback no longer crashes the
  process (qfg-goi1.2.4).** The callback runs on an SDK goroutine with no
  `recover`, unlike `OnConfigUpdate`. Each call is now recovered and logged at
  ERROR with the panic value and stack, and later state edges are still
  delivered.
- **Config-fetch error bodies are capped at 1 KiB (qfg-goi1.2.4).** A non-200
  response body was read in full and embedded in the error that getters return
  (`unexpected status 401 from ...: <body>`), so a large proxy error page
  ended up in every getter error and log line. The body is now read through a
  1 KiB limit and trimmed of surrounding whitespace.
- **The zero value of `ContextSet` is usable (qfg-goi1.2.4).** `var cs
  quonfig.ContextSet; cs.WithNamedContextValues(...)` (or `SetNamedContext`)
  panicked with `assignment to entry in nil map`. Both writers now create the
  map on first use. `NewContextSet` is unchanged.

### Docs

- **README documents dev-context injection (qfg-goi1.2.4).** A new
  "Developer context (`qfg login`)" section says that `NewClient` reads the
  `qfg login` tokens file by default and adds `quonfig-user.email` to the
  global context, that this applies on any machine where someone ran
  `qfg login` (production jobs included), and how to turn it off
  (`WithQuonfigUserContext(false)` or `QUONFIG_DEV_CONTEXT=false`). Behavior
  is unchanged.

### Deprecated

- **`WithConfigFetchTimeout` (qfg-goi1.2.4).** It has had no effect since init
  and refresh moved to the hedged fetch: it set the deadline of the sequential
  fetch path, which nothing called (and which is now deleted, see Removed).
  Its godoc described a per-URL deadline that did not exist. It now carries a
  `Deprecated:` notice pointing at `WithConfigFetchHedgeAbort` (and
  `WithConfigFetchHedgeDelay`). The matching `Options.ConfigFetchTimeout` field
  and `DefaultConfigFetchTimeout` constant are marked deprecated too. All
  three stay, so existing code still compiles; staticcheck will flag uses
  (SA1019).

### Removed

- **Dead code (qfg-goi1.2.4).** Deleted the unused `internal/transport`
  package (nothing imported it; it still had the old store-ETag-before-decode
  bug and accounted for most `govulncheck` call traces) and the unexported
  sequential `runtimeTransport.FetchConfigs` path with its `fetchTimeout`
  field, whose only caller was a test. Init and refresh use the hedged fetch
  (qfg-7h5d.1.14). No exported API changes; `ConfigEvaluator` and
  `ValueResolver` stay exported until the next major.

### Tests

- **Chaos `server_metric(...)` is now SKIPPED with a reason, not a silent 0
  (qfg-goi1.1.1).** The harness used to stub every `server_metric` to 0, so
  `server_metric('quonfig_subscriber_lag_seconds') == 0` passed without
  checking anything (scenarios 01, 02, 04, 06, 07, 11). It now reports
  `SKIP` with the reason: api-delivery exports metrics via OTLP push only,
  there is no scrape endpoint in the rig, and server lag is covered by the
  staging drill qfg-47c2.19 and the `QuonfigSubscriberLagHigh` alert. In a
  compound expression (02) the skipped leaf is neutral and the other leaves
  are still enforced. Each chaos run ends with a "skipped expressions" tally.
  An `sdkMetric` name the probe does not implement now fails loudly instead of
  comparing against 0.
- **De-flaked `TestDataDirAutoReloadDebouncesBursts` (qfg-a595).** It wrote
  five non-atomic replaces 5ms apart against an 80ms debounce, so on a starved
  `-race` runner a descheduled writer could split the burst into two reloads
  (one of them reading a truncated file) and fail with "got 2 debounced
  callbacks, want 1". The test now stages the five versions in a hidden
  directory and renames them into place back to back (~1ms) against a 1s
  debounce. The exactly-one-callback assertion is unchanged; no SDK code
  changed.

### CI

- **Chaos workflows run at the unit ITD pin (qfg-goi1.1.1).** `chaos.yaml`
  moves from `v2026.05.13` and `failover-chaos.yaml` from `v2026.06.19.1` to
  `v2026.10.03`, the same tag `test.yaml` uses. Scenario 05-sse-down now holds
  `lastSuccessfulRefresh` freshness for 60s (qfg-e3ja).
- **Chaos run summaries record the api-delivery SHA.** api-delivery still
  tracks `main` on purpose (the nightly runs exist to catch its drift); both
  chaos workflows now write the resolved SHA and the ITD tag to the job
  summary.

## 1.5.0 - 2026-10-02

### Tests

- **Integration suite drives the public `Client` (qfg-2agi.31).** The
  generated `internal/fixtures` tests now call the typed getters,
  `FeatureIsOn`, `WithGlobalContext` / `WithContext` and the per-call context
  exactly as a customer does, and assert telemetry on the bytes the real
  client flushes on `Close()`. The test-only config loader, evaluator
  (`internal/eval`) and resolver (`internal/resolver`, with its duplicate
  error sentinels) are deleted. A planted bug in the duration getter,
  `FeatureIsOn`, default handling, `WithGlobalContext`, the telemetry reason
  rule, confidential redaction or error propagation now fails the suite. No
  behaviour change.
- **Pin the context-merge rule (qfg-2agi.38).** New tests with disjoint
  attributes in the same named context prove that a newer tier's named
  context replaces the whole same-named context and that contexts it does not
  name survive: global + per-call, global + `WithContext`, nested
  `WithContext`, and the dev `quonfig-user` context merged under a customer
  `WithGlobalContext`. No behaviour change.
- **Integration-test DURATION cases now go through the public
  `Client.GetDurationValue` (qfg-2agi.4).** The fixtures harness used to
  parse the raw resolved string with a test-only copy of the parser and
  allowed +/-1ms, so a green corpus said nothing about the getter customers
  call. Each case now calls `GetDurationValue` and compares the returned
  `time.Duration` exactly against the expected milliseconds.

### Fixed

- **Example contexts without a key are no longer reported (qfg-2agi.31
  review fix).** A context set where no context has a non-empty `key` or
  `trackingId` is now dropped by the example-context telemetry aggregator,
  matching sdk-node. It used to be sent in `example_contexts`.
- **Example contexts identified only by `trackingId` are no longer collapsed
  into one.** The example-context dedup and once-per-hour rate-limit key now
  uses each context's `key`, falling back to `trackingId` (sdk-node's
  `key ?? trackingId`). Context sets that differed only by `trackingId` used
  to share one bucket per context name, so only the first was reported.
- **ENV_VAR-provided `string_list`, `json` and `duration` values now coerce
  to their type (qfg-2agi.21).** A `string_list` variable is split on commas
  with each item trimmed (`"a, b,c"` -> `["a","b","c"]`; an empty variable is
  an empty list); `GetStringSliceValue` used to return `nil`. A `json`
  variable is parsed; `GetJSONValue` used to return the raw string. An
  unparseable `json` variable or a `duration` variable outside the grammar
  now fails resolution with `ErrUnableToCoerce` (absent value, `ok=false`),
  like an uncoercible `int`, `double` or `bool`.
- **Duration parsing now follows the shared Quonfig grammar exactly
  (qfg-2agi.13).** `ParseISO8601Duration` accepts only
  `P[nD][T[nH][nM][n[.fff]S]]`: at least one component, no dangling `T`, a
  fraction only on seconds (at most 9 digits), ASCII digits, and a magnitude
  of at most `P36500D`. It used to accept `PT` (as 0), `P1DT`, years, months
  and weeks, out-of-order and repeated units, `.5`/`5.`, trailing junk after
  a number (`P1.2.3D` == `P1.2D`), and overflowed silently past ~292 years.
  Fractional seconds now use exact decimal arithmetic rounded half up to
  whole milliseconds instead of float math.
- **`GetDurationValue` reports a malformed duration as absent with a
  coercion error (qfg-2agi.13).** A stored or ENV_VAR-provided value outside
  the grammar now returns `(0, false, err)` with `errors.Is(err,
  ErrUnableToCoerce)`, instead of `ok=true` with an untyped parse error (or,
  for values like `PT0.5H` and `P1DT`, a silently accepted value).
- **Datadir auto-reload no longer drops a key when one config file is
  malformed (qfg-9dxb.10).** A truncated or invalid file used to be skipped
  while the rest of the reload was installed, so that key silently fell back
  to code defaults and `OnConfigUpdate` fired. Now any unreadable file
  rejects the whole reload: the SDK logs a warning and keeps serving the
  previous envelope, as the README promises. At startup a bad file is still
  skipped so the client can boot, but it is now logged instead of dropped
  silently.
- **`Close()` during the initial fetch no longer leaks background workers
  (qfg-9dxb.10).** The supervisor and fallback poller started after the
  fetch returned and kept polling with the SDK key forever. They now see the
  client is closed and never start. This also fixes a data race between
  `Close()` and startup.

## 1.4.0 - 2026-09-28

### Changed

- **Behavior change: a weighted rollout that hashes on a property missing
  from the context now hashes an empty value (qfg-9dxb.8).** Every caller
  without a value for the property gets the same variant for that flag, the
  same one a caller with the property set to `""` gets. This covers a call
  with no context, a context without the named context (for example no
  `user`), a named context without the property, and a property set to nil.
  Before, a caller with no value got a random variant on every evaluation, so
  the same caller could see a different value on every call. A caller whose
  property was set to nil already got a fixed variant in 1.3.0. That variant
  may now change to a different one, once, when you upgrade. A variant with
  weight 0 is not served to these callers. The reason stays `SPLIT`, and `EvaluateDetails` adds
  `hashPropertyMissing: true` to `FlagMetadata` only when the property is
  missing (not when it is present and empty). The SDK logs one warning per
  flag per client. When the property is present, every user lands in the
  same variant as in 1.3.0. A rollout with no hash property configured still
  picks a random variant on every evaluation, unchanged.

### Added

- **Example contexts are sent at most once per hour per context
  (qfg-cg1e).** With the default `periodic_example` context telemetry, the
  Go SDK used to re-send every distinct context it saw in every 60-second
  window, so a busy service sent up to 60 times more example-context data
  than the other Quonfig server SDKs. Now each context is sent once and not
  again for an hour, matching those SDKs, so example-context telemetry
  volume drops. The SDK remembers up to 100,000 recently sent contexts for
  this; set the limit with the new `WithTelemetryMaxExampleContextsSeen`
  option. When the limit is full, a new context is not remembered and is
  picked up on a later evaluation once older entries expire. Evaluations and
  targeting are not affected.

### Fixed

- **A stream that connects and drops at once no longer leaves the SDK
  believing it is connected.** SSE connected/disconnected changes were
  delivered on separate goroutines, so "disconnected" could arrive before
  "connected". The SDK then reported `ConnectionState()` as `connected`, the
  fallback poller never started, and config stopped updating for the whole
  outage. Changes are now delivered in order, still off the stream reader,
  including to a `WithSSEStateCallback` callback. A slow or blocked
  `WithSSEStateCallback` callback can no longer delay the SDK's own failover
  to polling: `ConnectionState()` and the fallback poller update without
  waiting for it.
- **Concurrent percentage-rollout evaluation no longer races or panics
  (qfg-9dxb.1).** A weighted rollout that picks a random variant shared one
  unsynchronized `*rand.Rand` across every goroutine. Under concurrent `Get*`
  calls this was a data race that could panic with `index out of range [-1]`
  and crash the process. The random source is now mutex-guarded. After this
  release, only a rollout with no `hashByPropertyName` configured picks a
  random variant, and the fix covers that path.
- **A panic during evaluation no longer crashes the process (qfg-9dxb.1).**
  Every `Get*`/`EvaluateKey`/`EvaluateDetails` call now recovers a panic raised
  while evaluating a config, logs it at ERROR with a stack trace, and returns
  the caller's default with an error (`Reason: ERROR`, `ErrorCode: GENERAL`).
- **Malformed config no longer crashes the process (qfg-9dxb.4).** Three
  inputs used to kill every process evaluating the affected key: an `IN_SEG`
  reference cycle (a segment that is, directly or via A->B->A, in itself)
  and a `decryptWith` cycle each recursed into an unrecoverable
  `fatal error: stack overflow`, and ciphertext shorter than the 16-byte GCM
  tag panicked with a slice-bounds error. A segment cycle now evaluates like a
  missing segment (`IN_SEG` false, `NOT_IN_SEG` true); a `decryptWith` cycle
  and short ciphertext / empty IV return `ErrUnableToDecrypt`.
- **Fallback poller now engages when SSE never connects, and immediately when
  SSE is disabled (qfg-9dxb.2).** Before, the Layer 2 poller armed its 120s
  engage timer only on a connected-to-disconnected edge. A stream that never
  connected (primary outage at app start, a proxy that breaks streaming) or
  `WithSSE(false)` left config frozen at the init snapshot and
  `ConnectionState()` stuck at `initializing`. The timer is now armed when the
  poller starts, and with `WithSSE(false)` the poller engages at once, as the
  `WithSSE` doc already promised: the SDK polls every 60 seconds (the default
  interval) from startup, and `ConnectionState()` reports `falling_back`
  while it polls.
- **A non-envelope response no longer wipes the config (qfg-9dxb.3).** A 200
  (or SSE event) whose body is not a config envelope, such as `{}` or a
  proxy's `{"error":...}`, used to install as an empty config and every key
  fell back to its default. A payload now needs a `meta` object with a
  non-empty `version`. Over HTTP a failed check counts as a leg error, so the
  hedge and failover run as they would for a 5xx, and the response's ETag is
  stored only after the body passes. An invalid SSE event is dropped, the same
  way malformed JSON is. A payload with a version but no generation still
  installs on a client that has never received a real generation.
- **A generation-0 payload no longer replaces the config of a client that
  holds a real generation, and `HeldGeneration()` never goes backward
  (qfg-9dxb.3, qfg-9dxb.9).** Once the SDK has config with a real generation,
  it ignores a payload without one (sent only by a damaged server). It keeps
  its current config until a normal update arrives. Before, it installed such
  a payload, so it could briefly move back to old config, and
  `HeldGeneration()` dropped to 0, which let the next older snapshot move it
  further back. A client that has never received a real generation still
  installs every such payload. The ignored payload is not counted as
  `guardRejected`.
- **An SSE event larger than 4 MiB no longer causes a reconnect storm or
  frozen config (qfg-9dxb.6).** Before, once a workspace's config payload
  grew past 4 MiB, the SDK silently dropped it, reconnected about three
  times per second, and kept reporting the stream as connected, so the
  fallback poller never took over and config stopped updating. Now the SDK
  logs a WARN, backs off between reconnects as it does for any failed
  connection, reports the stream as disconnected, and the fallback poller
  keeps config current over HTTP. When a normal-size event arrives again,
  streaming resumes.
- **One malformed config no longer blocks the whole workspace
  (qfg-9dxb.6).** Before, if any single config held a value the SDK could
  not decode (for example a `json` value saved as a string, or an `int` of
  `"12a"`), the SDK rejected the entire payload: a new process failed to
  initialize, and running processes stopped receiving updates, with no log on
  the streaming path. Now the SDK skips just that config, logs a WARN naming
  its key, and loads everything else. The warning names the key but never
  prints the value. The skipped key behaves as not found (your default is
  returned) until a decodable version is published. If every config in a
  payload fails to decode, the payload is still rejected as a whole, so it
  can never wipe your config.
- **Changing a list or JSON value you got from the SDK no longer changes
  config for the rest of your process (qfg-9dxb.6).** `GetStringSliceValue`,
  `GetJSONValue`, `EvaluateKey` and `EvaluateDetails` used to return the
  SDK's own copy of list and JSON-object values. If your code changed the
  result (for example sorted a list or added a key to a map), every later
  read in the process saw the change, and two goroutines changing a map at
  the same time could crash the process with `concurrent map writes`. Each
  call now returns its own copy, which you are free to change. Scalar values
  are unaffected. Each call copies the value; for large JSON values read per
  request, keep the result instead of calling repeatedly.

## 1.3.0 - 2026-09-25

### Changed

- **Telemetry transport policy (qfg-y8je.6).** The telemetry POST deadline goes
  from 30s to 15s, and it now rides the request context, so a client passed via
  `WithHTTPClient` (which used to replace the 30s timeout entirely) can no longer
  remove it. The SDK's own telemetry client adds a 5s connect/TLS timeout. The
  5x immediate retry with exponential backoff (which also retried 4xx) is
  removed: a failed batch is kept byte-for-byte and resent (no merging, so the
  server dedups a resend of a batch that did land). Resends happen no sooner
  than 30s after a failure and honor `Retry-After` up to 10 min. The retained
  queue is capped at 5 batches / 2MB / 5 min (oldest dropped; a batch larger
  than the byte cap is never kept). At most one POST is in flight.
  401/403/404 disable telemetry for the process with one ERROR; any other 4xx
  drops that batch with one ERROR.
- **Telemetry now logs, through `WithLogger`.** Before, the telemetry package
  had no logger and every failure was invisible. Now: a failed POST logs at
  debug, one WARN when data is actually dropped (then a summary at most every
  10 min), one INFO on recovery, one ERROR on an auth failure.
- **`Close()`** sends the live telemetry window once with a 5s deadline and does
  not resend kept batches; it returns within that deadline even if the
  endpoint hangs (before: up to 5 attempts of up to 30s each, with backoff).
- **Memory caps:** evaluation-summary counters, context-shape fields and example
  contexts are each capped at 10,000 per window (before: uncapped). Counters
  already present keep counting at the cap; new keys beyond it are dropped.

### Added

- New options (all optional; zero values in `Options` mean the default):
  `WithTelemetryTimeout` (15s), `WithTelemetryConnectTimeout` (5s),
  `WithTelemetryMaxRetainedBatches` (5), `WithTelemetryMaxRetainedBytes`
  (2097152), `WithTelemetryMaxRetainedAge` (5 min),
  `WithTelemetryMaxEvaluationSummaries` (10000),
  `WithTelemetryMaxContextShapeFields` (10000),
  `WithTelemetryMaxExampleContexts` (10000), the matching `Options` fields and
  `DefaultTelemetry*` constants.

Unchanged: the flush interval (`WithTelemetrySyncInterval`, 60s) and the
`ContextTelemetryMode` default (`ContextTelemetryPeriodicExample`). No wire
change, no removed or changed public API, no new dependencies.

## 1.2.2 - 2026-09-14

### Fixed

- **Only a STRICTLY older payload counts as `guardRejected` telemetry
  (qfg-rr5b, qfg-alnb).** The reject-older ordering guard drops any snapshot
  that does not advance the held generation, and every drop was reported as
  `guardRejected` on the failover telemetry event. But two server behaviours
  legitimately re-deliver the envelope the client already holds, at the SAME
  generation: api-delivery re-sends the current envelope on every SSE connect,
  and a config poll whose per-leg ETag slot is cold (a fresh transport, a
  reconnect, the fallback poller's engage-time fetch) answers a full 200
  instead of a 304. Counting those made `guardRejected` non-zero for perfectly
  healthy clients, polluting the `sdk_failover` signal where the field is
  supposed to mean "a leg tried to move us backwards". An equal-generation
  re-delivery is now a silent no-op on both install paths (HTTP fetch and SSE):
  still not installed, still advancing `LastSuccessfulRefresh` exactly where it
  did before, but no longer counted. A strictly older payload is still counted,
  and the `generation <= 0` unversioned carve-out (such a snapshot installs and
  is never a rejection) is unchanged.

  **Reading the field: `guardRejected` reports LOWER numbers on 1.2.2 than on
  1.2.1 for the same traffic** — a steady-state client that previously reported
  one or more per SSE reconnect and per cold-ETag poll now reports zero. That
  is the fix, not a regression: the drop is the equal-generation re-deliveries
  leaving the count. Nothing else changed — no wire, ClickHouse, or dashboard
  change, no public API change, no new dependencies. Decided cross-SDK
  (2026-09-11) and shipping in all six backend SDKs; sdk-ruby 1.4.1 and
  sdk-python 1.4.1 shipped the same narrowing.

## 1.2.1 - 2026-08-11

### Fixed

- **Telemetry is no longer submitted without an SDK key (qfg-j001).**
  `Options.TelemetryEnabled()` gated only on the telemetry URL and the
  collector switches, never on `APIKey`, so a client with no SDK key still
  started the submitter. On the open-source / no-account path — a datadir-only
  client, which needs no key — every flush POSTed to the telemetry endpoint
  with `Authorization: Basic base64("1:")`, an unauthenticated request the
  backend rejects and the submitter then retries with backoff. The gate now
  keys off SDK-key presence rather than off the mode, matching sdk-node.
  A datadir client **with** a key still emits exactly as before (the dogfood
  path used by app-quonfig and api-telemetry is unaffected), and telemetry
  from any keyed client is unchanged.

## 1.2.0 - 2026-07-08

### Added

- **Warning when an explicit `WithAPIURLs` disables failover (qfg-41nh.26).**
  The default (and every `QUONFIG_DOMAIN`-derived) API-URL list carries a
  primary and a secondary leg, and the SDK hedges/fails over between them. An
  explicit `WithAPIURLs` with a single entry silently dropped the secondary;
  the SDK now logs a one-line WARN at init pointing the caller at the fix (pass
  both a primary and a secondary URL). Behavior is otherwise unchanged; no new
  dependencies. New README section documents the `QUONFIG_DOMAIN` derivation
  and the failover model.
- **Failover telemetry emission (qfg-41nh.18).** The SDK now emits a
  per-flush-window `failover` telemetry event carrying failover-behavior
  counters — hedge-fired, guard-rejected, and resolved-from
  (primary/secondary) — on the existing telemetry wire, so failover dashboards
  (qfg-41nh.19) can be built. Additive and opt-out-respecting: the counters ride
  any already-enabled telemetry stream, a healthy steady-state client emits
  nothing (every counter zero, no event sent), and an older api-telemetry
  silently ignores the new event. No new dependencies.

## 1.1.1 - 2026-07-03

### Fixed

- **`LastSuccessfulRefresh` now advances on every successful refresh, not only
  on installs (qfg-41nh.11).** A fetch that completes successfully at the HTTP
  layer — 304 Not Modified, or a 200 whose payload the ordering guard rejects
  as equal-or-older — now stamps the refresh time, as does a
  received-and-processed SSE message that was a guard no-op. Previously a
  healthy long-lived client parked on 304s under-reported liveness: the stamp
  froze even though every fetch succeeded. Transport errors still never stamp.
  Two smaller corrections ride along: the initial config fetch now stamps (it
  previously ran before the internal supervisor existed and the stamp was
  lost), and datadir loads/reloads now stamp (any install counts). Additive,
  backward-compatible: the getter's signature and zero-value-before-first-
  refresh contract are unchanged.

## 1.1.0 - 2026-07-01

### Changed

- **Install-guard carve-out for unversioned snapshots (qfg-7h5d.1.16).** A
  delivery payload whose `generation` is absent or `<= 0` (e.g. from a server
  that predates the generation watermark) is installed by an established client
  rather than rejected as older. Defensive back-compat guard — with servers
  that emit true generations it never triggers.
- **HTTP config-fetch now uses a parallel-failover hedge (qfg-7h5d.1.14).** The
  init/refresh fetch fires the primary URL first and, only if it is slow (past a
  hedge delay) or errors, _also_ fires the secondary in parallel — it no longer
  walks the URLs strictly sequentially. Whatever arrives is installed by
  watermark-max (higher `Meta.generation` wins; a late older payload never
  regresses an established client; a late newer payload heals forward). A fast
  healthy primary answers inside the hedge delay, so the secondary stays a cold
  standby and a healthy system adds zero secondary load. The SSE stream is
  untouched and still never fails over.
- Backward-compatible behavioral notes (no promised contract is broken):
  - `ResolvedFrom()` may now return `"primary"` in a both-legs-healthy topology
    where a 1.0.0 client could return `"secondary"`, because the secondary is no
    longer contacted when the primary answers quickly.
  - `OnConfigUpdate` may fire one extra time shortly after `ready()` when a slow
    but newer primary heals forward past the secondary's seed.
  - ETags are now tracked per leg (each URL has its own `If-None-Match` state);
    this fixes a latent cross-leg 304 masking when both legs are read.

### Added

- **`WithConfigFetchHedgeDelay(d)`** — how long the hedge waits for the primary
  before also firing the secondary in parallel (default ~2s). A primary that
  answers within this delay means the secondary is never contacted.
- **`WithConfigFetchHedgeAbort(d)`** — per-leg hard-abort on the hedged path
  (default ~6s). Must exceed the slow-but-alive primary latency you want to heal
  forward from and be `< InitTimeout` (a construction-time warning fires if
  `InitTimeout <= ` this value). `WithConfigFetchTimeout` is unchanged and keeps
  governing the sequential fetch path.

## 1.0.0 - 2026-06-06

### Changed

- **Stable 1.0.0 release.** The Quonfig Go SDK is now declared stable. No API or
  behavior changes from 0.0.29 — this is a coordinated 1.0.0 version stamp across
  the entire Quonfig SDK family.

## 0.0.29 - 2026-06-02

### Changed

- **Dev-context injection is now default-on (qfg-bw7g.3).** `EnableQuonfigUserContext`
  is now a `*bool` tri-state (`nil` = unset). When left unset it defaults to **on**,
  gated solely by the presence of `~/.quonfig/tokens.json`; the loader no-ops without
  that file, so this stays inert in production. Precedence: explicit
  `WithQuonfigUserContext` pointer ?? `QUONFIG_DEV_CONTEXT` env (`true`/`false`) ??
  `true`. Pass `WithQuonfigUserContext(false)` or set `QUONFIG_DEV_CONTEXT=false` to
  opt out. Replaces the prior `applyDevContextEnvOverride` helper.

## 0.0.28 - 2026-05-30

### Changed

- **BREAKING: rename `WithAPIKey` → `WithSdkKey` (qfg-ujcq).** The functional
  option that sets the SDK key is now `WithSdkKey`, matching the naming used by
  every other Quonfig SDK (`sdkKey` / `sdk_key` / `.sdkKey()`) and the
  documentation. `WithAPIKey` has been removed — update call sites from
  `quonfig.WithAPIKey(key)` to `quonfig.WithSdkKey(key)`. The error message on
  an empty key is now "SDK key must not be empty". No behavior change: the same
  `QUONFIG_BACKEND_SDK_KEY` env var is still auto-loaded when no explicit key is
  passed.

## 0.0.27 - 2026-05-29

### Changed

- **Warn when an environment pin is set in delivery mode (qfg-pinh).** In
  delivery (SDK-key) mode the active environment is determined by the SDK key
  on the server, so a `WithEnvironment` / `QUONFIG_ENVIRONMENT` pin is ignored.
  Previously this was silently dropped; `NewClient` now emits a one-time WARN
  at init. Datadir mode (which honors the pin) stays quiet, as does delivery
  mode with no pin. No evaluation behavior change.

### Fixed

- **Report `SPLIT` for a weighted value landing in bucket 0 (qfg-hknp).**
  Reason detection used `WeightedValueIndex > 0`, but the index is a plain
  0-based bucket index defaulting to 0, so a weighted value resolving to bucket
  0 (~half of users on a 50/50 split) was mis-reported as `STATIC`. An explicit
  `IsWeighted` signal now drives the reason; `WeightedValueIndex` stays 0-based
  so telemetry is unchanged.

## 0.0.26 - 2026-05-28

### Removed

- **`WithRefreshInterval` deleted (qfg-85wm).** The deprecated functional
  option (a thin shim over `WithFallbackPoll(true, d)` that also logged a
  one-shot deprecation warning) is gone ahead of v1.0.0. Callers must migrate
  to `WithFallbackPoll(enabled, interval)`; the migration is mechanical
  (`WithRefreshInterval(d)` → `WithFallbackPoll(true, d)`,
  `WithRefreshInterval(0)` → `WithFallbackPoll(false, 0)`). See
  `project/plans/sdk-1.0-unification.md` Section 1.

### Changed

- **Layer 2 fallback polling is now ON by default (qfg-wb2n).** A
  `NewClient()` with no explicit `WithFallbackPoll(...)` engages the poller
  on a 60s interval once SSE has been disconnected past the 120s threshold,
  matching sdk-node/python/ruby/java. Previously sdk-go was the family
  outlier — an SSE-only deployment that lost the stream went silently stale.
  The `WithFallbackPoll(enabled, interval)` signature is unchanged; pass
  `WithFallbackPoll(false, 0)` to opt out. See
  `project/plans/sdk-1.0-unification.md` Section 1.
- **Context telemetry wire value renamed `"shapes"` → `"shapes_only"`
  (qfg-6svs).** `ContextTelemetryShapes` now serializes as `"shapes_only"`,
  the value the SDK family agreed on. `WithContextTelemetryMode` still accepts
  the legacy `"shapes"` literal as a deprecated alias for one minor cycle and
  normalizes it to the canonical mode. See
  `project/plans/sdk-1.0-unification.md` Section 1.

## 0.0.25 - 2026-05-21

CI, test, and dependency only — no SDK runtime or public API changes. Cut to
keep the cross-SDK version matrix aligned.

### Changed

- **CI: `actions/upload-artifact` 4.6.2 → 7.0.1 (#8).** Dependabot bump of the
  GitHub Actions artifact-upload action used by the workflows.
- **Integration tests pinned to `integration-test-data` v2026.05.20 (#10).**
  Bumped the pinned shared-test-data tag and added a guard against stale
  generated tests so the suite only moves when scenarios are deliberately
  rev'd.

### Internal

- Added the generated `datadir_value_type` integration test covering datadir
  int/double value-type coercion (qfg-bwwj).

## 0.0.24 - 2026-05-19

### Added

- **Opt-in datadir auto-reload (qfg-mol-34b).** New `WithDataDirAutoReload(bool)`
  and `WithDataDirAutoReloadDebounce(time.Duration)` options enable filesystem
  watching for the configured `DataDir`. When enabled, the SDK debounces
  filesystem-event bursts (default 200ms) via fsnotify, re-reads the workspace
  via `loadWorkspaceEnvelope`, parses-then-swaps the envelope on success, and
  fires the existing `OnConfigUpdate` callback. Default off. Read-only
  filesystems, missing directories, and other registration failures are
  logged and the SDK continues without auto-reload rather than panicking.
  Symlinked datadirs are resolved at start via `filepath.EvalSymlinks`. New
  dependency: `github.com/fsnotify/fsnotify v1.10.1`.

### Documentation

- **README + godoc for auto-reload (qfg-zx3y.2).** README gains a "Datadir
  mode: auto-reload on file changes" section covering opt-in, when (not) to
  enable, the parse-then-swap / debounce / symlink / graceful-degrade /
  shutdown contract, and a debounce-tuning snippet. Godoc on
  `WithDataDirAutoReload` and `WithDataDirAutoReloadDebounce` expanded to
  surface the same contract via `go doc`. Cross-link to
  docs.quonfig.com/docs/how-tos/open-source-local.

## 0.0.23 - 2026-05-14

CI and release-infrastructure only — no SDK runtime or public API changes.

### Changed

- **Chaos harness wired as a release gate (qfg-47c2.4, qfg-f26e).** The
  cross-SDK chaos harness (toxiproxy + `integration-test-data/chaos`
  scenarios) now runs on every push to `main`, every PR, and on tags via a
  new `chaos.yaml` workflow. `integration-test-data` is pinned to
  `v2026.05.13` so the gate only moves when scenarios are deliberately
  rev'd.
- **Chaos workflow no longer hard-fails on Dependabot PRs.** Dependabot runs
  have no access to repo Actions secrets, so the private `api-delivery`
  checkout (which needs `QUONFIG_REPO_TOKEN`) used to fail the chaos job for
  every dependency-bump PR. The harness steps are now gated on a
  `HAS_REPO_TOKEN` job env var and skipped cleanly when the token is absent;
  the full harness still runs on `main`, tags, and normal PRs.
- **CI action bumps:** `actions/checkout` 4.3.1 → 6.0.2 (#4),
  `golangci/golangci-lint-action` 8.0.0 → 9.2.0 (#3), `actions/setup-go`
  5.6.0 → 6.4.0 (#2).

### Fixed

- Satisfied `errcheck` on `resp.Body.Close` in the SSE TLS ALPN test.

## 0.0.22 - 2026-05-13

### Fixed

- **SSE no longer silently fails against h2-preferring TLS edges (qfg-hpqj).**
  The SSE socket's "force HTTP/1.1" transport setup was incomplete: setting
  `TLSNextProto` to an empty map disabled Go's automatic h2 RoundTripper
  dispatch but did NOT remove `"h2"` from the TLS ALPN advertisement. Against
  Fly's TLS edge (staging and production), which prefers h2, every
  `connectOnce` attempt landed on h2, received raw HTTP/2 frames on a socket
  the transport parsed as HTTP/1, and errored with
  `malformed HTTP response "\x00\x00\x18\x04..."` — silently, since the
  failure path didn't log. The bug was latent in production because all
  existing consumers use `WithFallbackPoll` or the legacy
  `WithRefreshInterval`; SSE-only callers (the new synthetic monitor) hung
  in `ConnectionState() = "initializing"` indefinitely. Fix pins
  `TLSClientConfig.NextProtos = ["http/1.1"]` so ALPN offers only http/1.1.

### Changed

- `connectOnce` now logs `quonfig: SSE connect failed` (and the non-200
  variant) at debug level with the URL and error. Previously failures were
  silent — the qfg-hpqj investigation lost ~30 minutes to that gap.

## 0.0.21 - 2026-05-11

### Changed

- **Polling is now fallback-only, not parallel.** Prior to this release,
  `WithRefreshInterval(d)` ran a background HTTP poll loop in PARALLEL with
  the SSE stream — every interval, regardless of stream health. After this
  release, the new Layer 2 fallback poller is **idle while SSE is connected**
  and only engages after the SSE stream has been disconnected for ≥120s
  (`DefaultFallbackPollThreshold`). Once SSE recovers the poller disengages.
  Net effect: outbound HTTP traffic drops to near-zero in the happy path,
  but freshness during sustained outages is preserved by the fallback path
  (qfg-47c2.20).
- Alpha-phase behavior change — see
  `project/plans/sdk-hardening-and-verification.md` "Phase 3 — Layer 2
  fallback standardization". No semver hold (0.0.x).
- **Example-context telemetry values are now emitted unwrapped on the wire.**
  Previously sdk-go wrapped every property value with a type tag
  (`{"string":"..."}`, `{"int":N}`, etc.) — diverging from sdk-node,
  sdk-ruby, sdk-python, and sdk-javascript, all of which emit `values` as a
  flat map. The wrap broke the search-context UI's property rendering (showed
  as `[object Object]`) and zeroed out the ClickHouse `context_key` column.
  sdk-go now emits `values` as a plain JSON map of property → value, matching
  every other Quonfig SDK (qfg-gcug).

### Added

- `WithFallbackPoll(enabled bool, interval time.Duration)` option — the
  new way to configure Layer 2 polling. Disabled by default; opt in if you
  want the SDK to keep refreshing configs during sustained SSE outages.
- `Client.ConnectionState()` — returns the customer-visible transport state
  (`initializing` | `connected` | `disconnected` | `falling_back`).
- `Client.FallbackPollerActive()` — true while Layer 2 is engaged.
- `Client.LastSuccessfulRefresh()` — wall-clock time of the most recent
  successful config install from any path.
- Startup log line "quonfig: polling configuration" announcing the chosen
  Layer 1/Layer 2 mode and intervals, so deployers can see the new
  fallback-only behavior at boot.
- Internal supervisor pattern: single goroutine per `Client` owning Layer 1
  (SSE) and Layer 2 (fallback poller) workers under `defer recover()`, with
  exponential-backoff restart (500ms → 30s cap) and a new
  `quonfig_sdk_worker_restart_total{layer="<n>",reason="..."}` counter.
  `ConnectionState()`, `FallbackPollerActive()`, and
  `LastSuccessfulRefresh()` are read out of the supervisor (qfg-47c2.17).
- Customer-facing `README.md` documenting `ConnectionState()` /
  `LastSuccessfulRefresh()`, with explicit do-not-wire-into-k8s-liveness
  guidance and rationale for why no binary `Healthy()` primitive is
  exposed (qfg-47c2.22).

### Fixed

- **SSE silent-stall detection.** Added a 90s SSE read deadline (3× the 30s
  server heartbeat), implemented as a `time.AfterFunc` watchdog reset on
  every successful body read; on fire it cancels the per-attempt request
  context and the reconnect path takes over. Also forces HTTP/1.1 on the
  default SSE transport so chaos-test toxiproxy (TCP-only) can observe
  stream stalls. Previously the SDK could serve stale flags forever after a
  NAT timeout or LB half-close, with no log or metric (qfg-47c2.10).
- **Panic in user `OnEnvelope` callback no longer freezes the SDK.** The
  callback invocation is now wrapped in `defer/recover`; on panic the SDK
  logs at ERROR, increments
  `quonfig_sdk_worker_restart_total{layer="1",reason="callback_panic"}`,
  and keeps the SSE loop alive (qfg-47c2.11).
- **`workspace_loader` no longer walks the `schemas/` subdirectory.** The
  datadir loader previously read JSON Schema docs as empty-Key
  `workspaceConfig` rows into the in-memory store. `schemas/` is now
  excluded, matching api-delivery (qfg-uzsl) and sdk-java; empty-Key
  configs are also rejected as defense-in-depth (qfg-r60g).

### Deprecated

- `WithRefreshInterval(d)` — preserved as a thin shim over
  `WithFallbackPoll(true, d)`. A one-shot warning is logged at `NewClient`
  time. Callers should migrate to `WithFallbackPoll` to make the
  fallback-only semantic explicit.

### Internal

- Cross-SDK chaos test harness wired into sdk-go's test runner. Build-tag-
  gated (`go test -tags chaos -run TestChaos`); drives the shared
  `integration-test-data/chaos/` scenarios via toxiproxy. The red-baseline
  scenarios 2 (silent stall), 5 (SSE down), 7 (half-open), and 9 (flapping)
  captured at PR time are all green after the B4/B5 fixes above
  (qfg-47c2.4).

## 0.0.20 - 2026-05-10

### Added

- Public `EvaluationDetails` struct and `Client.EvaluateDetails(key, ctx)` API
  for OpenFeature-shaped evaluation results: `Value`, `Reason`, `ErrorCode`
  (typed enum), `ErrorMessage`, `Variant`, and `FlagMetadata` (qfg-zbz7).
- Typed `ErrorCode` enum with values `FLAG_NOT_FOUND`, `TYPE_MISMATCH`,
  `PROVIDER_NOT_READY`, and `GENERAL`. ErrorCode is set at the actual error
  site in the SDK so consumers (notably openfeature-go) no longer need to
  pattern-match error message text to infer OpenFeature error codes.
- `Variant` and `FlagMetadata` (with `configId`, `configType`, `environment`,
  `ruleIndex`, `weightedValueIndex` keys, camelCase per the cross-SDK spec)
  populated on every `EvaluationDetails`.

### Backward compatibility

- `EvaluateKey(key, ctx)` retains its `(*Value, EvalReason, bool, error)`
  signature and existing semantics (missing flag still returns
  `(nil, ReasonDefault, false, ErrNotFound)` so `errors.Is(err, ErrNotFound)`
  keeps working). New code should prefer `EvaluateDetails`.

## v0.0.19 — 2026-05-07

### Added

- Targeting operators `IS_PRESENT` and `IS_NOT_PRESENT` (qfg-7jnb.4). The
  operators take only `propertyName` (no `valueToMatch`) and resolve the
  (possibly dotted) path against the merged context. A property is "present"
  iff the path resolves AND the resolved value is non-nil; empty string `""`,
  `0`, and `false` are intentionally treated as present. Missing intermediate
  keys in nested context maps count as not present. `IS_NOT_PRESENT` is the
  negation. Required for parity with the other Quonfig SDKs and for
  api-delivery, which embeds this evalcore.
