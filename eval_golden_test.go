package quonfig

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"
)

// Golden evaluation corpus (qfg-d20qz).
//
// A seeded generator builds a few hundred random configs (every operator,
// every value type, environment and default rules, weighted values with and
// without a hash property, provided ENV_VAR values, segments including
// missing ones and cycles) and tens of thousands of random contexts. Every
// public read (EvaluateDetails, EvaluateKey, each typed getter, FeatureIsOn,
// ContextBoundClient) runs for every case, and every output and every logged
// warning is written to one stream. The SHA-256 of that stream is pinned
// below.
//
// The hash was first produced by v2.2.0 (commit 873e718), before the
// evaluation hot path was reworked. v3 re-pinned it when decryptWith was
// removed: the only cases that moved are the generated values carrying
// decryptWith, which used to fail unable_to_decrypt and now evaluate as
// ordinary values (the field is unknown and ignored). A change in the hash means some
// observable evaluation behavior changed. If that is intended, set
// QUONFIG_GOLDEN_DUMP=/some/file on the old and the new commit, diff the two
// files to see exactly which cases moved, and then update the hash.
const (
	goldenSeed     = 20261204
	goldenCases    = 20000
	goldenWantHash = "0f582fe2efce39bb914a1063d8e7fd48b5ccb12318c51ad712f4c493be1475aa"
)

var goldenOperators = []string{
	"NOT_SET", "ALWAYS_TRUE",
	"PROP_IS_ONE_OF", "PROP_IS_NOT_ONE_OF",
	"PROP_STARTS_WITH_ONE_OF", "PROP_DOES_NOT_START_WITH_ONE_OF",
	"PROP_ENDS_WITH_ONE_OF", "PROP_DOES_NOT_END_WITH_ONE_OF",
	"PROP_CONTAINS_ONE_OF", "PROP_DOES_NOT_CONTAIN_ONE_OF",
	"PROP_MATCHES", "PROP_DOES_NOT_MATCH",
	"HIERARCHICAL_MATCH", "IN_INT_RANGE",
	"PROP_GREATER_THAN", "PROP_GREATER_THAN_OR_EQUAL",
	"PROP_LESS_THAN", "PROP_LESS_THAN_OR_EQUAL",
	"PROP_BEFORE", "PROP_AFTER",
	"PROP_SEMVER_LESS_THAN", "PROP_SEMVER_EQUAL", "PROP_SEMVER_GREATER_THAN",
	"IN_SEG", "NOT_IN_SEG",
	"IS_PRESENT", "IS_NOT_PRESENT",
	"NOT_A_REAL_OPERATOR",
}

// goldenClockSafe lists the operators that give a stable answer for "now"
// against the fixed far-past and far-future operands the generator uses.
var goldenClockSafe = map[string]bool{
	"NOT_SET": true, "ALWAYS_TRUE": true, "IN_INT_RANGE": true,
	"PROP_GREATER_THAN": true, "PROP_GREATER_THAN_OR_EQUAL": true,
	"PROP_LESS_THAN": true, "PROP_LESS_THAN_OR_EQUAL": true,
	"PROP_BEFORE": true, "PROP_AFTER": true,
	"IN_SEG": true, "NOT_IN_SEG": true,
	"IS_PRESENT": true, "IS_NOT_PRESENT": true,
	"PROP_MATCHES": true, "PROP_DOES_NOT_MATCH": true,
	"PROP_SEMVER_LESS_THAN": true, "PROP_SEMVER_EQUAL": true, "PROP_SEMVER_GREATER_THAN": true,
	"NOT_A_REAL_OPERATOR": true,
}

var goldenProps = []string{
	"user.id", "user.email", "user.age", "user.tags", "user.plan", "user.created",
	"user.version", "user.a.b", "user.a", "org.key", "org.tier", "org.id",
	"device.os", "device.version", "request.status", "request.method",
	"key", "plan", "ghost.prop", ".id", "user.", "",
	"quonfig.current-time", "prefab.current-time", "reforge.current-time",
}

var goldenStrings = []string{
	"u1", "u2", "u3", "alice@example.com", "bob@corp.io", "pro", "free", "enterprise",
	"1.2.3", "2.0.0", "2.0.0-beta.1", "not-semver", "2020-01-01T00:00:00Z",
	"2999-01-01T00:00:00Z", "1577836800000", "", "42", "true", "OPTIONS", "GET",
	"1234567", "ios", "android",
}

var goldenContextNames = []string{"user", "org", "device", "request", "", "ghost"}

var goldenContextFields = []string{
	"id", "email", "age", "tags", "plan", "created", "version", "a.b", "a",
	"key", "tier", "os", "status", "method", "",
}

var goldenEnv = map[string]string{
	"GOLD_STR":     "hello",
	"GOLD_INT":     "42",
	"GOLD_BAD_INT": "forty-two",
	"GOLD_DOUBLE":  "2.5",
	"GOLD_BOOL":    "true",
	"GOLD_LIST":    "a, b ,c",
	"GOLD_JSON":    `{"a":1,"b":[true,null]}`,
	"GOLD_DUR":     "PT5S",
	"GOLD_EMPTY":   "",
}

var goldenEnvNames = []string{
	"GOLD_STR", "GOLD_INT", "GOLD_BAD_INT", "GOLD_DOUBLE", "GOLD_BOOL",
	"GOLD_LIST", "GOLD_JSON", "GOLD_DUR", "GOLD_EMPTY", "GOLD_MISSING",
}

var goldenValueTypes = []string{
	"bool", "int", "double", "string", "log_level", "duration", "string_list", "json",
}

type goldenGen struct {
	r        *rand.Rand
	segments []string
}

func (g *goldenGen) chance(p float64) bool { return g.r.Float64() < p }

func (g *goldenGen) str() string { return goldenStrings[g.r.Intn(len(goldenStrings))] }

func (g *goldenGen) strs() []string {
	out := make([]string, g.r.Intn(4))
	for i := range out {
		out[i] = g.str()
	}
	return out
}

// plainValue returns the JSON "value" for a typed value of type vt.
func (g *goldenGen) plainValue(vt string) interface{} {
	switch vt {
	case "bool":
		return g.chance(0.5)
	case "int":
		switch g.r.Intn(6) {
		case 0:
			return "12"
		case 1:
			return "not-an-int"
		case 2:
			return 9007199254740993
		default:
			return g.r.Intn(1000) - 100
		}
	case "double":
		switch g.r.Intn(6) {
		case 0:
			return "2.5"
		case 1:
			return "not-a-double"
		case 2:
			return 3.0
		case 3:
			return 1e300
		default:
			return float64(g.r.Intn(1000)) / 8
		}
	case "string":
		return g.str()
	case "log_level":
		return []string{"TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}[g.r.Intn(6)]
	case "duration":
		return []string{"PT5S", "P1D", "PT0.5S", "garbage", ""}[g.r.Intn(5)]
	case "string_list":
		return g.strs()
	case "json":
		switch g.r.Intn(4) {
		case 0:
			return map[string]interface{}{"a": g.r.Intn(5), "nested": map[string]interface{}{"l": g.strs()}}
		case 1:
			return []interface{}{g.str(), g.r.Intn(9), g.chance(0.5), nil}
		case 2:
			return g.r.Intn(100)
		default:
			return map[string]interface{}{}
		}
	}
	return g.str()
}

// value returns a full typed value object for a config whose valueType is vt.
// depth stops weighted values nesting forever.
func (g *goldenGen) value(vt string, depth int) map[string]interface{} {
	roll := g.r.Float64()
	switch {
	case roll < 0.12:
		vt = goldenValueTypes[g.r.Intn(len(goldenValueTypes))] // type mismatch
	case roll < 0.30 && depth == 0:
		n := g.r.Intn(4)
		wvs := make([]interface{}, n)
		for i := range wvs {
			weight := g.r.Intn(1000)
			if g.chance(0.1) {
				weight = 0
			}
			wvs[i] = map[string]interface{}{"weight": weight, "value": g.value(vt, depth+1)}
		}
		wv := map[string]interface{}{"weightedValues": wvs}
		if g.chance(0.6) {
			wv["hashByPropertyName"] = goldenProps[g.r.Intn(len(goldenProps))]
		}
		return map[string]interface{}{"type": "weighted_values", "value": wv}
	case roll < 0.38:
		source := "ENV_VAR"
		if g.chance(0.1) {
			source = "OTHER"
		}
		out := map[string]interface{}{
			"type":  "provided",
			"value": map[string]interface{}{"source": source, "lookup": goldenEnvNames[g.r.Intn(len(goldenEnvNames))]},
		}
		if g.chance(0.3) {
			out["confidential"] = true
		}
		return out
	case roll < 0.40:
		return map[string]interface{}{"type": "mystery_type", "value": g.plainValue("json")}
	case roll < 0.42:
		return map[string]interface{}{"type": vt, "value": nil}
	}
	out := map[string]interface{}{"type": vt, "value": g.plainValue(vt)}
	if g.chance(0.05) {
		out["confidential"] = true
	}
	if g.chance(0.02) {
		// A retired field: since v3 it is an unknown member, ignored on read.
		out["decryptWith"] = "some.key"
	}
	return out
}

func (g *goldenGen) criterion() map[string]interface{} {
	op := goldenOperators[g.r.Intn(len(goldenOperators))]
	if g.chance(0.25) {
		op = []string{"PROP_IS_ONE_OF", "ALWAYS_TRUE", "IN_SEG", "PROP_GREATER_THAN_OR_EQUAL"}[g.r.Intn(4)]
	}
	c := map[string]interface{}{"operator": op}
	if !g.chance(0.05) {
		prop := goldenProps[g.r.Intn(len(goldenProps))]
		// The current-time properties resolve to the wall clock. Only pair
		// them with operators whose result cannot depend on the exact
		// millisecond, or the stream would differ from run to run.
		if strings.HasSuffix(prop, ".current-time") && !goldenClockSafe[op] {
			prop = "user.created"
		}
		c["propertyName"] = prop
	}
	if g.chance(0.05) {
		return c // no valueToMatch at all
	}
	var vtm map[string]interface{}
	switch {
	case g.chance(0.08):
		// Deliberately the wrong shape for the operator.
		vtm = g.value(goldenValueTypes[g.r.Intn(len(goldenValueTypes))], 1)
	case strings.Contains(op, "ONE_OF"):
		vtm = map[string]interface{}{"type": "string_list", "value": g.strs()}
	case op == "PROP_MATCHES" || op == "PROP_DOES_NOT_MATCH":
		vtm = map[string]interface{}{"type": "string", "value": []string{
			`^u\d$`, `.*@example\.com`, `(`, `pro|free`, ``, `^\d+$`,
		}[g.r.Intn(6)]}
	case op == "HIERARCHICAL_MATCH" || strings.Contains(op, "SEMVER"):
		vtm = map[string]interface{}{"type": "string", "value": g.str()}
	case op == "IN_INT_RANGE":
		rng := map[string]interface{}{}
		if g.chance(0.8) {
			rng["start"] = g.r.Intn(50)
		}
		if g.chance(0.8) {
			rng["end"] = 40 + g.r.Intn(500)
		}
		vtm = map[string]interface{}{"type": "int_range", "value": rng}
	case strings.Contains(op, "GREATER") || strings.Contains(op, "LESS"):
		if g.chance(0.5) {
			vtm = map[string]interface{}{"type": "int", "value": g.r.Intn(600)}
		} else {
			vtm = map[string]interface{}{"type": "double", "value": float64(g.r.Intn(600)) / 4}
		}
	case op == "PROP_BEFORE" || op == "PROP_AFTER":
		switch g.r.Intn(4) {
		case 0:
			vtm = map[string]interface{}{"type": "string", "value": "2020-01-01T00:00:00Z"}
		case 1:
			vtm = map[string]interface{}{"type": "string", "value": "2999-01-01T00:00:00Z"}
		case 2:
			vtm = map[string]interface{}{"type": "int", "value": 1577836800000}
		default:
			vtm = map[string]interface{}{"type": "string", "value": g.str()}
		}
	case op == "IN_SEG" || op == "NOT_IN_SEG":
		seg := "seg.missing"
		if len(g.segments) > 0 && !g.chance(0.1) {
			seg = g.segments[g.r.Intn(len(g.segments))]
		}
		vtm = map[string]interface{}{"type": "string", "value": seg}
	default:
		vtm = map[string]interface{}{"type": "string", "value": g.str()}
	}
	c["valueToMatch"] = vtm
	return c
}

func (g *goldenGen) rules(vt string) []interface{} {
	n := g.r.Intn(5)
	rules := make([]interface{}, 0, n)
	for i := 0; i < n; i++ {
		nc := g.r.Intn(4)
		crit := make([]interface{}, nc)
		for j := range crit {
			crit[j] = g.criterion()
		}
		if i == n-1 && g.chance(0.7) {
			crit = []interface{}{map[string]interface{}{"operator": "ALWAYS_TRUE"}}
		}
		rules = append(rules, map[string]interface{}{"criteria": crit, "value": g.value(vt, 0)})
	}
	return rules
}

func (g *goldenGen) envelope(t *testing.T) (*ConfigEnvelope, []string) {
	t.Helper()
	const nSegments, nConfigs = 24, 320
	for i := 0; i < nSegments; i++ {
		g.segments = append(g.segments, fmt.Sprintf("seg.%d", i))
	}
	var configs []interface{}
	var keys []string
	for _, key := range g.segments {
		keys = append(keys, key)
		configs = append(configs, map[string]interface{}{
			"id": "s-" + key, "key": key, "type": "segment", "valueType": "bool",
			"default": map[string]interface{}{"rules": g.rules("bool")},
		})
	}
	types := []string{"feature_flag", "config", "config", "log_level", "schema", ""}
	for i := 0; i < nConfigs; i++ {
		key := fmt.Sprintf("cfg.%d", i)
		keys = append(keys, key)
		cfgType := types[g.r.Intn(len(types))]
		vt := goldenValueTypes[g.r.Intn(len(goldenValueTypes))]
		switch cfgType {
		case "feature_flag":
			if g.chance(0.8) {
				vt = "bool"
			}
		case "log_level":
			vt = "log_level"
		}
		cfg := map[string]interface{}{
			"key": key, "type": cfgType, "valueType": vt,
			"sendToClientSdk": g.chance(0.3),
			"default":         map[string]interface{}{"rules": g.rules(vt)},
		}
		if !g.chance(0.1) {
			cfg["id"] = fmt.Sprintf("%d", 1000+i)
		}
		if g.chance(0.5) {
			envID := "Production"
			if g.chance(0.3) {
				envID = "Staging"
			}
			cfg["environment"] = map[string]interface{}{"id": envID, "rules": g.rules(vt)}
		}
		configs = append(configs, cfg)
	}
	keys = append(keys, "cfg.does-not-exist", "")
	raw, err := json.Marshal(map[string]interface{}{
		"configs": configs,
		"meta":    map[string]interface{}{"version": "golden-1", "environment": "Production"},
	})
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	env, err := decodeEnvelope(dec.Decode, slog.New(slog.NewTextHandler(discardWriter{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return env, keys
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

func (g *goldenGen) contextValue() interface{} {
	switch g.r.Intn(16) {
	case 0:
		return g.r.Intn(600)
	case 1:
		return int64(g.r.Intn(600))
	case 2:
		return float64(g.r.Intn(600)) / 4
	case 3:
		return float64(g.r.Intn(2000000))
	case 4:
		return g.chance(0.5)
	case 5:
		return g.strs()
	case 6:
		return []interface{}{g.str(), g.r.Intn(50), g.chance(0.5)}
	case 7:
		return nil
	case 8:
		return json.Number(fmt.Sprintf("%d", g.r.Intn(600)))
	case 9:
		return int64(1577836800000) + int64(g.r.Intn(3))*1000000000000
	case 10:
		return uint8(g.r.Intn(200))
	case 11:
		return float32(g.r.Intn(100))
	case 12:
		return map[string]interface{}{"k": g.str()}
	default:
		return g.str()
	}
}

func (g *goldenGen) contextSet() *ContextSet {
	if g.chance(0.04) {
		return nil
	}
	if g.chance(0.02) {
		return &ContextSet{} // zero value: nil data map
	}
	cs := NewContextSet()
	for _, name := range goldenContextNames {
		if !g.chance(0.45) {
			continue
		}
		if g.chance(0.03) {
			cs.SetNamedContext(&NamedContext{Name: name}) // nil Data map
			continue
		}
		data := map[string]interface{}{}
		for _, f := range goldenContextFields {
			if g.chance(0.4) {
				data[f] = g.contextValue()
			}
		}
		cs.WithNamedContextValues(name, data)
	}
	return cs
}

// goldenRecorder is a slog.Handler that writes level, message and attributes
// (except the stack of a recovered panic) to the golden stream.
type goldenRecorder struct{ out *bytes.Buffer }

func (h goldenRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h goldenRecorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h goldenRecorder) WithGroup(string) slog.Handler            { return h }
func (h goldenRecorder) Handle(_ context.Context, r slog.Record) error {
	fmt.Fprintf(h.out, "LOG %s %s", r.Level, r.Message)
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "stack" {
			fmt.Fprintf(h.out, " %s=%v", a.Key, a.Value)
		}
		return true
	})
	h.out.WriteByte('\n')
	return nil
}

func goldenJSON(v interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "!json:" + err.Error()
	}
	return string(b)
}

func goldenValue(v *Value) string {
	if v == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%s|%T|%s|conf=%v", v.Type, v.Value, goldenJSON(v.Value), v.Confidential)
}

func goldenErr(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func goldenContext(cs *ContextSet) string {
	if cs == nil {
		return "<nil>"
	}
	names := make([]string, 0, len(cs.data))
	for name := range cs.data {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "%q=", name)
		data := cs.data[name].Data
		fields := make([]string, 0, len(data))
		for f := range data {
			fields = append(fields, f)
		}
		sort.Strings(fields)
		for _, f := range fields {
			fmt.Fprintf(&b, "%q:%T(%v),", f, data[f], data[f])
		}
		b.WriteByte(';')
	}
	return b.String()
}

// goldenForeignResolver hides the SDK's resolver behind another type. The
// client then cannot assume the resolver ignores the context, so it builds the
// merged ContextSet for every read (the path a telemetry-enabled client also
// takes) instead of reading the global and call layers in place.
type goldenForeignResolver struct{ inner ValueResolver }

func (r goldenForeignResolver) ResolveValue(val *Value, configKey string, valueType ValueType, envID string, ctx *ContextSet) (*Value, error) {
	if ctx == nil {
		panic("merged path must pass the merged context to the resolver")
	}
	return r.inner.ResolveValue(val, configKey, valueType, envID, ctx)
}

// goldenRun evaluates every case and returns the full output stream. With
// forceMerged every client is pushed onto the merged-context path.
func goldenRun(t *testing.T, forceMerged bool) []byte {
	t.Helper()
	// Keep a developer's shell (direnv) from turning these into network
	// clients or injecting a dev context.
	for _, name := range []string{"QUONFIG_BACKEND_SDK_KEY", "QUONFIG_ENVIRONMENT", "QUONFIG_DEV_CONTEXT"} {
		t.Setenv(name, "")
	}
	g := &goldenGen{r: rand.New(rand.NewSource(goldenSeed))}
	envelope, keys := g.envelope(t)

	var out bytes.Buffer
	logger := slog.New(goldenRecorder{out: &out})
	lookup := func(name string) (string, bool) {
		v, ok := goldenEnv[name]
		return v, ok
	}

	globals := []*ContextSet{
		nil,
		NewContextSet().WithNamedContextValues("org", map[string]interface{}{"key": "acme", "tier": "pro", "id": 7}),
		NewContextSet().
			WithNamedContextValues("user", map[string]interface{}{"id": "u-global", "plan": "free"}).
			WithNamedContextValues("", map[string]interface{}{"key": "global-key", "plan": "pro"}),
	}
	clients := make([]*Client, len(globals))
	for i, global := range globals {
		opts := []Option{WithLogger(logger), WithEnvLookup(lookup)}
		if global != nil {
			opts = append(opts, WithGlobalContext(global))
		}
		c, err := NewClient(opts...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		c.installEnvelope(envelope, -1)
		goldenSeedEvaluator(c, int64(100+i))
		if forceMerged {
			c.mu.Lock()
			c.resolver = goldenForeignResolver{inner: c.resolver}
			c.mu.Unlock()
		}
		clients[i] = c
	}

	for n := 0; n < goldenCases; n++ {
		c := clients[g.r.Intn(len(clients))]
		key := keys[g.r.Intn(len(keys))]
		ctx := g.contextSet()

		fmt.Fprintf(&out, "CASE %d key=%q ctx=%s\n", n, key, goldenContext(ctx))

		d := c.EvaluateDetails(key, ctx)
		fmt.Fprintf(&out, " details v=%s reason=%s variant=%q code=%q msg=%q md=%s\n",
			goldenValue(d.Value), d.Reason, d.Variant, d.ErrorCode, d.ErrorMessage, goldenJSON(d.FlagMetadata))

		v, reason, found, err := c.EvaluateKey(key, ctx)
		fmt.Fprintf(&out, " key v=%s reason=%s found=%v err=%s\n", goldenValue(v), reason, found, goldenErr(err))

		s, ok, err := c.GetStringValue(key, ctx)
		fmt.Fprintf(&out, " string %q %v %s\n", s, ok, goldenErr(err))
		i, ok, err := c.GetIntValue(key, ctx)
		fmt.Fprintf(&out, " int %d %v %s\n", i, ok, goldenErr(err))
		b, ok, err := c.GetBoolValue(key, ctx)
		fmt.Fprintf(&out, " bool %v %v %s\n", b, ok, goldenErr(err))
		f, ok, err := c.GetFloatValue(key, ctx)
		fmt.Fprintf(&out, " float %v %v %s\n", f, ok, goldenErr(err))
		sl, ok, err := c.GetStringSliceValue(key, ctx)
		fmt.Fprintf(&out, " slice %s %v %s\n", goldenJSON(sl), ok, goldenErr(err))
		dur, ok, err := c.GetDurationValue(key, ctx)
		fmt.Fprintf(&out, " duration %v %v %s\n", dur, ok, goldenErr(err))
		j, ok, err := c.GetJSONValue(key, ctx)
		fmt.Fprintf(&out, " json %T %s %v %s\n", j, goldenJSON(j), ok, goldenErr(err))
		on, ok := c.FeatureIsOn(key, ctx)
		fmt.Fprintf(&out, " on %v %v\n", on, ok)

		if n%7 == 0 {
			// The context-bound client merges its own layers before the read.
			extra := g.contextSet()
			bound := c.WithContext(ctx).WithContext(extra)
			s, ok, err := bound.GetStringValue(key)
			on, onOK := bound.FeatureIsOn(key)
			fmt.Fprintf(&out, " bound extra=%s string %q %v %s on %v %v\n",
				goldenContext(extra), s, ok, goldenErr(err), on, onOK)
		}
	}
	return out.Bytes()
}

func TestEvaluationGolden(t *testing.T) {
	stream := goldenRun(t, false)
	if path := os.Getenv("QUONFIG_GOLDEN_DUMP"); path != "" {
		if err := os.WriteFile(path, stream, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d bytes of golden output to %s", len(stream), path)
	}
	sum := sha256.Sum256(stream)
	got := hex.EncodeToString(sum[:])
	if got != goldenWantHash {
		t.Fatalf("golden evaluation output changed:\n  got  %s\n  want %s\n"+
			"Observable evaluation behavior differs from the pinned corpus. "+
			"Dump both commits with QUONFIG_GOLDEN_DUMP and diff them before updating the hash.",
			got, goldenWantHash)
	}
}

// TestEvaluationGoldenMergedPath runs the same corpus with every read forced
// onto the merged-context path. Both paths must produce the pinned stream:
// reading the global and call contexts in place is only an optimization of
// Merge(global, call).
func TestEvaluationGoldenMergedPath(t *testing.T) {
	sum := sha256.Sum256(goldenRun(t, true))
	if got := hex.EncodeToString(sum[:]); got != goldenWantHash {
		t.Fatalf("merged-context path diverged from the golden corpus:\n  got  %s\n  want %s", got, goldenWantHash)
	}
}

// TestEvaluationGoldenIsDeterministic guards the golden test itself: two runs
// in one process must produce the same bytes, or the pinned hash means nothing.
func TestEvaluationGoldenIsDeterministic(t *testing.T) {
	a := sha256.Sum256(goldenRun(t, false))
	b := sha256.Sum256(goldenRun(t, false))
	if a != b {
		t.Fatal("two golden runs in one process produced different output")
	}
}
