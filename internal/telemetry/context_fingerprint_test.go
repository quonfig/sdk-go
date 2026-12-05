package telemetry

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"testing"
	"time"
)

// Tests for the pre-queue context dedupe (qfg-d20qz). The claim under test:
// skipping a record that ContextRecorded reports as already taken in never
// changes what the submitter sends.

type dedupeClock struct{ t time.Time }

func (f *dedupeClock) now() time.Time { return f.t }

// dedupeHarness drives one Submitter the way the client does: fingerprint the
// context, ask ContextRecorded, and record only when the answer is no. The
// consumer goroutine is never started; the test drains the queue itself, so
// every run is deterministic.
type dedupeHarness struct {
	s       *Submitter
	mode    string
	skipped int
}

// smallCaps shrinks the example caps so the cap paths run. shapeCap, when
// positive, shrinks the shape cap as well; the differential test leaves it
// alone because which fields a full shape aggregator keeps depends on map
// iteration order, so two submitters fed the same contexts legitimately
// differ there, with or without dedupe.
func newDedupeHarness(mode string, dedupe bool, clock *dedupeClock, smallCaps bool, shapeCap int) *dedupeHarness {
	cfg := Config{
		APIKey:                     "test-key",
		TelemetryURL:               "http://127.0.0.1:1",
		ContextTelemetryMode:       mode,
		CollectEvaluationSummaries: true,
		DisableContextDedupe:       !dedupe,
	}
	if smallCaps {
		cfg.MaxExampleContexts = 3
		cfg.MaxExampleContextsSeen = 6
	}
	if shapeCap > 0 {
		cfg.MaxContextShapeFields = shapeCap
	}
	s := NewSubmitter(cfg)
	if s.exampleAggregator != nil {
		s.exampleAggregator.now = clock.now
	}
	return &dedupeHarness{s: s, mode: mode}
}

func (h *dedupeHarness) fingerprint(contexts map[string]map[string]interface{}) ContextFingerprint {
	f := h.s.NewContextFingerprinter()
	for name, props := range contexts {
		f.BeginContext(name)
		for field, value := range props {
			f.Field(field, value)
		}
		f.EndContext()
	}
	return f.Sum()
}

func (h *dedupeHarness) record(contexts map[string]map[string]interface{}) {
	fp := h.fingerprint(contexts)
	if h.s.ContextRecorded(fp) {
		h.skipped++
		return
	}
	// Hand over a copy, converted the way the client converts for this mode.
	data := ContextData{Contexts: make(map[string]map[string]interface{}, len(contexts)), Fingerprint: fp}
	for name, props := range contexts {
		out := make(map[string]interface{}, len(props))
		for field, value := range props {
			if h.mode == "shapes_only" {
				value = ShapeValue(value)
			}
			out[field] = value
		}
		data.Contexts[name] = out
	}
	h.s.RecordContext(data)
}

// contextWindow is the context part of one serialized window, in a canonical
// order (the aggregators emit map order).
func contextWindow(t *testing.T, body []byte) string {
	t.Helper()
	if body == nil {
		return "<empty window>"
	}
	var payload TelemetryEvents
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("window is not valid JSON: %v", err)
	}
	var lines []string
	for _, event := range payload.Events {
		if event.ContextShapes != nil {
			for _, shape := range event.ContextShapes.Shapes {
				b, _ := json.Marshal(shape)
				lines = append(lines, "shape "+string(b))
			}
		}
		if event.ExampleContexts != nil {
			for _, ex := range event.ExampleContexts.Examples {
				sort.Slice(ex.ContextSet.Contexts, func(i, j int) bool {
					return ex.ContextSet.Contexts[i].Type < ex.ContextSet.Contexts[j].Type
				})
				b, _ := json.Marshal(ex)
				lines = append(lines, "example "+string(b))
			}
		}
	}
	sort.Strings(lines)
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}

var dedupeNames = []string{"user", "org", "app", ""}
var dedupeFields = []string{"key", "trackingId", "plan", "age", "tags", "meta"}

// dedupeAnyValue returns a value of a random type, including types the
// fingerprint does not cover.
func dedupeAnyValue(r *rand.Rand) interface{} {
	switch r.Intn(14) {
	case 0:
		return r.Intn(3)
	case 1:
		return int64(r.Intn(3))
	case 2:
		return int32(r.Intn(3))
	case 3:
		return float64(r.Intn(3))
	case 4:
		return float32(r.Intn(3))
	case 5:
		return r.Intn(2) == 0
	case 6:
		return nil
	case 7:
		return []string{"a", "b"}[:r.Intn(3)]
	case 8:
		return map[string]interface{}{"nested": r.Intn(2)} // not fingerprinted
	case 9:
		return uint8(r.Intn(3)) // not fingerprinted
	case 10:
		return ""
	default:
		return []string{"a", "b", "c", "1", "0"}[r.Intn(5)]
	}
}

// dedupeValue returns a value for field. Most of the time a field keeps one
// type, as real contexts do, so identical contexts repeat and get skipped;
// now and then it takes a random type, which exercises type changes and
// values the fingerprint does not cover.
func dedupeValue(r *rand.Rand, field string) interface{} {
	if r.Intn(25) == 0 {
		return dedupeAnyValue(r)
	}
	switch field {
	case "key", "trackingId":
		return []string{"a", "b", "c", "1", ""}[r.Intn(5)]
	case "plan":
		return []string{"free", "pro"}[r.Intn(2)]
	case "age":
		return r.Intn(3)
	case "tags":
		return []string{"a", "b"}[:r.Intn(3)]
	default:
		return r.Intn(2) == 0
	}
}

func dedupeContext(r *rand.Rand) map[string]map[string]interface{} {
	contexts := map[string]map[string]interface{}{}
	for _, name := range dedupeNames {
		if r.Intn(3) == 0 {
			continue
		}
		props := map[string]interface{}{}
		for _, field := range dedupeFields {
			if r.Intn(3) == 0 {
				props[field] = dedupeValue(r, field)
			}
		}
		contexts[name] = props
	}
	return contexts
}

// dedupeVariant returns a copy of base with one small edit: another
// identifying value, another type for a field, or a field added or removed.
// Near-duplicates are what a too-coarse fingerprint would wrongly treat as
// the same context.
func dedupeVariant(r *rand.Rand, base map[string]map[string]interface{}) map[string]map[string]interface{} {
	out := make(map[string]map[string]interface{}, len(base))
	names := make([]string, 0, len(base))
	for name, props := range base {
		cp := make(map[string]interface{}, len(props))
		for k, v := range props {
			cp[k] = v
		}
		out[name] = cp
		names = append(names, name)
	}
	if len(names) == 0 {
		return out
	}
	sort.Strings(names)
	props := out[names[r.Intn(len(names))]]
	switch r.Intn(5) {
	case 0:
		props["key"] = []string{"a", "b", "c", "1", ""}[r.Intn(5)]
	case 1:
		props["trackingId"] = []interface{}{"a", "b", 1, int64(1), true, nil}[r.Intn(6)]
	case 2:
		props["age"] = []interface{}{1, "1", 1.0, int64(1), true, nil}[r.Intn(6)]
	case 3:
		props[dedupeFields[r.Intn(len(dedupeFields))]] = r.Intn(2)
	default:
		delete(props, dedupeFields[r.Intn(len(dedupeFields))])
	}
	return out
}

// TestContextDedupeMatchesAlwaysRecording drives two submitters through the
// same random sequence of context records, evaluation records, queue drains,
// clock jumps (across the example rate limit) and flushes. One skips records
// that ContextRecorded reports as taken in; the other records everything.
// Every window they serialize must be identical.
func TestContextDedupeMatchesAlwaysRecording(t *testing.T) {
	totalSkipped := 0
	for _, mode := range []string{"periodic_example", "shapes_only"} {
		for seed := int64(1); seed <= 24; seed++ {
			r := rand.New(rand.NewSource(seed))
			clock := &dedupeClock{t: time.Unix(1_800_000_000, 0)}
			smallCaps := seed%3 == 0
			deduped := newDedupeHarness(mode, true, clock, smallCaps, 0)
			always := newDedupeHarness(mode, false, clock, smallCaps, 0)

			// A small pool makes repeats (the case the dedupe exists for)
			// common; fresh contexts keep arriving too.
			pool := make([]map[string]map[string]interface{}, 30)
			for i := range pool {
				pool[i] = dedupeContext(r)
			}

			flush := func(op int) {
				t.Helper()
				got := contextWindow(t, deduped.s.serializeWindow())
				want := contextWindow(t, always.s.serializeWindow())
				if got != want {
					t.Fatalf("mode %s seed %d op %d: windows differ\n--- with dedupe:\n%s--- always recording:\n%s",
						mode, seed, op, got, want)
				}
			}

			undrained := 0
			for op := 0; op < 4000; op++ {
				switch roll := r.Intn(100); {
				case roll < 68:
					ctx := pool[r.Intn(len(pool))]
					switch r.Intn(12) {
					case 0:
						ctx = dedupeContext(r)
					case 1, 2, 3:
						ctx = dedupeVariant(r, ctx)
					}
					deduped.record(ctx)
					always.record(ctx)
					undrained++
					if r.Intn(10) < 6 {
						deduped.s.drainQueue()
						always.s.drainQueue()
						undrained = 0
					}
				case roll < 78:
					match := EvalMatch{ConfigID: "1", ConfigKey: fmt.Sprintf("flag-%d", r.Intn(3)), ConfigType: "config", SelectedValue: true}
					deduped.s.RecordEvaluation(match)
					always.s.RecordEvaluation(match)
					undrained++
				case roll < 92:
					deduped.s.drainQueue()
					always.s.drainQueue()
					undrained = 0
				case roll < 97:
					// The dedupe decides at the evaluation, on the clock as it
					// is then; without it the rate limit is read when the
					// consumer dequeues the record, normally microseconds
					// later. Time only moves here with the queue empty, so
					// both read the same clock.
					deduped.s.drainQueue()
					always.s.drainQueue()
					undrained = 0
					clock.t = clock.t.Add(time.Duration(r.Intn(40)) * time.Minute)
				default:
					flush(op)
					undrained = 0
				}
				if undrained > queueCapacity/2 {
					t.Fatal("test bug: queue would overflow")
				}
			}
			flush(-1)

			if always.skipped != 0 {
				t.Fatalf("mode %s seed %d: the always-recording submitter skipped %d records", mode, seed, always.skipped)
			}
			totalSkipped += deduped.skipped
		}
	}
	if totalSkipped < 2000 {
		t.Fatalf("dedupe skipped only %d records across all runs; the comparison is close to vacuous", totalSkipped)
	}
	t.Logf("dedupe skipped %d records with identical output", totalSkipped)
}

func fpOf(s *Submitter, contexts map[string]map[string]interface{}) ContextFingerprint {
	return (&dedupeHarness{s: s}).fingerprint(contexts)
}

func newExampleSubmitter(clock *dedupeClock) *Submitter {
	return newDedupeHarness("periodic_example", true, clock, false, 0).s
}

func TestContextRecordedLifecycle(t *testing.T) {
	clock := &dedupeClock{t: time.Unix(1_800_000_000, 0)}
	s := newExampleSubmitter(clock)
	ctx := map[string]map[string]interface{}{"user": {"key": "u1", "plan": "pro"}}
	fp := fpOf(s, ctx)
	record := func() { s.RecordContext(ContextData{Contexts: ctx, Fingerprint: fp}) }

	if s.ContextRecorded(fp) {
		t.Fatal("recorded before anything was recorded")
	}
	record()
	if s.ContextRecorded(fp) {
		t.Fatal("recorded while the record is still in the queue")
	}
	s.drainQueue()
	if !s.ContextRecorded(fp) {
		t.Fatal("not recorded after the record was aggregated")
	}

	// A queued evaluation record cannot change the context aggregators, so
	// it does not block the skip. Any queued context record does.
	s.RecordEvaluation(EvalMatch{ConfigID: "1", ConfigKey: "flag", ConfigType: "config"})
	if s.PendingRecords() == 0 {
		t.Fatal("the evaluation record was not queued")
	}
	if !s.ContextRecorded(fp) {
		t.Fatal("a queued evaluation record blocked the skip")
	}
	other := map[string]map[string]interface{}{"user": {"key": "u2", "plan": "free"}}
	s.RecordContext(ContextData{Contexts: other, Fingerprint: fpOf(s, other)})
	if s.ContextRecorded(fp) {
		t.Fatal("recorded while another context record is queued")
	}
	s.drainQueue()
	if !s.ContextRecorded(fp) {
		t.Fatal("not recorded once the queue is empty again")
	}

	// A flush clears the shapes, so the context must be recorded again.
	if body := s.serializeWindow(); body == nil {
		t.Fatal("expected a window")
	}
	if s.ContextRecorded(fp) {
		t.Fatal("still recorded after a flush cleared the shapes")
	}
	record()
	s.drainQueue()
	if !s.ContextRecorded(fp) {
		t.Fatal("not recorded after re-recording in the new window")
	}

	// The example rate limit ran from the first record. One nanosecond before
	// it expires the context is still a no-op; at expiry it is not.
	clock.t = clock.t.Add(ExampleContextSeenTTL - time.Nanosecond)
	if !s.ContextRecorded(fp) {
		t.Fatal("not recorded just before the example rate limit expires")
	}
	clock.t = clock.t.Add(time.Nanosecond)
	if s.ContextRecorded(fp) {
		t.Fatal("still recorded once the example rate limit has expired")
	}
}

func TestContextRecordedForgetsOnTypeChange(t *testing.T) {
	s := newExampleSubmitter(&dedupeClock{t: time.Unix(1_800_000_000, 0)})
	asInt := map[string]map[string]interface{}{"user": {"age": 30}}
	asString := map[string]map[string]interface{}{"user": {"age": "thirty"}}
	fpInt, fpString := fpOf(s, asInt), fpOf(s, asString)

	s.RecordContext(ContextData{Contexts: asInt, Fingerprint: fpInt})
	s.drainQueue()
	if !s.ContextRecorded(fpInt) {
		t.Fatal("int context not recorded")
	}
	s.RecordContext(ContextData{Contexts: asString, Fingerprint: fpString})
	s.drainQueue()
	if s.ContextRecorded(fpInt) {
		t.Fatal("int context still recorded after the field became a string: recording it would change the type back")
	}
	if !s.ContextRecorded(fpString) {
		t.Fatal("string context not recorded")
	}
}

func TestContextRecordedNotSettledWhenCapsDrop(t *testing.T) {
	clock := &dedupeClock{t: time.Unix(1_800_000_000, 0)}
	s := newDedupeHarness("periodic_example", true, clock, true, 7).s // 7 fields, 3 examples

	// Fill the example cap with three keys.
	for i := 0; i < 3; i++ {
		ctx := map[string]map[string]interface{}{"user": {"key": fmt.Sprintf("u%d", i)}}
		s.RecordContext(ContextData{Contexts: ctx, Fingerprint: fpOf(s, ctx)})
	}
	s.drainQueue()
	dropped := map[string]map[string]interface{}{"user": {"key": "one-too-many"}}
	fp := fpOf(s, dropped)
	s.RecordContext(ContextData{Contexts: dropped, Fingerprint: fp})
	s.drainQueue()
	if s.ContextRecorded(fp) {
		t.Fatal("a context whose example the cap dropped must keep being recorded")
	}

	// Fill the shape cap, then a context with a new field is dropped too.
	wide := map[string]map[string]interface{}{"org": {"a": 1, "b": 1, "c": 1, "d": 1, "e": 1, "f": 1, "g": 1}}
	s.RecordContext(ContextData{Contexts: wide, Fingerprint: fpOf(s, wide)})
	s.drainQueue()
	extra := map[string]map[string]interface{}{"org": {"brand-new-field": 1}}
	fpExtra := fpOf(s, extra)
	s.RecordContext(ContextData{Contexts: extra, Fingerprint: fpExtra})
	s.drainQueue()
	if s.ContextRecorded(fpExtra) {
		t.Fatal("a context whose field the cap dropped must keep being recorded")
	}
}

func TestContextRecordedSetIsBounded(t *testing.T) {
	s := newDedupeHarness("shapes_only", true, &dedupeClock{}, false, 0).s
	for i := 0; i < maxRecordedContexts+500; i++ {
		// Distinct context names give distinct fingerprints.
		ctx := map[string]map[string]interface{}{fmt.Sprintf("ctx%d", i%8): {"n": i}, fmt.Sprintf("tenant%d", i): {}}
		s.RecordContext(ContextData{Contexts: ctx, Fingerprint: fpOf(s, ctx)})
		s.drainQueue()
	}
	if n := s.recorded.len(); n > maxRecordedContexts {
		t.Fatalf("recorded set holds %d fingerprints, cap is %d", n, maxRecordedContexts)
	}
}

func TestContextRecordedDisabled(t *testing.T) {
	s := newDedupeHarness("periodic_example", false, &dedupeClock{t: time.Unix(1_800_000_000, 0)}, false, 0).s
	ctx := map[string]map[string]interface{}{"user": {"key": "u1"}}
	fp := fpOf(s, ctx)
	s.RecordContext(ContextData{Contexts: ctx, Fingerprint: fp})
	s.drainQueue()
	if s.ContextRecorded(fp) || s.recorded.len() != 0 {
		t.Fatal("dedupe is disabled but a context was treated as recorded")
	}
}

func TestContextFingerprint(t *testing.T) {
	example := newExampleSubmitter(&dedupeClock{})
	shapes := newDedupeHarness("shapes_only", true, &dedupeClock{}, false, 0).s

	base := map[string]map[string]interface{}{
		"user": {"key": "u1", "plan": "pro", "age": 30, "tags": []string{"a"}, "nothing": nil},
		"org":  {"trackingId": "t1", "seats": int64(5), "ratio": 0.5, "beta": true},
	}
	fp := fpOf(example, base)
	if !fp.Valid() {
		t.Fatal("a context of plain scalars and string lists must be fingerprinted")
	}
	// Map iteration order differs from call to call; the fingerprint must not.
	for i := 0; i < 200; i++ {
		if got := fpOf(example, base); got != fp {
			t.Fatal("fingerprint depends on map iteration order")
		}
	}

	type change struct {
		name string
		edit func(c map[string]map[string]interface{})
		same bool // true: the aggregators cannot tell the difference
	}
	changes := []change{
		{"non-identifying value", func(c map[string]map[string]interface{}) { c["user"]["plan"] = "free" }, true},
		{"non-identifying number", func(c map[string]map[string]interface{}) { c["user"]["age"] = 31 }, true},
		{"list contents", func(c map[string]map[string]interface{}) { c["user"]["tags"] = []string{"x", "y"} }, true},
		{"key value", func(c map[string]map[string]interface{}) { c["user"]["key"] = "u2" }, false},
		{"trackingId value", func(c map[string]map[string]interface{}) { c["org"]["trackingId"] = "t2" }, false},
		{"field type", func(c map[string]map[string]interface{}) { c["user"]["age"] = "30" }, false},
		{"int width", func(c map[string]map[string]interface{}) { c["user"]["age"] = int64(30) }, false},
		{"nil vs string", func(c map[string]map[string]interface{}) { c["user"]["nothing"] = "" }, false},
		{"extra field", func(c map[string]map[string]interface{}) { c["user"]["extra"] = 1 }, false},
		{"missing field", func(c map[string]map[string]interface{}) { delete(c["user"], "plan") }, false},
		{"renamed field", func(c map[string]map[string]interface{}) {
			c["user"]["plan2"] = c["user"]["plan"]
			delete(c["user"], "plan")
		}, false},
		{"field moved to the other context", func(c map[string]map[string]interface{}) {
			c["org"]["plan"] = c["user"]["plan"]
			delete(c["user"], "plan")
		}, false},
		{"renamed context", func(c map[string]map[string]interface{}) { c["team"] = c["org"]; delete(c, "org") }, false},
		{"extra empty context", func(c map[string]map[string]interface{}) { c["device"] = map[string]interface{}{} }, false},
		{"contexts swapped", func(c map[string]map[string]interface{}) { c["user"], c["org"] = c["org"], c["user"] }, false},
	}
	for _, ch := range changes {
		edited := map[string]map[string]interface{}{}
		for name, props := range base {
			edited[name] = map[string]interface{}{}
			for k, v := range props {
				edited[name][k] = v
			}
		}
		ch.edit(edited)
		if got := fpOf(example, edited); (got == fp) != ch.same {
			t.Errorf("%s: same fingerprint = %v, want %v", ch.name, got == fp, ch.same)
		}
	}

	// With example contexts off nothing reads identifying values, so they
	// are not part of the fingerprint.
	other := map[string]map[string]interface{}{
		"user": {"key": "u2", "plan": "pro", "age": 30, "tags": []string{"a"}, "nothing": nil},
		"org":  {"trackingId": "t2", "seats": int64(5), "ratio": 0.5, "beta": true},
	}
	if fpOf(shapes, base) != fpOf(shapes, other) {
		t.Error("shapes-only fingerprint depends on identifying values")
	}

	// Anything else is not fingerprinted: such a context is always recorded.
	type plan string
	for _, v := range []interface{}{
		uint8(1), uint(1), int8(1), int16(1), uint64(1), plan("pro"), time.Unix(0, 0),
		map[string]interface{}{"a": 1}, []interface{}{"a"}, []int{1}, json.Number("1"), struct{}{},
	} {
		ctx := map[string]map[string]interface{}{"user": {"field": v}}
		if fpOf(example, ctx).Valid() {
			t.Errorf("%T must not be fingerprinted", v)
		}
	}
	if fpOf(example, map[string]map[string]interface{}{"user": {"key": []string{"a"}}}).Valid() {
		t.Error("a list as an identifying key must not be fingerprinted")
	}
	if (ContextFingerprint{}).Valid() || example.ContextRecorded(ContextFingerprint{}) {
		t.Error("the zero fingerprint must be invalid and never recorded")
	}
}

// TestFingerprintedTypesHaveFixedShape ties the fingerprinter to the shape
// aggregator: for every Go type the fingerprint covers, the field type the
// aggregator stores depends on the Go type alone, in both context modes.
func TestFingerprintedTypesHaveFixedShape(t *testing.T) {
	samples := map[string][]interface{}{
		"nil":      {nil},
		"string":   {"", "a", "12"},
		"bool":     {true, false},
		"int":      {0, -1, 7},
		"int32":    {int32(0), int32(9)},
		"int64":    {int64(0), int64(9)},
		"float32":  {float32(0), float32(1.5)},
		"float64":  {0.0, 1.5},
		"[]string": {[]string(nil), []string{}, []string{"a"}},
	}
	s := newExampleSubmitter(&dedupeClock{})
	for name, values := range samples {
		want := inferFieldType(values[0])
		for _, v := range values {
			if !fpOf(s, map[string]map[string]interface{}{"c": {"f": v}}).Valid() {
				t.Errorf("%s (%#v) is not fingerprinted", name, v)
			}
			if got := inferFieldType(v); got != want {
				t.Errorf("%s: inferFieldType(%#v) = %d, want %d", name, v, got, want)
			}
			if got := inferFieldType(ShapeValue(v)); got != want {
				t.Errorf("%s: shapes-only stand-in for %#v has field type %d, want %d", name, v, got, want)
			}
		}
	}
}
