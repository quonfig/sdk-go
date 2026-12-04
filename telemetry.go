package quonfig

import (
	"crypto/md5"
	"crypto/rand"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/quonfig/sdk-go/v2/internal/telemetry"
)

// reportableValuePrefix is the redaction prefix for confidential values in
// telemetry payloads. The full form is "*****<first-5-hex-chars-of-md5(raw)>".
const reportableValuePrefix = "*****"

// reportableValueFor returns the redacted form of a value for telemetry
// reporting, or nil if the value needs none. Confidential values, values of a
// secret document (always, even without the confidential flag) and leftover
// decryptWith values are redacted. The hash is computed over the raw STORED
// string (the qf1 ciphertext for a secret, the stored string for a plain
// confidential value), never over a decrypted plaintext (qf1 spec 13.5).
func reportableValueFor(val *Value, cfgType ConfigType) *string {
	if val == nil {
		return nil
	}
	if !val.Confidential && val.DecryptWith == "" && cfgType != ConfigTypeSecret {
		return nil
	}
	raw := val.StringValue()
	sum := md5.Sum([]byte(raw))
	h := hex.EncodeToString(sum[:])
	if len(h) < 5 {
		return nil
	}
	out := reportableValuePrefix + h[:5]
	return &out
}

// telemetrySubmitter wraps the internal telemetry.Submitter and
// provides the bridge between quonfig types and telemetry types.
type telemetrySubmitter struct {
	submitter *telemetry.Submitter
}

func newTelemetrySubmitter(opts Options) *telemetrySubmitter {
	cfg := telemetry.Config{
		APIKey:                     opts.APIKey,
		TelemetryURL:               opts.TelemetryURL,
		SyncInterval:               opts.TelemetrySyncInterval,
		CollectEvaluationSummaries: opts.CollectEvaluationSummaries,
		ContextTelemetryMode:       string(opts.ContextTelemetryMode),
		InstanceHash:               generateInstanceHash(),
		Logger:                     opts.Logger,
		Timeout:                    opts.TelemetryTimeout,
		ConnectTimeout:             opts.TelemetryConnectTimeout,
		MaxRetainedBatches:         opts.TelemetryMaxRetainedBatches,
		MaxRetainedBytes:           opts.TelemetryMaxRetainedBytes,
		MaxRetainedAge:             opts.TelemetryMaxRetainedAge,
		MaxEvaluationSummaries:     opts.TelemetryMaxEvaluationSummaries,
		MaxContextShapeFields:      opts.TelemetryMaxContextShapeFields,
		MaxExampleContexts:         opts.TelemetryMaxExampleContexts,
		MaxExampleContextsSeen:     opts.TelemetryMaxExampleContextsSeen,
		Clock:                      opts.testTelemetryClock,
		DisableContextDedupe:       opts.testDisableTelemetryContextDedupe,
	}
	if opts.HTTPClient != nil {
		cfg.HTTPClient = opts.HTTPClient
	}
	return &telemetrySubmitter{
		submitter: telemetry.NewSubmitter(cfg),
	}
}

func (t *telemetrySubmitter) Start() {
	t.submitter.Start()
}

func (t *telemetrySubmitter) Stop() {
	t.submitter.Stop()
}

// RecordEvaluation converts an EvalResult to telemetry.EvalMatch and records it.
//
// resolved is the resolver's output for result.Value (nil when there is no
// resolver or resolution failed). It is used only for a non-confidential
// provided (ENV_VAR) value, which reports its resolved value like any ordinary
// value. A confidential provided value keeps the redaction over the stored
// (pre-resolution) descriptor, and secret values keep the redaction over the
// stored qf1 ciphertext, so the env contents and the plaintext never reach
// telemetry (qfg-goi1.10.16; matches sdk-node fe09070; qf1 spec 13.5). The
// summary type of a secret is "secret" (spec decision 27).
func (t *telemetrySubmitter) RecordEvaluation(result *EvalResult, resolved *Value) {
	if result == nil || !result.IsMatch {
		return
	}

	var selectedValue interface{}
	if result.Value != nil {
		selectedValue = result.Value.Value
		if result.Value.Type == ValueTypeProvided && !result.Value.Confidential && resolved != nil {
			selectedValue = resolved.Value
		}
	}

	t.submitter.RecordEvaluation(telemetry.EvalMatch{
		ConfigID:           result.ConfigID,
		ConfigKey:          result.ConfigKey,
		ConfigType:         string(result.ConfigType),
		RuleIndex:          result.RuleIndex,
		WeightedValueIndex: result.WeightedValueIndex,
		SelectedValue:      selectedValue,
		ReportableValue:    reportableValueFor(result.Value, result.ConfigType),
		Reason:             int(result.Reason),
	})
}

// contextFingerprint is telemetry.ContextFingerprint under a name that the
// rest of the package can use without importing the telemetry package (whose
// name the client's own telemetry variables shadow).
type contextFingerprint = telemetry.ContextFingerprint

// RecordContext converts a ContextSet to telemetry.ContextData and records it.
func (t *telemetrySubmitter) RecordContext(ctx *ContextSet) {
	t.recordContext(ctx, telemetry.ContextFingerprint{})
}

// recordContext is RecordContext with the context's fingerprint (see
// contextRecorded) attached, so that once the aggregators have taken this
// context in, later evaluations with an identical one can skip the record.
func (t *telemetrySubmitter) recordContext(ctx *ContextSet, fp telemetry.ContextFingerprint) {
	if ctx == nil {
		return
	}

	// Convert only as much as the context telemetry mode uses. With example
	// contexts off, nothing renders a context value: v1.5.0 never ran a
	// value's MarshalText/MarshalJSON in those modes, and this runs on every
	// evaluation.
	var data telemetry.ContextData
	switch {
	case t.submitter.ExampleContextsEnabled():
		data = contextSetToTelemetryData(ctx)
	case t.submitter.ContextShapesEnabled():
		data = contextSetToTelemetryShapes(ctx)
	default:
		return
	}
	data.Fingerprint = fp
	t.submitter.RecordContext(data)
}

// contextRecorded reports whether recording Merge(global, call) would change
// nothing in telemetry right now, in which case the caller skips building and
// recording the merged context. It also returns the context's fingerprint for
// recordContext when the answer is no.
//
// It reads the two layers in place, as Merge would combine them: a named
// context in call replaces the one of the same name in global.
func (t *telemetrySubmitter) contextRecorded(global, call *ContextSet) (fp telemetry.ContextFingerprint, recorded bool) {
	sub := t.submitter
	if !sub.ExampleContextsEnabled() && !sub.ContextShapesEnabled() {
		return fp, true // context telemetry is off (or the transport is disabled)
	}

	f := sub.NewContextFingerprinter()
	contexts := 0
	if call != nil {
		for name, nc := range call.data {
			fingerprintNamedContext(&f, name, nc)
			contexts++
		}
	}
	if global != nil {
		for name, nc := range global.data {
			if call != nil {
				if _, overridden := call.data[name]; overridden {
					continue
				}
			}
			fingerprintNamedContext(&f, name, nc)
			contexts++
		}
	}
	if contexts == 0 {
		return fp, true // an empty context set is never recorded
	}
	fp = f.Sum()
	return fp, sub.ContextRecorded(fp)
}

func fingerprintNamedContext(f *telemetry.ContextFingerprinter, name string, nc *NamedContext) {
	f.BeginContext(name)
	for field, value := range nc.Data {
		f.Field(field, value)
	}
	f.EndContext()
}

// RecordHedgeFired records one config-fetch cycle whose hedge fired the
// secondary leg (failover observability).
func (t *telemetrySubmitter) RecordHedgeFired() {
	t.submitter.RecordHedgeFired()
}

// RecordGuardRejected records one install dropped by the reject-older ordering
// guard because the payload was strictly older than the held generation
// (failover observability; an equal-generation re-delivery is not counted, see
// Client.isStrictlyOlderThanHeld and qfg-rr5b).
func (t *telemetrySubmitter) RecordGuardRejected() {
	t.submitter.RecordGuardRejected()
}

// RecordResolvedFrom records one successful HTTP install by the leg that served
// it (sourceIndex 0 = primary, > 0 = secondary; negative ignored).
func (t *telemetrySubmitter) RecordResolvedFrom(sourceIndex int) {
	t.submitter.RecordResolvedFrom(sourceIndex)
}

// generateInstanceHash creates a random UUID v4 string without external dependencies.
func generateInstanceHash() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// contextSetToTelemetryData converts a ContextSet to the telemetry package's
// ContextData. The result must not share memory with the caller's context:
// the submitter aggregates it on another goroutine and json.Marshals it at
// flush time, so a caller write to a shared nested map after the call returned
// would crash the process ("concurrent map iteration and map write"). Scalars
// pass through, map[string]interface{}, []interface{} and []string are
// deep-copied, arrays and slices of scalars are copied, and
// encoding.TextMarshaler values (uuid.UUID) are rendered the way json.Marshal
// would render them. Everything else is left out of telemetry: every other map
// type (map[string]string included), slices and arrays of non-scalars
// ([]map[string]interface{}, [][]int, []uuid.UUID), structs, pointers,
// channels and funcs.
func contextSetToTelemetryData(ctx *ContextSet) telemetry.ContextData {
	contexts := make(map[string]map[string]interface{}, len(ctx.data))
	for name, nc := range ctx.data {
		props := make(map[string]interface{}, len(nc.Data))
		for k, v := range nc.Data {
			if c, ok := telemetryContextValue(v); ok {
				props[k] = c
			}
		}
		contexts[name] = props
	}
	return telemetry.ContextData{Contexts: contexts}
}

// contextSetToTelemetryShapes converts a ContextSet for shapes_only context
// telemetry. Each value is replaced by telemetry.ShapeValue, which has the same
// inferred field type and shares nothing with the caller, so the shapes are
// exactly the ones v1.5.0 recorded (no kind is dropped) and no value is
// copied, reflected on or rendered.
func contextSetToTelemetryShapes(ctx *ContextSet) telemetry.ContextData {
	contexts := make(map[string]map[string]interface{}, len(ctx.data))
	for name, nc := range ctx.data {
		props := make(map[string]interface{}, len(nc.Data))
		for k, v := range nc.Data {
			props[k] = telemetry.ShapeValue(v)
		}
		contexts[name] = props
	}
	return telemetry.ContextData{Contexts: contexts}
}

// telemetryContextValue returns a copy of v that is safe to hand to the
// telemetry goroutine, or ok=false when v is a kind telemetry drops. It
// deep-copies JSON-shaped values like deepCopyJSONValue, but drops an unknown
// reference kind (at any depth) instead of returning it as is, because here it
// would still be the caller's object. It also copies slices of scalars and
// renders TextMarshalers (see telemetryMarshalledValue); the user's
// MarshalJSON/MarshalText therefore runs here, on the evaluating goroutine,
// once per evaluation. Only periodic_example context telemetry calls it.
//
// A map or []interface{} that contains itself (directly or through other
// values) is dropped at the edge that closes the cycle (qfg-goi1.2.46):
// recursing into it would run until Go's stack limit, a fatal error no
// recover can catch. The same value reached twice without a cycle is copied
// both times, as json.Marshal would render it.
func telemetryContextValue(v interface{}) (interface{}, bool) {
	return telemetryContextValueOnPath(v, nil)
}

// telemetryContainerRef identifies a map or []interface{} on the current
// recursion path. A slice is identified by its data pointer and length, so a
// sub-slice that shares the backing array is not mistaken for its parent.
type telemetryContainerRef struct {
	ptr uintptr
	len int
}

// telemetryContextValueOnPath is telemetryContextValue with the containers
// currently being copied (the ancestors of v) in path.
func telemetryContextValueOnPath(v interface{}, path []telemetryContainerRef) (interface{}, bool) {
	switch t := v.(type) {
	case nil, string, bool,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64, time.Time:
		return v, true
	case map[string]interface{}:
		if t == nil {
			return v, true
		}
		ref := telemetryContainerRef{ptr: reflect.ValueOf(t).Pointer()}
		if telemetryPathContains(path, ref) {
			return nil, false
		}
		path = append(path, ref)
		out := make(map[string]interface{}, len(t))
		for k, e := range t {
			if c, ok := telemetryContextValueOnPath(e, path); ok {
				out[k] = c
			}
		}
		return out, true
	case []interface{}:
		if t == nil {
			return v, true
		}
		ref := telemetryContainerRef{ptr: reflect.ValueOf(t).Pointer(), len: len(t)}
		if telemetryPathContains(path, ref) {
			return nil, false
		}
		path = append(path, ref)
		out := make([]interface{}, 0, len(t))
		for _, e := range t {
			if c, ok := telemetryContextValueOnPath(e, path); ok {
				out = append(out, c)
			}
		}
		return out, true
	case []string:
		return deepCopyJSONValue(t), true
	}
	rt := reflect.TypeOf(v)
	if _, ok := v.(encoding.TextMarshaler); ok && rt.Kind() != reflect.Pointer {
		return telemetryMarshalledValue(v)
	}
	switch {
	case isTelemetryScalarKind(rt.Kind()):
		// Named scalar types (type Plan string) are values, so they are safe.
		return v, true
	case rt.Kind() == reflect.Array && isTelemetryScalarKind(rt.Elem().Kind()):
		// The interface holds its own copy of an array.
		return v, true
	case rt.Kind() == reflect.Slice && isTelemetryScalarKind(rt.Elem().Kind()):
		// []int, []int64, []byte, type IDs []int64: a flat copy of the same
		// type shares nothing with the caller and marshals like the original.
		src := reflect.ValueOf(v)
		if src.IsNil() {
			return v, true
		}
		dst := reflect.MakeSlice(rt, src.Len(), src.Len())
		reflect.Copy(dst, src)
		return dst.Interface(), true
	}
	return nil, false
}

// telemetryPathContains reports whether ref is already on the recursion path,
// that is, whether copying it again would close a cycle. Paths are as deep as
// the context value is nested, so a linear scan is enough.
func telemetryPathContains(path []telemetryContainerRef, ref telemetryContainerRef) bool {
	for _, p := range path {
		if p == ref {
			return true
		}
	}
	return false
}

// telemetryMarshalledValue renders a non-pointer encoding.TextMarshaler
// (uuid.UUID, netip.Addr) now, on the recording goroutine, into data that
// shares nothing with the caller. It follows json.Marshal, which is what the
// flush would have run: MarshalJSON wins over MarshalText. A JSON string
// becomes a Go string (so a uuid key still identifies an example context);
// JSON null becomes nil; any other JSON becomes a json.RawMessage, which
// marshals verbatim. A marshal error drops the value.
func telemetryMarshalledValue(v interface{}) (interface{}, bool) {
	if _, ok := v.(json.Marshaler); !ok {
		text, err := v.(encoding.TextMarshaler).MarshalText()
		if err != nil {
			return nil, false
		}
		return string(text), true
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	if string(out) == "null" {
		// json.Unmarshal("null", &s) succeeds and leaves s == "".
		return nil, true
	}
	var s string
	if json.Unmarshal(out, &s) == nil {
		return s, true
	}
	return json.RawMessage(out), true
}

// isTelemetryScalarKind reports whether k is a bool, string or numeric kind.
func isTelemetryScalarKind(k reflect.Kind) bool {
	switch k {
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}
