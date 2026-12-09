package quonfig

import (
	"math/rand"
	"strings"
	"sync"
	"testing"
)

// Tests for the evaluation hot-path rework (qfg-d20qz): the per-evaluator
// conversion cache, the in-place global/call context view, and the typed
// getters' lean read. TestEvaluationGolden covers their combined behavior;
// these pin each piece on its own.

// splitAtFirstDotReference is the strings.SplitN implementation that
// splitAtFirstDot replaced.
func splitAtFirstDotReference(input string) (string, string) {
	parts := strings.SplitN(input, ".", 2)
	if len(parts) == 1 {
		return "", parts[0]
	}
	return parts[0], parts[1]
}

func TestSplitAtFirstDotMatchesReference(t *testing.T) {
	inputs := []string{"", ".", "..", "a", "a.", ".a", "a.b", "a.b.c", "user.email", "a..b", "…", "é.ü"}
	r := rand.New(rand.NewSource(1))
	alphabet := []rune{'a', 'b', '.', '.', 'é', ' '}
	for i := 0; i < 5000; i++ {
		var b strings.Builder
		for n := r.Intn(8); n > 0; n-- {
			b.WriteRune(alphabet[r.Intn(len(alphabet))])
		}
		inputs = append(inputs, b.String())
	}
	for _, in := range inputs {
		wantName, wantKey := splitAtFirstDotReference(in)
		gotName, gotKey := splitAtFirstDot(in)
		if gotName != wantName || gotKey != wantKey {
			t.Fatalf("splitAtFirstDot(%q) = (%q, %q), want (%q, %q)", in, gotName, gotKey, wantName, wantKey)
		}
	}
}

func FuzzSplitAtFirstDot(f *testing.F) {
	for _, seed := range []string{"", "a.b", "a.b.c", ".", "no-dot"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		wantName, wantKey := splitAtFirstDotReference(in)
		gotName, gotKey := splitAtFirstDot(in)
		if gotName != wantName || gotKey != wantKey {
			t.Fatalf("splitAtFirstDot(%q) = (%q, %q), want (%q, %q)", in, gotName, gotKey, wantName, wantKey)
		}
	})
}

// TestContextViewMatchesMerge checks that the in-place view answers every
// lookup exactly as the merged ContextSet does, for random layer pairs
// including nil sets, zero-value sets, empty sets and nil Data maps.
func TestContextViewMatchesMerge(t *testing.T) {
	g := &goldenGen{r: rand.New(rand.NewSource(7))}
	props := append([]string{}, goldenProps...)
	for _, name := range goldenContextNames {
		for _, field := range goldenContextFields {
			props = append(props, name+"."+field)
		}
	}
	for i := 0; i < 5000; i++ {
		global, call := g.contextSet(), g.contextSet()
		if i%11 == 0 {
			global = NewContextSet() // non-nil but empty
		}
		if i%13 == 0 {
			call = NewContextSet()
		}
		merged := Merge(global, call)
		view := contextView(global, call)
		for _, prop := range props {
			wantVal, wantOK := merged.GetContextValue(prop)
			gotVal, gotOK := view.GetContextValue(prop)
			if gotOK != wantOK || goldenJSON(gotVal) != goldenJSON(wantVal) {
				t.Fatalf("case %d prop %q: view = (%v, %v), merged = (%v, %v)\nglobal=%s\ncall=%s",
					i, prop, gotVal, gotOK, wantVal, wantOK, goldenContext(global), goldenContext(call))
			}
		}
	}
}

func hotPathEnvelope(version, greeting string) *ConfigEnvelope {
	return &ConfigEnvelope{
		Meta: Meta{Version: version, Environment: "Production"},
		Configs: []ConfigResponse{
			{
				Key: "greeting", ValueType: ValueTypeString,
				Default: RuleSet{Rules: []Rule{
					{
						Criteria: []Criterion{{
							Operator:     "IN_SEG",
							ValueToMatch: &Value{Type: ValueTypeString, Value: "seg.beta"},
						}},
						Value: Value{Type: ValueTypeString, Value: "beta-" + greeting},
					},
					{Criteria: []Criterion{{Operator: "ALWAYS_TRUE"}},
						Value: Value{Type: ValueTypeString, Value: greeting}},
				}},
			},
			{
				Key: "seg.beta", Type: ConfigTypeSegment, ValueType: ValueTypeBool,
				Default: RuleSet{Rules: []Rule{
					{
						Criteria: []Criterion{{
							Operator:     "PROP_IS_ONE_OF",
							PropertyName: "user.plan",
							ValueToMatch: &Value{Type: ValueTypeStringList, Value: []string{greeting + "-plan"}},
						}},
						Value: Value{Type: ValueTypeBool, Value: true},
					},
					{Criteria: []Criterion{{Operator: "ALWAYS_TRUE"}},
						Value: Value{Type: ValueTypeBool, Value: false}},
				}},
			},
		},
	}
}

func hotPathClient(t testing.TB, opts ...Option) *Client {
	t.Helper()
	for _, name := range []string{"QUONFIG_BACKEND_SDK_KEY", "QUONFIG_ENVIRONMENT", "QUONFIG_DEV_CONTEXT"} {
		t.Setenv(name, "")
	}
	c, err := NewClient(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// TestConversionCacheDoesNotOutliveInstall: a new install must be evaluated
// from its own configs, for the config read directly and for the segment it
// reaches through IN_SEG, however many times the old install was read.
func TestConversionCacheDoesNotOutliveInstall(t *testing.T) {
	c := hotPathClient(t)
	planCtx := func(plan string) *ContextSet {
		return NewContextSet().WithNamedContextValues("user", map[string]interface{}{"plan": plan})
	}
	read := func(ctx *ContextSet) string {
		t.Helper()
		v, ok, err := c.GetStringValue("greeting", ctx)
		if err != nil || !ok {
			t.Fatalf("GetStringValue: %q %v %v", v, ok, err)
		}
		return v
	}

	c.installEnvelope(hotPathEnvelope("v1", "hello"), -1)
	for i := 0; i < 3; i++ {
		if got := read(nil); got != "hello" {
			t.Fatalf("v1 read %d = %q, want hello", i, got)
		}
		if got := read(planCtx("hello-plan")); got != "beta-hello" {
			t.Fatalf("v1 segment read %d = %q, want beta-hello", i, got)
		}
	}

	c.installEnvelope(hotPathEnvelope("v2", "hola"), -1)
	if got := read(nil); got != "hola" {
		t.Fatalf("after reinstall read = %q, want hola", got)
	}
	if got := read(planCtx("hola-plan")); got != "beta-hola" {
		t.Fatalf("after reinstall the segment rule = %q, want beta-hola", got)
	}
	if got := read(planCtx("hello-plan")); got != "hola" {
		t.Fatalf("after reinstall the old segment membership still matched: %q", got)
	}
}

func syncMapLen(m *sync.Map) int {
	n := 0
	m.Range(func(_, _ any) bool { n++; return true })
	return n
}

// TestConversionCacheOnlyHoldsStoreConfigs: the cache holds one entry per
// config the store owns that has been evaluated, and never an entry for a
// config handed in from elsewhere, so it cannot grow past the store.
func TestConversionCacheOnlyHoldsStoreConfigs(t *testing.T) {
	c := hotPathClient(t)
	c.installEnvelope(hotPathEnvelope("v1", "hello"), -1)
	e := c.evaluator.(*runtimeEvaluator)

	if n := syncMapLen(&e.converted); n != 0 {
		t.Fatalf("cache has %d entries before any read, want 0", n)
	}
	for i := 0; i < 50; i++ {
		_, _, _ = c.GetStringValue("greeting", nil)
	}
	if n := syncMapLen(&e.converted); n != 2 { // greeting + the segment it references
		t.Fatalf("cache has %d entries after reading greeting, want 2", n)
	}

	// A copy of a stored config is a different pointer under the same key.
	owned, _ := c.store.Get("greeting")
	for i := 0; i < 50; i++ {
		foreign := *owned
		got := e.EvaluateConfigResponse(&foreign, "Production", nil)
		if got == nil || got.Value == nil || got.Value.Value != "hello" {
			t.Fatalf("foreign config evaluated to %+v", got)
		}
	}
	// So is a config whose key the store does not have at all.
	stray := &ConfigResponse{Key: "not-in-store", ValueType: ValueTypeString, Default: RuleSet{Rules: []Rule{
		{Criteria: []Criterion{{Operator: "ALWAYS_TRUE"}}, Value: Value{Type: ValueTypeString, Value: "stray"}},
	}}}
	if got := e.EvaluateConfigResponse(stray, "", nil); got == nil || got.Value == nil || got.Value.Value != "stray" {
		t.Fatalf("stray config evaluated to %+v", got)
	}
	if n := syncMapLen(&e.converted); n != 2 {
		t.Fatalf("cache has %d entries after evaluating configs the store does not own, want 2", n)
	}
}

// TestConcurrentReadsAcrossInstalls reads from many goroutines while configs
// are reinstalled. Run under -race it checks the cache and the in-place
// context view for data races; each read must see one of the installed values.
func TestConcurrentReadsAcrossInstalls(t *testing.T) {
	global := NewContextSet().WithNamedContextValues("org", map[string]interface{}{"key": "acme"})
	c := hotPathClient(t, WithGlobalContext(global))
	c.installEnvelope(hotPathEnvelope("v0", "g0"), -1)

	valid := map[string]bool{}
	for i := 0; i < 20; i++ {
		g := "g" + string(rune('0'+i%10))
		valid[g], valid["beta-"+g] = true, true
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ctx := NewContextSet().WithNamedContextValues("user", map[string]interface{}{"plan": "g3-plan", "id": w})
			for {
				select {
				case <-stop:
					return
				default:
				}
				v, ok, err := c.GetStringValue("greeting", ctx)
				if err != nil || !ok || !valid[v] {
					t.Errorf("read = %q %v %v", v, ok, err)
					return
				}
				if d := c.EvaluateDetails("greeting", ctx); d.Value == nil || d.FlagMetadata == nil || d.Variant == "" {
					t.Errorf("details = %+v", d)
					return
				}
			}
		}(w)
	}
	for i := 1; i < 200; i++ {
		c.installEnvelope(hotPathEnvelope("v", "g"+string(rune('0'+i%10))), -1)
	}
	close(stop)
	wg.Wait()
}

// TestTypedReadMatchesDetails: the typed getters skip building Variant and
// FlagMetadata. The value and error they return must be the ones
// EvaluateDetails reports, and EvaluateDetails must still carry the metadata.
func TestTypedReadMatchesDetails(t *testing.T) {
	c := hotPathClient(t)
	c.installEnvelope(hotPathEnvelope("v1", "hello"), -1)
	ctx := NewContextSet().WithNamedContextValues("user", map[string]interface{}{"plan": "hello-plan"})

	v, found, err := c.resolve("greeting", ctx)
	d := c.EvaluateDetails("greeting", ctx)
	if err != nil || !found || v == nil || d.Value == nil || v.Value != d.Value.Value {
		t.Fatalf("resolve = %+v %v %v, details = %+v", v, found, err, d)
	}
	if d.Variant != "targeting:0" || d.Reason != ReasonTargetingMatch {
		t.Fatalf("details variant/reason = %q %s", d.Variant, d.Reason)
	}
	if d.FlagMetadata["ruleIndex"] != int64(0) || d.FlagMetadata["environment"] != "Production" {
		t.Fatalf("details metadata = %v", d.FlagMetadata)
	}

	if _, found, err := c.resolve("missing", ctx); found || err != ErrNotFound {
		t.Fatalf("resolve(missing) = %v %v", found, err)
	}
}

// logLevelEnvelope is the shape of a per-request log-level document: a numeric
// rule, two one-of rules (one of them a 50/50 weighted value with no hash
// property) and a catch-all.
func logLevelEnvelope() *ConfigEnvelope {
	level := func(l string) Value { return Value{Type: ValueTypeLogLevel, Value: l} }
	oneOf := func(prop, v string) []Criterion {
		return []Criterion{{
			Operator: "PROP_IS_ONE_OF", PropertyName: prop,
			ValueToMatch: &Value{Type: ValueTypeStringList, Value: []string{v}},
		}}
	}
	return &ConfigEnvelope{
		Meta: Meta{Version: "v1", Environment: "Production"},
		Configs: []ConfigResponse{{
			ID: "17", Key: "log-level.app", Type: ConfigTypeLogLevel, ValueType: ValueTypeLogLevel,
			Default: RuleSet{Rules: []Rule{
				{
					Criteria: []Criterion{{
						Operator: "PROP_GREATER_THAN_OR_EQUAL", PropertyName: "request.status",
						ValueToMatch: &Value{Type: ValueTypeInt, Value: int64(400)},
					}},
					Value: level("DEBUG"),
				},
				{Criteria: oneOf("request.method", "OPTIONS"), Value: level("WARN")},
				{
					Criteria: oneOf("request.route", "eval-with-context"),
					Value: Value{Type: ValueTypeWeightedValues, Value: &WeightedValuesData{
						WeightedValues: []WeightedValue{
							{Weight: 50000, Value: level("INFO")},
							{Weight: 50000, Value: level("WARN")},
						},
					}},
				},
				{Criteria: []Criterion{{Operator: "ALWAYS_TRUE"}}, Value: level("DEBUG")},
			}},
		}},
	}
}

var logLevelRequests = []struct {
	name, method, route string
	status              int
}{
	{"status500_rule0", "GET", "configs", 500},
	{"options204_rule1", "OPTIONS", "configs", 204},
	{"evalWithContext200_weighted", "GET", "eval-with-context", 200},
	{"configs200_catchAll", "GET", "configs", 200},
}

// logLevelEnvelope and logLevelRequests stay for the context-telemetry dedupe
// tests (telemetry_context_dedupe_test.go). The allocation guard and the
// benchmark below read the same document from integration-test-data bench/
// (scenario log-level) instead.

// logLevelBenchClient loads integration-test-data bench/workspace through the
// public datadir loader with the log-level scenario's global context, and
// returns it with the scenario. Telemetry is off (no SDK key), as it was for
// the inline envelope these replace.
func logLevelBenchClient(t testing.TB) (*Client, benchScenario) {
	t.Helper()
	f, workspace := loadBenchScenarios(t)
	sc := f.scenario(t, "log-level")
	c := hotPathClient(t,
		WithDataDir(workspace),
		WithEnvironment(f.Environment),
		WithGlobalContext(benchContextSet(sc.GlobalContext)),
		WithQuonfigUserContext(false),
	)
	for _, bc := range sc.Cases {
		ctx := benchContextSet(bc.Context)
		reads := 1
		if len(bc.Expected.OneOf) > 0 {
			reads = 200
		}
		for i := 0; i < reads; i++ {
			v, ok, err := c.GetStringValue(sc.Key, ctx)
			if !benchExpectedOK(bc, v, ok, err) {
				t.Fatalf("log-level case %s: read = %q %v %v, want %+v", bc.ID, v, ok, err, bc.Expected)
			}
		}
	}
	return c, sc
}

// TestLogLevelLookupAllocations keeps the hot path from quietly regressing.
// Before qfg-d20qz one of these reads cost 23 to 27 allocations with the
// context already built (31 to 35 including it). The ceilings sit just above
// what the reworked path needs.
func TestLogLevelLookupAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not meaningful under the race detector")
	}
	c, sc := logLevelBenchClient(t)
	if len(sc.Cases) != 4 {
		t.Fatalf("log-level scenario has %d cases, want 4 (a-d)", len(sc.Cases))
	}
	for _, bc := range sc.Cases {
		ctx := benchContextSet(bc.Context)
		allocs := testing.AllocsPerRun(200, func() {
			if _, ok, err := c.GetStringValue(sc.Key, ctx); err != nil || !ok {
				t.Fatalf("read failed: %v %v", ok, err)
			}
		})
		const ceiling = 8
		if allocs > ceiling {
			t.Errorf("case %s: %.0f allocations per read, want at most %d", bc.ID, allocs, ceiling)
		}
		t.Logf("case %s: %.0f allocations per read", bc.ID, allocs)
	}
}

func BenchmarkLogLevelLookup(b *testing.B) {
	c, sc := logLevelBenchClient(b)
	for _, bc := range sc.Cases {
		build := benchContextBuilder(bc.Context)
		b.Run(bc.ID, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				// The context is built per call, as a request middleware does.
				_, _, _ = c.GetStringValue(sc.Key, build())
			}
		})
		b.Run(bc.ID+"/contextReused", func(b *testing.B) {
			ctx := build()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, _, _ = c.GetStringValue(sc.Key, ctx)
			}
		})
	}
}
