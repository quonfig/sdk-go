package quonfig

import (
	"encoding/json"
	"log/slog"
	"math/rand"
	"reflect"
	"sort"
	"testing"
	"time"
)

// Client-level tests for the pre-queue telemetry context dedupe (qfg-d20qz).
// internal/telemetry has the exhaustive comparison of the submitter with and
// without it; these check the client wiring on top: the fingerprint the
// client computes from the global and call layers, and that a client with the
// dedupe posts the same telemetry as one that records every context.

func dedupeTestClient(t *testing.T, rec *telemetryPostRecorder, mode ContextTelemetryMode, dedupe bool, envelope *ConfigEnvelope) *Client {
	t.Helper()
	for _, name := range []string{"QUONFIG_BACKEND_SDK_KEY", "QUONFIG_ENVIRONMENT", "QUONFIG_DEV_CONTEXT"} {
		t.Setenv(name, "")
	}
	global := NewContextSet().
		WithNamedContextValues("app", map[string]interface{}{"key": "api", "role": "primary"}).
		WithNamedContextValues("org", map[string]interface{}{"key": "acme", "tier": "pro"})
	c, err := NewClient(
		WithSdkKey("test-backend-key"),
		WithDataDir(telemetryWorkspaceFixture(t)),
		WithEnvironment("Production"),
		WithTelemetryURL(rec.server.URL),
		WithTelemetrySyncInterval(time.Hour), // the test ticks by hand
		WithContextTelemetryMode(mode),
		WithGlobalContext(global),
		WithLogger(slog.New(slog.NewTextHandler(discardWriter{}, nil))),
		WithEnvLookup(func(name string) (string, bool) { v, ok := goldenEnv[name]; return v, ok }),
		func(o *Options) error { o.testDisableTelemetryContextDedupe = !dedupe; return nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if c.telemetry == nil {
		t.Fatal("telemetry is not running")
	}
	c.installEnvelope(envelope, -1)
	goldenSeedEvaluator(c, 99)
	return c
}

// awaitTelemetryIdle waits until the consumer has aggregated everything
// recorded so far.
func awaitTelemetryIdle(t *testing.T, clients ...*Client) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for _, c := range clients {
		for c.telemetry.submitter.PendingRecords() != 0 {
			if time.Now().After(deadline) {
				t.Fatal("telemetry queue did not drain")
			}
			time.Sleep(20 * time.Microsecond)
		}
	}
}

// canonicalTelemetry reduces a POST body to what must match between two
// clients: it drops the per-client instance hash and wall-clock fields and
// sorts every array (the aggregators emit map order).
func canonicalTelemetry(t *testing.T, body string) string {
	t.Helper()
	var v interface{}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("telemetry body is not JSON: %v", err)
	}
	var norm func(v interface{}) interface{}
	norm = func(v interface{}) interface{} {
		switch x := v.(type) {
		case map[string]interface{}:
			for _, drop := range []string{"instanceHash", "start", "end", "timestamp"} {
				delete(x, drop)
			}
			for k, e := range x {
				x[k] = norm(e)
			}
			return x
		case []interface{}:
			for i, e := range x {
				x[i] = norm(e)
			}
			sort.Slice(x, func(i, j int) bool { return goldenJSON(x[i]) < goldenJSON(x[j]) })
			return x
		}
		return v
	}
	return goldenJSON(norm(v))
}

func lastPost(t *testing.T, rec *telemetryPostRecorder, want int) string {
	t.Helper()
	posts, _ := rec.snapshot()
	if len(posts) != want {
		t.Fatalf("recorder has %d POSTs, want %d", len(posts), want)
	}
	return posts[len(posts)-1]
}

// TestTelemetryContextDedupeMatchesAlwaysRecording runs the golden corpus's
// configs and contexts, plus a pool of plain repeated contexts, through two
// clients: one with the dedupe and one that records every context. Each
// flushed window must carry the same evaluation summaries, context shapes and
// example contexts.
func TestTelemetryContextDedupeMatchesAlwaysRecording(t *testing.T) {
	for _, mode := range []ContextTelemetryMode{ContextTelemetryPeriodicExample, ContextTelemetryShapes} {
		t.Run(string(mode), func(t *testing.T) {
			g := &goldenGen{r: rand.New(rand.NewSource(goldenSeed + 1))}
			envelope, keys := g.envelope(t)

			recDedupe, recAlways := newTelemetryPostRecorder(t), newTelemetryPostRecorder(t)
			deduped := dedupeTestClient(t, recDedupe, mode, true, envelope)
			always := dedupeTestClient(t, recAlways, mode, false, envelope)

			plain := make([]*ContextSet, 12)
			for i := range plain {
				plain[i] = NewContextSet().
					WithNamedContextValues("user", map[string]interface{}{
						"key": []string{"u1", "u2", "u3"}[i%3], "plan": []string{"free", "pro"}[i%2], "age": 20 + i%4,
					}).
					WithNamedContextValues("request", map[string]interface{}{
						"status": []int{200, 204, 500}[i%3], "method": "GET", "tags": []string{"a"},
					})
			}

			skipped, windows := 0, 0
			for n := 0; n < 3000; n++ {
				key := keys[g.r.Intn(len(keys))]
				var ctx *ContextSet
				if g.chance(0.6) {
					ctx = plain[g.r.Intn(len(plain))]
				} else {
					ctx = g.contextSet()
				}

				if _, recorded := deduped.telemetry.contextRecorded(deduped.opts.GlobalContext, ctx); recorded {
					skipped++
				}
				for _, c := range []*Client{deduped, always} {
					if n%2 == 0 {
						c.EvaluateDetails(key, ctx)
					} else {
						_, _, _ = c.GetStringValue(key, ctx)
					}
				}
				awaitTelemetryIdle(t, deduped, always)

				if n%400 == 399 {
					deduped.telemetry.submitter.Tick()
					always.telemetry.submitter.Tick()
					windows++
					got := canonicalTelemetry(t, lastPost(t, recDedupe, windows))
					want := canonicalTelemetry(t, lastPost(t, recAlways, windows))
					if got != want {
						t.Fatalf("window %d differs\nwith dedupe:      %s\nalways recording: %s", windows, got, want)
					}
				}
			}
			if skipped < 500 {
				t.Fatalf("only %d of 3000 evaluations skipped the context record; the comparison is close to vacuous", skipped)
			}
			t.Logf("%d of 3000 evaluations skipped the context record; %d windows identical", skipped, windows)
		})
	}
}

// TestContextRecordedFingerprintsTheMergedContext: the fingerprint the client
// computes from the global and call layers in place must be the fingerprint
// of Merge(global, call), which is what gets recorded.
func TestContextRecordedFingerprintsTheMergedContext(t *testing.T) {
	rec := newTelemetryPostRecorder(t)
	c := dedupeTestClient(t, rec, ContextTelemetryPeriodicExample, true, hotPathEnvelope("v1", "hello"))
	g := &goldenGen{r: rand.New(rand.NewSource(3))}
	valid := 0
	for i := 0; i < 5000; i++ {
		global, call := g.contextSet(), g.contextSet()
		layered, _ := c.telemetry.contextRecorded(global, call)
		merged, _ := c.telemetry.contextRecorded(nil, Merge(global, call))
		if layered != merged {
			t.Fatalf("case %d: fingerprint of the layers differs from the merged context\nglobal=%s\ncall=%s",
				i, goldenContext(global), goldenContext(call))
		}
		if layered.Valid() {
			valid++
		}
	}
	if valid == 0 {
		t.Fatal("no generated context was fingerprinted; the comparison is vacuous")
	}
}

// TestFingerprintedTypesPassThroughTheTelemetryCopy ties the fingerprinter to
// the client's context copy: every Go type the fingerprint covers must reach
// the aggregators as a value of the same type, so the fingerprint (taken from
// the caller's values) describes what the aggregators see.
func TestFingerprintedTypesPassThroughTheTelemetryCopy(t *testing.T) {
	rec := newTelemetryPostRecorder(t)
	c := dedupeTestClient(t, rec, ContextTelemetryPeriodicExample, true, hotPathEnvelope("v1", "hello"))
	covered := []interface{}{
		nil, "", "a", true, false, 0, -3, int32(4), int64(5), float32(1.5), 2.5,
		[]string(nil), []string{}, []string{"a", "b"},
	}
	for _, v := range covered {
		ctx := NewContextSet().WithNamedContextValues("user", map[string]interface{}{"field": v})
		if fp, _ := c.telemetry.contextRecorded(nil, ctx); !fp.Valid() {
			t.Errorf("%T (%#v) is not fingerprinted", v, v)
		}
		copied, ok := telemetryContextValue(v)
		if !ok {
			t.Errorf("%T (%#v) is dropped by the telemetry copy", v, v)
			continue
		}
		if reflect.TypeOf(copied) != reflect.TypeOf(v) {
			t.Errorf("%T (%#v) reaches telemetry as %T", v, v, copied)
		}
	}

	type plan string
	notCovered := []interface{}{
		uint8(1), int8(1), int16(1), uint(1), uint64(1), plan("pro"), time.Unix(0, 0),
		map[string]interface{}{"a": 1}, []interface{}{"a"}, []int{1}, json.Number("1"),
	}
	for _, v := range notCovered {
		ctx := NewContextSet().WithNamedContextValues("user", map[string]interface{}{"field": v})
		if fp, recorded := c.telemetry.contextRecorded(nil, ctx); fp.Valid() || recorded {
			t.Errorf("%T must always be recorded, got fingerprint valid=%v recorded=%v", v, fp.Valid(), recorded)
		}
	}
}

// TestTelemetryContextSkipLifecycle walks one context through the client: it
// is recorded on first sight, skipped while the window holds it, and recorded
// again after a flush, so every window reports it.
func TestTelemetryContextSkipLifecycle(t *testing.T) {
	rec := newTelemetryPostRecorder(t)
	c := dedupeTestClient(t, rec, ContextTelemetryPeriodicExample, true, logLevelEnvelope())
	ctx := NewContextSet().WithNamedContextValues("request", map[string]interface{}{
		"status": 204, "method": "OPTIONS", "route": "configs",
	})
	global := c.opts.GlobalContext
	read := func() {
		t.Helper()
		if _, ok, err := c.GetStringValue("log-level.app", ctx); err != nil || !ok {
			t.Fatalf("read failed: %v %v", ok, err)
		}
		awaitTelemetryIdle(t, c)
	}

	if _, recorded := c.telemetry.contextRecorded(global, ctx); recorded {
		t.Fatal("context reported as recorded before the first evaluation")
	}
	read()
	if _, recorded := c.telemetry.contextRecorded(global, ctx); !recorded {
		t.Fatal("context not reported as recorded after the first evaluation")
	}
	for i := 0; i < 100; i++ {
		read()
	}

	for window := 1; window <= 3; window++ {
		c.telemetry.submitter.Tick()
		body := lastPost(t, rec, window)
		var payload struct {
			Events []struct {
				ContextShapes *struct {
					Shapes []struct {
						Name string `json:"name"`
					} `json:"shapes"`
				} `json:"contextShapes"`
			} `json:"events"`
		}
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, e := range payload.Events {
			if e.ContextShapes != nil {
				for _, s := range e.ContextShapes.Shapes {
					names[s.Name] = true
				}
			}
		}
		if !names["request"] || !names["app"] || !names["org"] {
			t.Fatalf("window %d is missing context shapes: %v\n%s", window, names, body)
		}
		if _, recorded := c.telemetry.contextRecorded(global, ctx); recorded {
			t.Fatalf("window %d: context still reported as recorded right after the flush", window)
		}
		for i := 0; i < 20; i++ {
			read()
		}
	}
}

// TestLogLevelLookupAllocationsWithTelemetry: with telemetry on, a repeated
// context no longer costs a merge, a deep copy and a queue send per read.
func TestLogLevelLookupAllocationsWithTelemetry(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not meaningful under the race detector")
	}
	rec := newTelemetryPostRecorder(t)
	c := dedupeTestClient(t, rec, ContextTelemetryPeriodicExample, true, logLevelEnvelope())
	for _, req := range logLevelRequests {
		ctx := NewContextSet().WithNamedContextValues("request", map[string]interface{}{
			"status": req.status, "method": req.method, "route": req.route,
		})
		_, _, _ = c.GetStringValue("log-level.app", ctx)
		awaitTelemetryIdle(t, c)
		allocs := testing.AllocsPerRun(200, func() {
			if _, ok, err := c.GetStringValue("log-level.app", ctx); err != nil || !ok {
				t.Fatalf("read failed: %v %v", ok, err)
			}
		})
		const ceiling = 8
		if allocs > ceiling {
			t.Errorf("%s: %.0f allocations per read with telemetry on, want at most %d", req.name, allocs, ceiling)
		}
		t.Logf("%s: %.0f allocations per read with telemetry on", req.name, allocs)
	}
}

// TestTelemetryContextSkipSurvivesQueuedSummaries covers ordinary configs,
// whose every evaluation queues an evaluation summary. Those summaries must
// not hold up the skip: once the context has been aggregated, every repeat
// read skips, with no waiting for the queue to drain in between.
func TestTelemetryContextSkipSurvivesQueuedSummaries(t *testing.T) {
	g := &goldenGen{r: rand.New(rand.NewSource(goldenSeed + 2))}
	envelope, keys := g.envelope(t)
	rec := newTelemetryPostRecorder(t)
	c := dedupeTestClient(t, rec, ContextTelemetryPeriodicExample, true, envelope)
	ctx := NewContextSet().WithNamedContextValues("user", map[string]interface{}{"key": "u1", "plan": "pro"})

	_, _, _ = c.GetStringValue(keys[0], ctx)
	awaitTelemetryIdle(t, c)

	const reads = 2000
	skipped := 0
	for n := 0; n < reads; n++ {
		if _, recorded := c.telemetry.contextRecorded(c.opts.GlobalContext, ctx); recorded {
			skipped++
		}
		c.EvaluateDetails(keys[n%len(keys)], ctx)
	}
	if skipped != reads {
		t.Fatalf("%d of %d repeat reads skipped the context record, want all", skipped, reads)
	}
}
