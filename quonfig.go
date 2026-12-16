// Package quonfig provides a client for fetching configuration and feature flags from the Quonfig API.
package quonfig

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"sync"
	"time"

	"github.com/quonfig/sdk-go/v3/internal/qf1"
	"github.com/quonfig/sdk-go/v3/internal/version"
)

// ErrNotFound is returned when a config key does not exist.
var ErrNotFound = errors.New("config not found")

// ErrInitializationTimeout matches the *InitError NewClient returns when the
// delivery legs hung until InitTimeout (Reason InitErrorTimeout).
var ErrInitializationTimeout = errors.New("initialization_timeout")

// ErrMissingEnvVar is returned when an ENV_VAR-provided config references a missing environment variable.
var ErrMissingEnvVar = errors.New("missing_env_var")

// ErrUnableToCoerce is returned when an ENV_VAR-provided config cannot be coerced to the target type.
var ErrUnableToCoerce = errors.New("unable_to_coerce_env_var")

// ErrUnableToDecrypt is returned when a value cannot be decrypted: a qf1 or
// qf2 secret whose keyset env var is missing or invalid, whose key this
// runtime does not hold, that fails to parse or authenticate, or (qf2) that
// this build cannot read because it was built with Go before 1.24
// (unsupported_runtime).
//
// Detect it with errors.Is(err, ErrUnableToDecrypt); that is the stable
// contract. The message reads
//
//	unable_to_decrypt: config "<key>": qf1 <class>: <detail>
//
// for a qf1 failure, with qf2 in place of qf1 for a qf2 value (class is one of
// the spec's reader classes, such as
// keyset_missing or key_not_held; the detail names the keyset and the
// fingerprints, never key material or the value). The text is for people,
// not for matching. A qf1 failure wraps two errors (ErrUnableToDecrypt and
// the qf1 error), so errors.Unwrap returns nil for it; the non-string-secret
// error wraps only ErrUnableToDecrypt. Use errors.Is, which works for all of them.
var ErrUnableToDecrypt = errors.New("unable_to_decrypt")

// ErrTypeMismatch is returned by a typed getter when the config's value is not
// of the getter's type, for example GetBoolValue on a string config. Strings
// are never coerced: a stored "false" is a string, not a bool. The only
// conversions are int to double, and a whole double within +/-(2^53-1) to int.
var ErrTypeMismatch = errors.New("type_mismatch")

// newSecretsReader returns the qf1 and qf2 reader for a client whose env
// lookup is lookup (nil means the process environment). logger receives the
// one warning a keyset parse emits when it skips future-version private
// entries (qf3-priv-... and later, qf2 spec 6.2 step 4); it may be nil.
func newSecretsReader(lookup EnvLookupFunc, logger *slog.Logger) *qf1.Reader {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	var warn func(string)
	if logger != nil {
		warn = func(msg string) { logger.Warn("quonfig: " + msg) }
	}
	return qf1.NewReaderWithWarn(qf1.LookupFunc(lookup), warn)
}

// configStore is a minimal interface for looking up configs by key.
type configStore interface {
	Get(key string) (*ConfigResponse, bool)
	Keys() []string
}

// ConfigEvaluator evaluates a config against a context.
// The client's implementation is runtimeEvaluator (runtime_eval.go).
type ConfigEvaluator interface {
	// EvaluateConfigResponse evaluates a ConfigResponse for the given environment and context.
	// Returns the full evaluation result including match metadata for telemetry and reasons.
	EvaluateConfigResponse(cfg *ConfigResponse, envID string, ctx *ContextSet) *EvalResult
}

// ValueResolver resolves a matched value (e.g., ENV_VAR lookup, decryption).
type ValueResolver interface {
	// ResolveValue resolves a matched value, handling ENV_VAR provided values and decryption.
	// The configKey and valueType are used for coercion and error messages.
	ResolveValue(val *Value, configKey string, valueType ValueType, envID string, ctx *ContextSet) (*Value, error)
}

// Client is the main Quonfig SDK client.
type Client struct {
	opts      Options
	store     configStore
	evaluator ConfigEvaluator
	resolver  ValueResolver
	envID     string // environment ID for evaluation (e.g. "Production")

	// secrets reads qf1 and qf2 secret values. It lives for the client so its parsed
	// keyset cache survives envelope installs; keysets are read lazily from
	// EnvLookup on the first get of a secret, never at startup.
	secrets *qf1.Reader

	transport *runtimeTransport
	telemetry *telemetrySubmitter
	sse       *sseClient
	sup       *supervisor
	fallback  *fallbackPoller
	watcher   *datadirWatcher

	mu sync.RWMutex
	// initializationDone is closed by the first config install on any path
	// (init loop, SSE, fallback poller, Refresh, datadir); Ready/WaitForReady
	// and the init loop watch it.
	initializationDone chan struct{}
	initialized        bool
	heldVersion        string // Meta.Version of the installed envelope (heal log)
	refreshMu          sync.Mutex
	closeCh            chan struct{}

	// OnConfigUpdate delivery queue (qfg-eefx). installEnvelope runs under
	// refreshMu and only counts a pending delivery; each install path calls
	// deliverConfigUpdates after releasing refreshMu, so the user callback can
	// call Refresh() (or any client method) without deadlocking. One goroutine
	// drains at a time, so callbacks stay serialized and in install order; a
	// re-entrant install from inside the callback is delivered by the outer
	// drain loop once the callback returns.
	configUpdateMu       sync.Mutex
	configUpdatePending  int
	configUpdateDraining bool
	closeOnce            sync.Once

	// Failover / canonical-ordering observability (guarded by mu). These back
	// the public HeldGeneration/ResolvedFrom/ConfigInstallCount/
	// SSEFailedOverToSecondary accessors used by the failover + ordering chaos
	// suites; all additive, none change evaluation behavior.
	heldGeneration    int // Meta.Generation of the currently-installed envelope
	configInstalls    int // count of installEnvelope calls (every install path)
	resolvedFromIndex int // baseURLs index of the last HTTP fetch that installed; -1 until set
	sseStreamIndex    int // baseURLs index the SSE stream connected with; -1 until connected

	// hashPropertyWarned holds the config keys already warned about a weighted
	// rollout whose hash property was missing from the context, so each key
	// logs once per client (qfg-9dxb.8). Only touched on that missing path.
	hashPropertyWarned sync.Map

	// readFailureWarned holds the config keys already warned about a typed
	// read or FeatureIsOn that returned no value (type mismatch, malformed
	// value, resolution error), so each key logs once per client (qfg-zvyy).
	readFailureWarned sync.Map

	// lastRefresh backs LastSuccessfulRefresh (guarded by mu). Stamped by
	// every successful refresh: an envelope install (any path, including the
	// init fetch and datadir loads), an HTTP fetch that completed successfully
	// without installing (304 Not Modified, or 200 rejected by the ordering
	// guard as equal-or-older), and a received-and-processed SSE message that
	// was a guard no-op. Never stamped on transport errors. Lives on the
	// Client rather than the supervisor so the init fetch — which runs before
	// background workers exist — stamps too (qfg-41nh.11).
	lastRefresh time.Time

	// metrics holds the internal Layer 1 counters the chaos harness reads
	// (see workerMetrics; test-only, not exported).
	metrics workerMetrics
}

// NewClient creates a new Quonfig client with the given options.
// If an API key is configured, the client begins an initial config download and
// wires local evaluation automatically. Background refresh is configured via
// WithFallbackPoll (default: enabled, 60s interval).
func NewClient(opts ...Option) (*Client, error) {
	o := defaultOptions()
	for _, opt := range opts {
		if err := opt(&o); err != nil {
			return nil, err
		}
	}

	// Env var overrides apply after explicit options. Explicit With*
	// options always win — the override functions check the *explicit
	// flags and skip fields the caller already set.
	applyDomainEnvOverride(&o)
	applyEnvironmentEnvOverride(&o)
	applyAPIKeyEnvOverride(&o)

	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	warnDeprecatedInitAlias(o.Logger, o.OnInitFailure)

	if resolveDevContextEnabled(&o) {
		if devCtx := loadQuonfigUserContext(o.APIURLs, o.Logger); devCtx != nil {
			// Customer-supplied GlobalContext wins on collision because
			// Merge replaces by named-context name and the second arg wins.
			o.GlobalContext = Merge(devCtx, o.GlobalContext)
		}
	}

	// Build transport before struct construction so c.transport is set
	// exactly once in the struct literal and is effectively immutable for
	// the lifetime of the Client. Readers (Refresh, fetchAndInstall,
	// awaitInitialization, startSSE) — including ones running in the init
	// goroutine — can therefore read the field without synchronization.
	var transport *runtimeTransport
	if o.DataDir == "" && o.APIKey != "" {
		transport = newRuntimeTransportWithStreamOverride(o.APIURLs, o.APIKey, o.HTTPClient, o.testStreamURLOverride)
		// Per-leg config-fetch deadlines. Set once, before any goroutine reads the
		// transport, so they stay effectively immutable. hedgeDelay/hedgeAbort
		// bound the parallel hedge that the init/refresh install path uses
		// (qfg-7h5d.1.14).
		transport.hedgeDelay = o.ConfigFetchHedgeDelay
		transport.hedgeAbort = o.ConfigFetchHedgeAbort
		transport.logger = o.Logger

		// The init-path heal leg runs under a context whose deadline is the
		// InitTimeout; if the per-leg hedge abort is >= InitTimeout the heal leg is
		// clipped and a late-but-newer primary can't heal forward. Warn rather than
		// hard-fail so a deliberately short InitTimeout still works (just without
		// init-time heal-forward).
		effAbort := o.ConfigFetchHedgeAbort
		if effAbort <= 0 {
			effAbort = DefaultConfigFetchHedgeAbort
		}
		if o.InitTimeout > 0 && o.InitTimeout <= effAbort {
			o.Logger.Warn("quonfig: InitTimeout <= config-fetch hedge abort; init-path heal-forward may be clipped",
				slog.Duration("init_timeout", o.InitTimeout),
				slog.Duration("hedge_abort", effAbort),
			)
		}

		// A single explicit API URL disables automatic failover: the SDK's
		// default (and every QUONFIG_DOMAIN-derived) URL list carries both a
		// primary and a secondary leg, and the SDK hedges/fails over between
		// them. WithAPIURLs replaces that list wholesale, so a one-entry
		// override silently drops the secondary. Warn once at init.
		if o.apiURLsExplicit && len(o.APIURLs) < 2 {
			o.Logger.Warn("quonfig: explicit apiUrls disables automatic failover to the secondary; pass both primary and secondary URLs to keep it")
		}
	}

	client := &Client{
		opts:               o,
		transport:          transport,
		initializationDone: make(chan struct{}),
		closeCh:            make(chan struct{}),
		resolvedFromIndex:  -1,
		sseStreamIndex:     -1,
		secrets:            newSecretsReader(o.EnvLookup, o.Logger),
	}

	if o.TelemetryEnabled() {
		client.telemetry = newTelemetrySubmitter(o)
		client.telemetry.Start()
	}

	// Delivery (SDK-key) mode: the active environment is determined by the SDK
	// key on the server, so a WithEnvironment / QUONFIG_ENVIRONMENT pin is
	// ignored. Warn once at init rather than silently dropping it. Datadir mode
	// honors the pin, so it is excluded.
	if o.DataDir == "" && o.Environment != "" {
		o.Logger.Warn(fmt.Sprintf("quonfig: environment %q was set but the client is in delivery (SDK-key) mode; the active environment is determined by the SDK key, so this setting is ignored (it applies only when loading from a local data dir)", o.Environment))
	}

	if o.DataDir != "" {
		envelope, skipped, err := loadWorkspaceEnvelope(o.DataDir, o.Environment)
		if err != nil {
			if client.telemetry != nil {
				client.telemetry.Stop()
			}
			return nil, err
		}
		if skipped != nil {
			o.Logger.Warn("quonfig: datadir load skipped unreadable config files",
				slog.String("datadir", o.DataDir),
				slog.Any("err", skipped),
			)
		}
		client.installEnvelope(envelope, -1)
		client.deliverConfigUpdates()
		if o.DataDirAutoReload {
			client.startDatadirWatcher()
		}
		return client, nil
	}

	if o.APIKey == "" {
		client.initialized = true
		close(client.initializationDone)
		return client, nil
	}

	client.logPollingMode()
	if err := client.initialize(); err != nil {
		client.Close()
		return nil, err
	}

	return client, nil
}

// setStore sets the config store (internal wiring).
func (c *Client) setStore(s configStore) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store = s
}

// Refresh performs a manual poll of GET /api/v2/configs using ETag caching.
func (c *Client) Refresh() error {
	if c.transport == nil {
		return nil
	}
	return c.fetchAndInstall(context.Background())
}

// Close stops the supervised background workers, shuts down the SSE stream,
// and flushes pending telemetry.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		close(c.closeCh)
		// Read shared workers under the lock so we synchronize with
		// startBackgroundWorkers, which runs asynchronously from the init
		// goroutine and may not yet have installed the SSE client or
		// supervisor. If they run after Close, they observe closeCh closed
		// and skip installation.
		c.mu.Lock()
		sse := c.sse
		sup := c.sup
		watcher := c.watcher
		c.mu.Unlock()
		if sse != nil {
			sse.Stop()
		}
		if sup != nil {
			sup.Stop()
		}
		if watcher != nil {
			watcher.Close()
		}
		if c.telemetry != nil {
			c.telemetry.Stop()
		}
	})
}

// startDatadirWatcher spawns the filesystem watcher that reloads the
// in-memory envelope on disk changes. Registration failures are logged and
// the SDK continues without auto-reload — read-only filesystems and
// immutable containers should never cause a panic.
func (c *Client) startDatadirWatcher() {
	logger := c.opts.Logger
	w := newDatadirWatcher(datadirWatcherConfig{
		Datadir:  c.opts.DataDir,
		Debounce: c.opts.DataDirAutoReloadDebounce,
		Logger:   logger,
		OnChange: c.reloadDatadir,
		OnError: func(err error) {
			logger.Warn("quonfig: datadir auto-reload watcher error",
				slog.String("datadir", c.opts.DataDir),
				slog.Any("err", err),
			)
		},
	})
	if !w.Start() {
		logger.Warn("quonfig: datadir auto-reload disabled (watcher failed to start)",
			slog.String("datadir", c.opts.DataDir),
		)
		return
	}
	c.mu.Lock()
	// If Close ran while we were starting, undo the registration.
	select {
	case <-c.closeCh:
		c.mu.Unlock()
		w.Close()
		return
	default:
	}
	c.watcher = w
	c.mu.Unlock()
	logger.Info("quonfig: datadir auto-reload watching",
		slog.String("datadir", c.opts.DataDir),
		slog.Duration("debounce", c.effectiveDebounce()),
	)
}

// reloadDatadir is the parse-then-swap fire site invoked by the watcher
// after a debounced burst. On parse failure we keep the old envelope and log
// rather than expose a broken state to readers. A single bad file counts as a
// parse failure: installing the rest would silently drop that key.
func (c *Client) reloadDatadir() {
	envelope, skipped, err := loadWorkspaceEnvelope(c.opts.DataDir, c.opts.Environment)
	if err == nil {
		err = skipped
	}
	if err != nil {
		c.opts.Logger.Warn("quonfig: datadir auto-reload skipped (parse failed)",
			slog.String("datadir", c.opts.DataDir),
			slog.Any("err", err),
		)
		return
	}
	c.refreshMu.Lock()
	c.installEnvelope(envelope, -1)
	c.refreshMu.Unlock()
	c.deliverConfigUpdates()
}

func (c *Client) effectiveDebounce() time.Duration {
	if c.opts.DataDirAutoReloadDebounce > 0 {
		return c.opts.DataDirAutoReloadDebounce
	}
	return DefaultDataDirAutoReloadDebounce
}

// The typed getters below share one contract (qfg-zvyy). Each returns
// (value, true, nil) for a value of its type. When there is no value to
// return it returns the zero value with ok=false, and the caller applies its
// default:
//   - a missing key, or no matching rule: err is ErrNotFound or nil;
//   - a value of another type: err wraps ErrTypeMismatch;
//   - a malformed stored or ENV_VAR value: err wraps ErrUnableToCoerce;
//   - a missing ENV_VAR or a decryption failure: err wraps ErrMissingEnvVar
//     or ErrUnableToDecrypt.
// The last three also log a warning, once per key per client. A caller that
// must fail hard on a broken config checks err.

// GetStringValue returns the value of a string (or log_level) config.
func (c *Client) GetStringValue(key string, ctx *ContextSet) (string, bool, error) {
	return readTyped(c, key, ctx, stringOf)
}

// GetIntValue returns the value of an int config, or of a double config
// holding a whole number within +/-(2^53-1). It never truncates: 3.9 is a
// type mismatch.
func (c *Client) GetIntValue(key string, ctx *ContextSet) (int64, bool, error) {
	return readTyped(c, key, ctx, intOf)
}

// GetBoolValue returns the value of a bool config.
func (c *Client) GetBoolValue(key string, ctx *ContextSet) (bool, bool, error) {
	return readTyped(c, key, ctx, boolOf)
}

// GetFloatValue returns the value of a double config, or of an int config
// converted to float64.
func (c *Client) GetFloatValue(key string, ctx *ContextSet) (float64, bool, error) {
	return readTyped(c, key, ctx, floatOf)
}

// GetStringSliceValue returns the value of a string_list config.
func (c *Client) GetStringSliceValue(key string, ctx *ContextSet) ([]string, bool, error) {
	return readTyped(c, key, ctx, stringSliceOf)
}

// GetDurationValue returns the value of a duration config.
// The value must be an ISO 8601 duration string in the Quonfig grammar
// (e.g., "PT90S", "PT30M", "P1DT6H2M1.5S"; see ParseISO8601Duration).
// A malformed value, stored or ENV_VAR-provided, returns (0, false, err)
// with err wrapping ErrUnableToCoerce.
func (c *Client) GetDurationValue(key string, ctx *ContextSet) (time.Duration, bool, error) {
	return readTyped(c, key, ctx, durationOf)
}

// GetJSONValue returns the parsed value of a json config.
// Values are stored natively (object/array/number/boolean/null). Objects and
// arrays are returned as a fresh copy, so the caller may modify the result.
func (c *Client) GetJSONValue(key string, ctx *ContextSet) (interface{}, bool, error) {
	return readTyped(c, key, ctx, jsonOf)
}

// FeatureIsOn reports whether a feature flag is on. It never fails: a missing
// key, a flag with no matching rule, a non-bool value or any resolution error
// returns (false, false) and logs a warning once per key per client.
func (c *Client) FeatureIsOn(key string, ctx *ContextSet) (bool, bool) {
	val, ok, err := c.GetBoolValue(key, ctx)
	if err != nil || !ok {
		if err == nil || errors.Is(err, ErrNotFound) {
			c.warnReadFailure(key, "missing key or no matching rule; FeatureIsOn returns false")
		}
		return false, false
	}
	return val, true
}

// WithContext returns a ContextBoundClient that merges the given context into every call.
func (c *Client) WithContext(ctx *ContextSet) *ContextBoundClient {
	merged := Merge(c.opts.GlobalContext, ctx)
	return &ContextBoundClient{client: c, ctx: merged}
}

// Keys returns all config keys currently in the store.
func (c *Client) Keys() []string {
	if err := c.awaitInitialization(""); err != nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.store == nil {
		return nil
	}
	return c.store.Keys()
}

// EvaluateKey resolves a config key and returns the resolved value, evaluation
// reason, and ok flag. Retained for backward compatibility; new code should
// prefer EvaluateDetails which returns the full EvaluationDetails record
// (typed ErrorCode, Variant, FlagMetadata).
func (c *Client) EvaluateKey(key string, ctx *ContextSet) (*Value, EvalReason, bool, error) {
	d, err := c.resolveDetail(key, ctx, true)
	found := err == nil && d.Value != nil
	reason := d.Reason
	// Preserve original semantics: not-found returns ReasonDefault (not
	// ReasonError) so existing callers (load-gen, OpenFeature provider mapping)
	// keep working unchanged.
	if errors.Is(err, ErrNotFound) {
		reason = ReasonDefault
	}
	return d.Value, reason, found, err
}

// EvaluateDetails resolves a config key and returns a full EvaluationDetails
// record including typed ErrorCode, ErrorMessage, Variant, and FlagMetadata.
// This is the recommended API for OpenFeature providers and any caller that
// needs structured evaluation metadata.
func (c *Client) EvaluateDetails(key string, ctx *ContextSet) EvaluationDetails {
	d, _ := c.resolveDetail(key, ctx, true)
	return d
}

// resolve looks up a config and evaluates it against the given context. It is
// the typed getters' path. They use only the value and the error, so the
// details-only fields (Variant, FlagMetadata) are not built: building them
// allocated a map and formatted a string on every read (qfg-d20qz).
func (c *Client) resolve(key string, ctx *ContextSet) (*Value, bool, error) {
	d, err := c.resolveDetail(key, ctx, false)
	found := err == nil && d.Value != nil
	return d.Value, found, err
}

// resolveDetail returns both an EvaluationDetails record (the public-API view)
// and the underlying Go error (preserving error identity for errors.Is checks
// in EvaluateKey and other backward-compatible callers).
//
// Every public getter funnels through here, so it is also the panic boundary:
// a panic during evaluation (an SDK bug or a malformed config the evaluator
// did not anticipate) is logged and returned as a GENERAL error for that one
// call, so the caller gets its default instead of the host process dying
// (qfg-9dxb.1).
//
// wantDetails is false for callers that read only Value and the error (the
// typed getters). Variant and FlagMetadata are then left empty.
func (c *Client) resolveDetail(key string, ctx *ContextSet, wantDetails bool) (details EvaluationDetails, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("quonfig: evaluation of %q panicked: %v", key, r)
			if c.opts.Logger != nil {
				c.opts.Logger.Error("quonfig: recovered panic during evaluation; returning default",
					slog.String("key", key),
					slog.Any("panic", r),
					slog.String("stack", string(debug.Stack())),
				)
			}
			details = EvaluationDetails{
				Reason:       ReasonError,
				ErrorCode:    ErrorCodeGeneral,
				ErrorMessage: err.Error(),
				Variant:      "default",
				FlagMetadata: map[string]any{},
			}
		}
	}()
	details, err = c.resolveDetailUnsafe(key, ctx, wantDetails)
	// Hand the caller its own copy of any slice or map value. The evaluated
	// value shares these with the installed config store, so a caller that
	// mutated a result (sort a list, merge into a JSON object) would change
	// config for every other caller, and concurrent mutation could crash the
	// process with "concurrent map writes" (qfg-9dxb.6).
	if details.Value != nil {
		switch details.Value.Value.(type) {
		case map[string]interface{}, []interface{}, []string:
			v := *details.Value
			v.Value = deepCopyJSONValue(v.Value)
			details.Value = &v
		}
	}
	return details, err
}

// deepCopyJSONValue copies the reference types a decoded config value can
// hold (JSON objects and arrays, string lists). Scalars are returned as is.
func deepCopyJSONValue(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		if t == nil {
			return v
		}
		out := make(map[string]interface{}, len(t))
		for k, e := range t {
			out[k] = deepCopyJSONValue(e)
		}
		return out
	case []interface{}:
		if t == nil {
			return v
		}
		out := make([]interface{}, len(t))
		for i, e := range t {
			out[i] = deepCopyJSONValue(e)
		}
		return out
	case []string:
		if t == nil {
			return v
		}
		out := make([]string, len(t))
		copy(out, t)
		return out
	default:
		return v
	}
}

// resolveDetailUnsafe does the work of resolveDetail without the panic guard.
func (c *Client) resolveDetailUnsafe(key string, ctx *ContextSet, wantDetails bool) (EvaluationDetails, error) {
	// One read-lock section covers the readiness check (see Ready and
	// awaitInitialization) and the snapshot of what this evaluation uses.
	c.mu.RLock()
	ready := c.transport == nil || c.initialized
	store := c.store
	evaluator := c.evaluator
	resolver := c.resolver
	envID := c.envID
	globalContext := c.opts.GlobalContext
	telemetry := c.telemetry
	c.mu.RUnlock()

	if !ready {
		var err error = &notReadyError{key: key}
		return EvaluationDetails{
			Reason:       ReasonError,
			ErrorCode:    errorCodeFor(err),
			ErrorMessage: err.Error(),
			Variant:      "default",
			FlagMetadata: map[string]any{},
		}, err
	}

	notFound := func() (EvaluationDetails, error) {
		return EvaluationDetails{
			Reason:       ReasonError,
			ErrorCode:    ErrorCodeFlagNotFound,
			ErrorMessage: ErrNotFound.Error(),
			Variant:      "default",
			FlagMetadata: map[string]any{},
		}, ErrNotFound
	}

	if store == nil {
		return notFound()
	}
	cfg, ok := store.Get(key)
	if !ok {
		return notFound()
	}

	// The evaluation context is the call context layered over the global one.
	// The SDK's own evaluator can read the two layers in place. A merged
	// ContextSet is built only when something needs a real one: an evaluator
	// or resolver that is not the SDK's own, or telemetry recording a context
	// it has not already taken in.
	rtEvaluator, ownEvaluator := evaluator.(*runtimeEvaluator)
	_, ownResolver := resolver.(*runtimeResolver)
	layered := ownEvaluator && (resolver == nil || ownResolver)

	// Record context for telemetry (before evaluation, same as old sdk-go),
	// unless recording it would change nothing (see contextRecorded).
	var contextFP contextFingerprint
	recordContext := false
	if telemetry != nil {
		var recorded bool
		contextFP, recorded = telemetry.contextRecorded(globalContext, ctx)
		recordContext = !recorded
	}

	var mergedCtx *ContextSet
	if !layered || recordContext {
		mergedCtx = Merge(globalContext, ctx)
		layered = false
	}
	if recordContext {
		telemetry.recordContext(mergedCtx, contextFP)
	}

	// If we have an evaluator, use it for full rule evaluation with context.
	if evaluator != nil {
		var evalResult *EvalResult
		if layered {
			evalResult = rtEvaluator.evaluate(cfg, envID, contextView(globalContext, ctx))
		} else {
			evalResult = evaluator.EvaluateConfigResponse(cfg, envID, mergedCtx)
		}
		if evalResult != nil && evalResult.MissingHashProperty != "" {
			c.warnHashPropertyMissing(key, evalResult.MissingHashProperty)
		}

		if evalResult == nil || !evalResult.IsMatch || evalResult.Value == nil {
			if telemetry != nil && evalResult != nil {
				telemetry.RecordEvaluation(evalResult, nil)
			}
			if !wantDetails {
				return EvaluationDetails{Reason: ReasonDefault}, nil
			}
			return EvaluationDetails{
				Reason:       ReasonDefault,
				Variant:      "default",
				FlagMetadata: flagMetadataForConfig(cfg, envID),
			}, nil
		}

		// Pass through the resolver if available (handles ENV_VAR, decryption).
		value := evalResult.Value
		if resolver != nil {
			// mergedCtx is nil on the layered path. That path is taken only
			// with the SDK's own resolver, which does not read the context.
			resolved, err := resolver.ResolveValue(evalResult.Value, cfg.Key, cfg.ValueType, envID, mergedCtx)
			if telemetry != nil {
				telemetry.RecordEvaluation(evalResult, resolved)
			}
			if err != nil {
				if !wantDetails {
					return EvaluationDetails{Reason: ReasonError}, err
				}
				return EvaluationDetails{
					Reason:       ReasonError,
					ErrorCode:    errorCodeFor(err),
					ErrorMessage: err.Error(),
					Variant:      "default",
					FlagMetadata: flagMetadataFor(evalResult, envID),
				}, err
			}
			value = resolved
		} else if telemetry != nil {
			telemetry.RecordEvaluation(evalResult, nil)
		}
		if !wantDetails {
			return EvaluationDetails{Value: value, Reason: evalResult.Reason}, nil
		}
		return EvaluationDetails{
			Value:        value,
			Reason:       evalResult.Reason,
			Variant:      variantFor(evalResult.Reason, evalResult.RuleIndex, evalResult.WeightedValueIndex),
			FlagMetadata: flagMetadataFor(evalResult, envID),
		}, nil
	}

	// Fallback: return the first default rule's value (no evaluator available).
	if len(cfg.Default.Rules) > 0 {
		val := cfg.Default.Rules[0].Value
		return EvaluationDetails{
			Value:        &val,
			Reason:       ReasonUnknown,
			Variant:      "default",
			FlagMetadata: flagMetadataForConfig(cfg, envID),
		}, nil
	}
	return EvaluationDetails{
		Reason:       ReasonDefault,
		Variant:      "default",
		FlagMetadata: flagMetadataForConfig(cfg, envID),
	}, nil
}

// warnHashPropertyMissing logs once per config key per client that a weighted
// rollout hashes on a property missing from the context (qfg-9dxb.8).
func (c *Client) warnHashPropertyMissing(key, prop string) {
	if _, warned := c.hashPropertyWarned.LoadOrStore(key, struct{}{}); warned {
		return
	}
	if c.opts.Logger != nil {
		c.opts.Logger.Warn(fmt.Sprintf("quonfig: weighted rollout for %q hashes on %q which is missing from context; hashing an empty value instead", key, prop))
	}
}

// flagMetadataForConfig builds flagMetadata from a ConfigResponse alone (no
// rule match). Used for the default / no-match path so consumers still see
// configId / configType / environment.
func flagMetadataForConfig(cfg *ConfigResponse, envID string) map[string]any {
	md := make(map[string]any)
	if cfg == nil {
		return md
	}
	if cfg.ID != "" {
		md["configId"] = cfg.ID
	}
	if upper := configTypeUpper(cfg.Type); upper != "" {
		md["configType"] = upper
	}
	if envID != "" {
		md["environment"] = envID
	}
	return md
}

// errorCodeFor maps a Go error to an OpenFeature-shaped ErrorCode. The mapping
// is keyed off sentinel errors (errors.Is) -- not message text -- so error
// message wording can change without breaking downstream provider semantics.
func errorCodeFor(err error) ErrorCode {
	switch {
	case err == nil:
		return ErrorCodeNone
	case isNotReady(err):
		return ErrorCodeProviderNotReady
	case errors.Is(err, ErrNotFound):
		return ErrorCodeFlagNotFound
	case errors.Is(err, ErrInitializationTimeout):
		return ErrorCodeProviderNotReady
	case errors.Is(err, ErrUnableToCoerce):
		// Malformed data (an ENV_VAR or stored value that does not parse as
		// the config's type) is PARSE_ERROR, not a wrong-type read (qfg-wg1n).
		return ErrorCodeParseError
	case errors.Is(err, ErrTypeMismatch):
		return ErrorCodeTypeMismatch
	case errors.Is(err, ErrMissingEnvVar), errors.Is(err, ErrUnableToDecrypt):
		return ErrorCodeGeneral
	default:
		return ErrorCodeGeneral
	}
}

// logPollingMode announces the chosen Layer 1 (SSE) and Layer 2 (fallback
// poll) configuration at startup. Per qfg-47c2.20 we emit one line so
// deployers can confirm the configured polling semantics.
func (c *Client) logPollingMode() {
	mode := "sse-only"
	if c.opts.FallbackPollEnabled {
		mode = "sse-with-fallback-poll"
	}
	if !c.opts.SSEEnabled {
		if c.opts.FallbackPollEnabled {
			mode = "fallback-poll-only"
		} else {
			mode = "no-background-refresh"
		}
	}
	attrs := []any{
		slog.String("mode", mode),
		slog.Bool("sse_enabled", c.opts.SSEEnabled),
		slog.Bool("fallback_poll_enabled", c.opts.FallbackPollEnabled),
	}
	if c.opts.FallbackPollEnabled {
		attrs = append(attrs, slog.Duration("fallback_poll_interval", c.opts.FallbackPollInterval))
		attrs = append(attrs, slog.Duration("fallback_poll_threshold", DefaultFallbackPollThreshold))
	}
	c.opts.Logger.Info("quonfig: polling configuration", attrs...)
}

// startBackgroundWorkers spawns SSE (Layer 1) and, when configured, the
// fallback poller (Layer 2) under a single supervisor that lives for the
// lifetime of the Client.
func (c *Client) startBackgroundWorkers() {
	if c.transport == nil {
		return
	}

	// Build the supervisor first so the SSE OnStateChange callback can feed
	// state directly into it and the Layer 2 poller. The supervisor is
	// stored on the Client so Close() can stop it.
	sup := newSupervisor(supervisorConfig{Logger: c.opts.Logger})

	var fp *fallbackPoller
	if c.opts.FallbackPollEnabled && c.opts.FallbackPollInterval > 0 {
		threshold := DefaultFallbackPollThreshold
		if c.opts.testFallbackPollThreshold > 0 {
			threshold = c.opts.testFallbackPollThreshold
		}
		// With SSE disabled, or no stream URL to dial, there is no stream to
		// wait for: engage immediately (see WithSSE doc, qfg-9dxb.2).
		noStream := !c.opts.SSEEnabled || c.transport.streamURLFor(0) == ""
		fp = newFallbackPoller(fallbackPollerConfig{
			Interval:  c.opts.FallbackPollInterval,
			Threshold: threshold,
			NoStream:  noStream,
			Logger:    c.opts.Logger,
			Wait:      c.opts.testWaitHook,
			Fetch: func(ctx context.Context) error {
				return c.fetchAndInstall(ctx)
			},
			OnEngage: func() {
				sup.setConnectionState(ConnStateFallingBack)
				if noStream {
					c.opts.Logger.Info("quonfig: Layer 2 fallback poller engaged (no SSE stream)",
						slog.Duration("interval", c.opts.FallbackPollInterval),
					)
					return
				}
				c.opts.Logger.Warn("quonfig: Layer 2 fallback poller engaged (SSE not connected past threshold)",
					slog.Duration("interval", c.opts.FallbackPollInterval),
					slog.Duration("threshold", threshold),
				)
			},
			OnDisengage: func() {
				// Restore "connected" — we only reach this branch on SSE
				// reconnect, which has already set Connected via the state
				// callback ordering below. Setting it again is harmless and
				// guards the rare case where the poller's tick fires before
				// the SSE callback drains.
				sup.setConnectionState(ConnStateConnected)
				c.opts.Logger.Info("quonfig: Layer 2 fallback poller disengaged (SSE recovered)")
			},
			OnAuthFailed: func(entered bool) {
				c.handleAuthFailed(sup, entered, noStream)
			},
		})
	}

	if fp != nil {
		// Register the Layer 2 worker with the supervisor so a panic inside
		// Run gets caught and the poller restarts with exponential backoff.
		sup.workers = append(sup.workers, worker{
			Layer: "2",
			Run:   fp.Run,
		})
	}

	// If Close ran while the init fetch was in flight, it found no
	// supervisor to stop; starting one now would poll forever. Start under
	// the lock that publishes sup so Close's Stop (wg.Wait) cannot overlap
	// Start (wg.Add).
	c.mu.Lock()
	select {
	case <-c.closeCh:
		c.mu.Unlock()
		return
	default:
	}
	sup.Start()
	c.sup = sup
	c.fallback = fp
	c.mu.Unlock()

	if c.opts.SSEEnabled {
		c.startSSE()
	}
}

// handleAuthFailed applies the auth-failure rule's transport side (R3, R4,
// R6). On entry SSE is stopped (not attempted while auth-failed) and the
// state is "disconnected", never "falling_back". On exit SSE restarts as a new
// stream, so it begins from its base backoff; in polling mode the state goes
// back to "falling_back", as it is while the poller is engaged.
func (c *Client) handleAuthFailed(sup *supervisor, entered, noStream bool) {
	if entered {
		c.mu.Lock()
		sse := c.sse
		c.sse = nil
		c.mu.Unlock()
		if sse != nil {
			sse.Stop()
		}
		sup.setConnectionState(ConnStateDisconnected)
		return
	}
	if noStream {
		sup.setConnectionState(ConnStateFallingBack)
		return
	}
	sup.setConnectionState(ConnStateDisconnected)
	if c.opts.SSEEnabled {
		c.startSSE()
	}
}

// startSSE opens the long-lived SSE stream to streamURLFor(0) and installs
// received envelopes via the same path as HTTP polling. Called from the
// init goroutine so the initial HTTP fetch always wins the race on startup
// (a cold SDK with nothing in the store is the one case where we really
// need the fetch to land first; after that, either path can overwrite).
func (c *Client) startSSE() {
	if c.transport == nil {
		return
	}
	url := c.transport.streamURLFor(0)
	if url == "" {
		return
	}
	// The SDK's internal connection bookkeeping (supervisor state, Layer 2
	// poller engagement) is the source of truth for ConnectionState() and
	// FallbackPollerActive(). It runs synchronously on the SSE reader
	// goroutine, separate from any caller-supplied OnSSEStateChange callback,
	// so a slow or blocked user callback can never delay failover to polling.
	// It only takes c.mu and the supervisor mutex briefly and never blocks
	// (SetSSEConnected is non-blocking), and Close releases c.mu before it
	// waits for the reader, so this cannot deadlock with Close.
	internalStateChange := func(connected bool) {
		if connected {
			// The SSE stream is pinned to the primary leg (streamURLFor(0)) and
			// deliberately never repoints to the secondary — failover is an
			// HTTP-only property. Record the leg so SSEFailedOverToSecondary can
			// assert the stream stayed on primary (chaos scenario f05).
			c.mu.Lock()
			c.sseStreamIndex = 0
			c.mu.Unlock()
		}
		c.handleSSEStateChange(connected)
	}
	sse := newSSEClient(sseClientConfig{
		URL:       url,
		APIKey:    c.opts.APIKey,
		UserAgent: version.Header(),
		// Intentionally do not forward c.opts.HTTPClient: the SSE socket
		// needs HTTP/1.1 forced (an h2 stream stall is invisible in CI),
		// and the runtime read-deadline machinery lives in newSSEClient's
		// default transport. The polling path keeps using HTTPClient.
		ReadTimeout:           c.opts.testSSEReadTimeout,
		Logger:                c.opts.Logger,
		OnEnvelope:            c.handleSSEEnvelope,
		OnStateChange:         c.opts.OnSSEStateChange,
		OnStateChangeInternal: internalStateChange,
		Wait:                  c.opts.testWaitHook,
		Metrics:               &c.metrics,
	})

	// If Close ran before we got here, don't install or start the SSE
	// client — Close has already finished and would not stop us.
	c.mu.Lock()
	select {
	case <-c.closeCh:
		c.mu.Unlock()
		return
	default:
	}
	c.sse = sse
	c.mu.Unlock()

	sse.Start()
}

// handleSSEEnvelope is the OnEnvelope sink for the SSE stream: every
// received-and-parsed SSE config message (initial snapshot or update) lands
// here. Serialized with polled installs via refreshMu so we don't race.
// Reject-older guard: a message only installs if it advances the held
// generation (qfg-7h5d.1.5). Either way the message was received and
// processed — the stream proved live — so it counts as a successful refresh;
// connection-level SSE failures flow through OnStateChange and never stamp
// (qfg-41nh.11).
func (c *Client) handleSSEEnvelope(env *ConfigEnvelope) {
	c.refreshMu.Lock()
	if c.shouldInstall(env) {
		// SSE is pinned to the primary leg and does not change which HTTP
		// leg ResolvedFrom reports, so pass -1. installEnvelope stamps
		// lastRefresh itself.
		c.installEnvelope(env, -1)
	} else {
		// Guard no-op (equal-or-older): the stream is live, so liveness still
		// advances either way (qfg-41nh.11). Only a STRICTLY older message is
		// counted as guardRejected for failover observability (qfg-41nh.18,
		// narrowed by qfg-rr5b) — an equal-generation re-delivery is a silent
		// no-op, because api-delivery re-sends the current envelope on every
		// SSE connect.
		if c.telemetry != nil && c.isStrictlyOlderThanHeld(env) {
			c.telemetry.RecordGuardRejected()
		}
		c.recordSuccessfulRefresh()
	}
	c.refreshMu.Unlock()
	c.deliverConfigUpdates()
}

// handleSSEStateChange routes an SSE connection edge to the supervisor and,
// if configured, the Layer 2 fallback poller. The supervisor is the source
// of truth for ConnectionState(); the poller decides when to engage based
// on how long the stream has been down.
func (c *Client) handleSSEStateChange(connected bool) {
	c.mu.RLock()
	sup := c.sup
	fp := c.fallback
	c.mu.RUnlock()

	if fp != nil {
		fp.SetSSEConnected(connected)
	}
	if sup == nil {
		return
	}
	if connected {
		sup.setConnectionState(ConnStateConnected)
		return
	}
	// On disconnect: only mark "disconnected" if the poller isn't already
	// engaged. The poller's OnEngage callback owns the "falling_back" edge
	// and we don't want a flicker between the two.
	if fp != nil && fp.Active() {
		return
	}
	sup.setConnectionState(ConnStateDisconnected)
}

// ConnectionState reports the SDK's customer-visible transport state. Values
// match the cross-SDK spec in
// project/plans/sdk-hardening-and-verification.md: initializing, connected,
// disconnected, falling_back. Returns "initializing" when background workers
// are disabled (e.g. WithDataDir, no API key).
func (c *Client) ConnectionState() ConnectionState {
	c.mu.RLock()
	sup := c.sup
	c.mu.RUnlock()
	if sup == nil {
		return ConnStateInitializing
	}
	return sup.ConnectionState()
}

// FallbackPollerActive reports whether the Layer 2 fallback poller is
// currently engaged (i.e. SSE has been down past the engagement threshold
// and the SDK is polling instead). Returns false when fallback polling is
// disabled or has not engaged.
func (c *Client) FallbackPollerActive() bool {
	c.mu.RLock()
	fp := c.fallback
	c.mu.RUnlock()
	if fp == nil {
		return false
	}
	return fp.Active()
}

// LastSuccessfulRefresh returns the wall-clock time of the most recent
// successful refresh — the last moment the SDK confirmed its config source
// was reachable and its held config current. That is: any envelope install
// (initial fetch, SSE, fallback poll, datadir load/reload), any HTTP config
// fetch that completed successfully without installing (304 Not Modified, or
// a 200 the ordering guard rejected as equal-or-older), and any
// received-and-processed SSE message even when it was a guard no-op.
// Transport errors never advance it. Zero value before the first successful
// refresh.
func (c *Client) LastSuccessfulRefresh() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastRefresh
}

// recordSuccessfulRefresh stamps "now" as the most recent successful refresh.
// Called by installEnvelope (inline, under mu) for installs, and by the
// transport paths for successful-but-not-installed outcomes: a 304, a 200
// dropped by the reject-older guard, or a guard-no-op'd SSE message.
func (c *Client) recordSuccessfulRefresh() {
	c.mu.Lock()
	c.lastRefresh = time.Now()
	c.mu.Unlock()
}

// HeldGeneration returns the Meta.Generation of the config the client is
// currently holding (0 before the first install, or when the server predates
// the watermark). An unversioned install (generation absent or <= 0) keeps the
// previous value rather than resetting it to 0, so this is the highest
// generation installed so far (qfg-9dxb.3). A higher generation is strictly newer; this is the value the
// canonical-ordering guard compares against on every install path.
func (c *Client) HeldGeneration() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.heldGeneration
}

// ResolvedFrom reports which configured upstream leg produced the config the
// client is currently holding: "primary" (the first API URL), "secondary" (any
// later URL reached via failover), or "" before the first successful HTTP
// install. Reflects the HTTP config-fetch path; SSE installs do not change it.
func (c *Client) ResolvedFrom() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	switch {
	case c.resolvedFromIndex < 0:
		return ""
	case c.resolvedFromIndex == 0:
		return "primary"
	default:
		return "secondary"
	}
}

// ConfigInstallCount returns the number of times an envelope has been installed
// over the client's lifetime (every install path: initial fetch, failover
// fetch, SSE snapshot/update, fallback poll). The canonical-ordering guard
// keeps this from advancing on a same-or-older payload.
func (c *Client) ConfigInstallCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.configInstalls
}

// SSEFailedOverToSecondary reports whether the live SSE stream ever repointed
// to a non-primary leg. It is always false by design — SSE is pinned to the
// primary stream and failover is an HTTP-only property — and exists so the
// chaos suite can assert that invariant (scenario f05) and catch a regression
// that silently repoints the stream.
func (c *Client) SSEFailedOverToSecondary() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sseStreamIndex > 0
}

// fetchAndInstall drives one hedged config-fetch cycle and installs whatever
// arrives through the reject-older guard. The hedge fires the primary first and,
// only if it is slow or errors, fires the secondary in parallel; results are
// installed as they arrive so watermark-max falls out (higher generation wins, a
// late older payload never regresses, a late newer payload heals forward). On
// the init path ready() latches on the first successful install while the loop
// keeps draining so a late-but-newer leg heals forward before the call returns.
func (c *Client) fetchAndInstall(ctx context.Context) error {
	_, err := c.fetchCycle(ctx)
	return err
}

// legOutcome is one fired leg's result, kept for the init loop's log lines
// and its every-leg-rejected-the-key check.
type legOutcome struct {
	index  int
	status int
	err    error
}

// cycleOutcome summarizes one fetchCycle for the init loop.
type cycleOutcome struct {
	installed bool
	legs      []legOutcome
}

// fetchCycle is fetchAndInstall plus the per-leg outcomes.
func (c *Client) fetchCycle(ctx context.Context) (cycleOutcome, error) {
	var out cycleOutcome
	if c.transport == nil {
		return out, nil
	}

	// Concurrent hedge cycles (a manual Refresh racing the fallback poller, say)
	// are safe and are NOT coalesced: each leg uses its own per-URL ETag slot
	// under etagMu, every install is serialized through refreshMu + the
	// reject-older guard (so an equal-or-older payload is a no-op and the install
	// count can't double), and each leg is bounded by hedgeAbort. Coalescing here
	// would make a manual Refresh() silently no-op whenever a background fetch is
	// in flight, which violates the Refresh() contract. The chaos refresh loop is
	// synchronous and init runs before any background worker starts, so there is
	// no real-world pileup to guard against.
	results := c.transport.FetchConfigsHedged(ctx, c.transport.hedgeDelay, c.transport.hedgeAbort)

	installedOnce := false
	fired := 0
	failures := 0
	primaryStatus := 0
	var lastErr error

	for lr := range results {
		fired++
		if lr.Index == 0 {
			primaryStatus = lr.Status
		}
		out.legs = append(out.legs, legOutcome{index: lr.Index, status: lr.Status, err: lr.Err})
		if lr.Err != nil {
			failures++
			lastErr = lr.Err
			continue
		}
		res := lr.Res
		if res.NotChanged {
			// 304: the leg answered and confirmed the held config is current —
			// a successful refresh with nothing to install (qfg-41nh.11).
			c.recordSuccessfulRefresh()
			continue
		}
		// Reject-older guard + install are atomic under refreshMu against every
		// other install path (SSE, datadir). installEnvelope sets the held
		// generation, install count, and resolved-from leg together (and stamps
		// lastRefresh).
		c.refreshMu.Lock()
		installed := false
		strictlyOlder := false
		if c.shouldInstall(res.Envelope) {
			c.installEnvelope(res.Envelope, res.SourceIndex)
			installed = true
		} else {
			// Classify the rejection while still holding refreshMu, so it sees
			// the same held generation the guard decision saw (qfg-rr5b).
			strictlyOlder = c.isStrictlyOlderThanHeld(res.Envelope)
			// A dropped gen<=0 or strictly older payload must not leave its
			// ETag behind, or a later same-sha response with a repaired
			// generation 304s until the next commit (qfg-9dxb.9, qfg-j7ui;
			// supervisor contract Test 11). Only a same-generation 200 keeps
			// its ETag.
			if strictlyOlder || res.Envelope.Meta.Generation <= 0 {
				c.transport.rollbackETag(res)
			}
		}
		c.refreshMu.Unlock()
		c.deliverConfigUpdates()
		if installed {
			// Failover observability: record which leg (primary/secondary)
			// served the config now held (qfg-41nh.18).
			if c.telemetry != nil {
				c.telemetry.RecordResolvedFrom(res.SourceIndex)
			}
		} else {
			// 200 dropped by the reject-older guard (equal-or-older payload):
			// the fetch itself succeeded, so liveness still advances — only the
			// install was a no-op (qfg-41nh.11). Only a STRICTLY older payload
			// is counted as guardRejected (qfg-41nh.18, narrowed by qfg-rr5b);
			// an equal-generation 200 — what a leg with a cold ETag slot
			// answers — is a silent no-op.
			if c.telemetry != nil && strictlyOlder {
				c.telemetry.RecordGuardRejected()
			}
			c.recordSuccessfulRefresh()
		}
		if installed {
			installedOnce = true
		}
	}

	// Failover observability: if more than the primary leg fired, the hedge
	// fired its secondary leg this cycle (the primary was slow or errored).
	// Recorded once per cycle regardless of which leg's payload won the guard
	// (qfg-41nh.18).
	if fired > 1 && c.telemetry != nil {
		c.telemetry.RecordHedgeFired()
	}

	out.installed = installedOnce
	if installedOnce {
		return out, nil
	}

	// Nothing installed. If every fired leg failed, surface the failure (the
	// init loop applies OnInitFailure). Otherwise every leg was a 304
	// (established client, no change) — a no-op success.
	if fired > 0 && failures == fired {
		// Auth-failure rule R2: no leg returned 200/304 and the primary leg
		// returned an auth-class status. Primary 503 + secondary 401 is not
		// this (a new key can lag the secondary's manifest). Only the
		// fallback poller acts on it; init and Refresh see the usual error.
		if isAuthClassStatus(primaryStatus) {
			return out, &authRejectedError{Status: primaryStatus, Host: hostOf(c.transport.baseURLs[0]), err: lastErr}
		}
		return out, lastErr
	}

	return out, nil
}

// shouldInstall applies the canonical reject-older rule to an incoming snapshot
// arriving on a network install path (poll, failover/hedged fetch, SSE initial
// snapshot, SSE update, fallback poller). The rule is the whole story — there is
// no source ranking:
//
//   - A fresh client (nothing installed yet) always accepts the first snapshot,
//     even at generation 0. A stale secondary payload can therefore seed a fresh
//     client, but...
//   - ...an established client installs only if the incoming Meta.Generation is
//     strictly greater than the held generation. An older payload is dropped, so
//     a late failover to a stale secondary can never move the client backward; a
//     later, newer primary win heals forward.
//   - A same-generation snapshot is a no-op (not strictly greater), so an equal
//     second leg can't re-install or flap.
//   - An unversioned snapshot (generation absent or <= 0) installs ONLY while
//     the client has never held a real generation (heldGeneration == 0), so a
//     client that has never received a real generation keeps installing every
//     payload. Once a positive generation is held, a gen<=0 payload is dropped
//     and the client keeps its current config (qfg-9dxb.9): today gen 0 only
//     comes from an api-delivery machine whose git object store is damaged,
//     and its content may be old. The held generation never goes backward.
//     Such a drop is a silent no-op, not a guardRejected (see
//     isStrictlyOlderThanHeld).
//
// Callers must hold c.refreshMu so the decision and the install that follows are
// atomic with respect to every other install path. Datadir install/reload is a
// local source of truth (generation is always 0) and intentionally bypasses this
// guard by calling installEnvelope directly.
func (c *Client) shouldInstall(envelope *ConfigEnvelope) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.configInstalls == 0 {
		return true
	}
	if envelope.Meta.Generation <= 0 {
		return c.heldGeneration == 0
	}
	return envelope.Meta.Generation > c.heldGeneration
}

// isStrictlyOlderThanHeld reports whether an envelope the reject-older guard
// just dropped was STRICTLY older than the held generation — the only outcome
// that counts as guardRejected (qfg-rr5b, decided 2026-09-11 across all six
// backend SDKs).
//
// An EQUAL-generation re-delivery is a silent no-op instead: it is still not
// installed and still advances liveness exactly where it did before, but it is
// not counted. Two server behaviours re-deliver the envelope the client already
// holds at the same generation — api-delivery's SSE sendInitialConfig re-sends
// the current envelope on every connect, and a config poll whose per-leg ETag
// slot is empty (fresh transport, reconnect, fallback-poller engage fetch)
// answers a full 200 rather than a 304 — so counting them made guardRejected
// non-zero for perfectly healthy clients and polluted the sdk_failover signal,
// where it is supposed to mean "a leg tried to move us backwards".
//
// A gen<=0 (unversioned) payload dropped because a real generation is held
// (qfg-9dxb.9) is also a silent no-op: it carries no ordering information, so
// it is not provably "older" and is never counted.
//
// Callers must hold c.refreshMu, exactly as for shouldInstall, so the
// classification sees the same held generation the guard decision saw.
func (c *Client) isStrictlyOlderThanHeld(envelope *ConfigEnvelope) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if envelope.Meta.Generation <= 0 {
		return false
	}
	return envelope.Meta.Generation < c.heldGeneration
}

// installEnvelope swaps in a freshly-built store/evaluator/resolver for the
// given envelope. sourceIndex is the baseURLs index of the HTTP leg that
// produced it (so ResolvedFrom reflects the leg actually holding the config);
// pass -1 for installs with no leg (datadir, SSE) to leave resolvedFromIndex
// untouched. heldGeneration, configInstalls, and resolvedFromIndex are set in
// one c.mu critical section so a reader can never observe a new generation
// paired with a stale resolved-from index. Every install also stamps
// lastRefresh — callers on the fetch/SSE paths must therefore only stamp
// separately for successful-but-NOT-installed outcomes, never both.
func (c *Client) installEnvelope(envelope *ConfigEnvelope, sourceIndex int) {
	store := newRuntimeStore()
	store.Update(envelope)
	evaluator := newRuntimeEvaluator(store)
	resolver := newRuntimeResolver(store, c.secrets, c.opts.EnvLookup)

	c.mu.Lock()
	c.store = store
	c.evaluator = evaluator
	c.resolver = resolver
	c.envID = envelope.Meta.Environment
	// An unversioned install (generation absent or <= 0) reaches here only on
	// a fresh client, a client that has never held a real generation, or the
	// datadir path (which bypasses shouldInstall). It carries no ordering
	// information, so it must never LOWER a positive held generation
	// (qfg-9dxb.3): the next network snapshot is still ordered against the last
	// real watermark.
	if envelope.Meta.Generation > 0 {
		c.heldGeneration = envelope.Meta.Generation
	}
	c.configInstalls++
	if sourceIndex >= 0 {
		c.resolvedFromIndex = sourceIndex
	}
	c.heldVersion = envelope.Meta.Version
	if !c.initialized {
		c.initialized = true
		close(c.initializationDone)
	}
	c.lastRefresh = time.Now()
	c.mu.Unlock()

	// Callers hold refreshMu here, so the callback must not run yet: queue it,
	// and the caller delivers it via deliverConfigUpdates after Unlock
	// (qfg-eefx). Queuing under refreshMu keeps deliveries in install order.
	if c.opts.OnConfigUpdate != nil {
		c.configUpdateMu.Lock()
		c.configUpdatePending++
		c.configUpdateMu.Unlock()
	}
}

// deliverConfigUpdates fires OnConfigUpdate once per queued install. Every
// install path calls it after releasing refreshMu (never while holding it), so
// the callback may call Refresh(), getters, or Close() (qfg-eefx). If another
// goroutine (or an outer frame of this one, for a Refresh() made from inside
// the callback) is already draining, this returns at once and that drainer
// delivers the queued update after the current callback returns.
func (c *Client) deliverConfigUpdates() {
	fn := c.opts.OnConfigUpdate
	if fn == nil {
		return
	}
	c.configUpdateMu.Lock()
	if c.configUpdateDraining {
		c.configUpdateMu.Unlock()
		return
	}
	c.configUpdateDraining = true
	for c.configUpdatePending > 0 {
		c.configUpdatePending--
		c.configUpdateMu.Unlock()
		c.invokeOnConfigUpdate(fn)
		c.configUpdateMu.Lock()
	}
	c.configUpdateDraining = false
	c.configUpdateMu.Unlock()
}

// invokeOnConfigUpdate calls the user-supplied OnConfigUpdate callback under
// a defer/recover so a panic in customer code cannot tear down the goroutine
// that delivers it (the SSE callback goroutine, the polling supervisor's
// goroutine, the init goroutine in fetchAndInstall, or a Refresh() caller). On
// recovery we log at ERROR with the panic value and stack and count
// quonfig_sdk_callback_errors_total{callback="on_config_update"}; a callback
// panic is not a worker restart (contract Test 5, qfg-6vno.26). Chaos
// scenario 10 asserts client.sdkLog('error', /callback|onConfigUpdate/i)
// matches this line. The SSE-side invokeOnEnvelope guard is still in place as a
// belt-and-suspenders catch for non-OnConfigUpdate panics in OnEnvelope
// (qfg-47c2.30).
func (c *Client) invokeOnConfigUpdate(fn func()) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		c.metrics.incCallbackError("on_config_update")
		c.opts.Logger.Error("quonfig: OnConfigUpdate callback panicked; SDK continuing",
			slog.Any("panic", r),
			slog.String("stack", string(debug.Stack())),
			slog.String("callback", "on_config_update"),
		)
	}()
	fn()
}

// awaitInitialization never blocks: NewClient is the only gate (B.3). A client
// without config here is a continue client that has not healed yet.
func (c *Client) awaitInitialization(key string) error {
	if c.Ready() {
		return nil
	}
	return &notReadyError{key: key}
}

func isNotReady(err error) bool {
	var nr *notReadyError
	return errors.As(err, &nr)
}

// ContextBoundClient is a Client bound to a specific context.
type ContextBoundClient struct {
	client *Client
	ctx    *ContextSet
}

// GetStringValue returns the string value for a config key using the bound context.
func (cb *ContextBoundClient) GetStringValue(key string) (string, bool, error) {
	return cb.client.GetStringValue(key, cb.ctx)
}

// GetIntValue returns the int64 value for a config key using the bound context.
func (cb *ContextBoundClient) GetIntValue(key string) (int64, bool, error) {
	return cb.client.GetIntValue(key, cb.ctx)
}

// GetBoolValue returns the bool value for a config key using the bound context.
func (cb *ContextBoundClient) GetBoolValue(key string) (bool, bool, error) {
	return cb.client.GetBoolValue(key, cb.ctx)
}

// GetFloatValue returns the float64 value for a config key using the bound context.
func (cb *ContextBoundClient) GetFloatValue(key string) (float64, bool, error) {
	return cb.client.GetFloatValue(key, cb.ctx)
}

// GetStringSliceValue returns the []string value for a config key using the bound context.
func (cb *ContextBoundClient) GetStringSliceValue(key string) ([]string, bool, error) {
	return cb.client.GetStringSliceValue(key, cb.ctx)
}

// GetDurationValue returns the time.Duration value for a config key using the bound context.
func (cb *ContextBoundClient) GetDurationValue(key string) (time.Duration, bool, error) {
	return cb.client.GetDurationValue(key, cb.ctx)
}

// GetJSONValue returns the parsed JSON value for a config key using the bound context.
func (cb *ContextBoundClient) GetJSONValue(key string) (interface{}, bool, error) {
	return cb.client.GetJSONValue(key, cb.ctx)
}

// FeatureIsOn returns whether a feature flag is on using the bound context.
func (cb *ContextBoundClient) FeatureIsOn(key string) (bool, bool) {
	return cb.client.FeatureIsOn(key, cb.ctx)
}

// WithContext returns a new ContextBoundClient with the given context merged in.
func (cb *ContextBoundClient) WithContext(ctx *ContextSet) *ContextBoundClient {
	merged := Merge(cb.ctx, ctx)
	return &ContextBoundClient{client: cb.client, ctx: merged}
}
