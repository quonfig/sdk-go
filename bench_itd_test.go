package quonfig

// Runner for the canonical SDK benchmark workload, integration-test-data
// bench/ (qfg-hcu43.1), following bench/README.md. It is not a CI gate: it
// runs only when QUONFIG_BENCH=1, normally through scripts/bench.sh. The
// per-PR gate is the allocation ceilings in TestLogLevelLookupAllocations.
//
// Only the public client is used: the datadir loader, WithGlobalContext, the
// typed getters, WithAllTelemetryDisabled for telemetry "off", and
// WithSdkKey + WithTelemetryURL (a local sink) for telemetry "default".
//
// Environment:
//
//	QUONFIG_BENCH=1                 run (otherwise the test skips)
//	QUONFIG_BENCH_OUT=<file>        JSON lines go here (default: stdout)
//	QUONFIG_BENCH_ONLY=<scenario>   run one scenario
//	QUONFIG_BENCH_SDK_VERSION, QUONFIG_BENCH_CPU
//	                                values for the sdk_version and cpu fields
//	                                (scripts/bench.sh fills them in)

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	benchSdkKey       = "123-production-bench-SDK"
	benchMeasuredRuns = 5
	benchMinRun       = time.Second
)

type benchLine struct {
	Scenario         string   `json:"scenario"`
	Case             string   `json:"case"`
	Telemetry        string   `json:"telemetry"`
	ContextMode      string   `json:"context_mode"`
	NsPerOp          float64  `json:"ns_per_op"`
	AllocsPerOp      *float64 `json:"allocs_per_op"`
	BytesPerOp       *float64 `json:"bytes_per_op"`
	AllocMethod      string   `json:"alloc_method"`
	SDK              string   `json:"sdk"`
	SDKVersion       string   `json:"sdk_version"`
	Runtime          string   `json:"runtime"`
	CPU              string   `json:"cpu"`
	Date             string   `json:"date"`
	ScenariosVersion int      `json:"scenarios_version"`
}

type benchSink struct {
	*httptest.Server
	posts atomic.Int64
}

func newBenchSink() *benchSink {
	s := &benchSink{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodPost {
			s.posts.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	return s
}

func TestITDBenchRunner(t *testing.T) {
	if os.Getenv("QUONFIG_BENCH") != "1" {
		t.Skip("benchmark runner: set QUONFIG_BENCH=1 (or run scripts/bench.sh)")
	}
	outPath := os.Getenv("QUONFIG_BENCH_OUT")
	only := os.Getenv("QUONFIG_BENCH_ONLY")
	sdkVersion := envOr("QUONFIG_BENCH_SDK_VERSION", "unknown")
	cpu := envOr("QUONFIG_BENCH_CPU", runtime.GOARCH)
	if raceEnabled {
		t.Fatal("run the benchmark without -race")
	}
	// Every measured run must last at least benchMinRun; aim a little above it.
	if err := flag.Set("test.benchtime", "1200ms"); err != nil {
		t.Fatal(err)
	}

	f, workspace := loadBenchScenarios(t)
	for _, name := range []string{"QUONFIG_BACKEND_SDK_KEY", "QUONFIG_ENVIRONMENT", "QUONFIG_DEV_CONTEXT", "QUONFIG_DOMAIN"} {
		t.Setenv(name, "")
	}

	var out io.Writer = os.Stdout
	if outPath != "" {
		of, err := os.Create(outPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := of.Close(); err != nil {
				t.Errorf("close %s: %v", outPath, err)
			}
		}()
		out = of
	}

	type target struct {
		sc        benchScenario
		telemetry string
		client    *Client
		sink      *benchSink
	}
	var targets []*target
	for _, sc := range f.Scenarios {
		if only != "" && sc.ID != only {
			continue
		}
		for _, tel := range []string{"off", "default"} {
			tg := &target{sc: sc, telemetry: tel}
			opts := []Option{
				WithDataDir(workspace),
				WithEnvironment(f.Environment),
				WithQuonfigUserContext(false),
			}
			if sc.GlobalContext != nil {
				opts = append(opts, WithGlobalContext(benchContextSet(sc.GlobalContext)))
			}
			if tel == "off" {
				opts = append(opts, WithAllTelemetryDisabled())
			} else {
				tg.sink = newBenchSink()
				defer tg.sink.Close()
				opts = append(opts, WithSdkKey(benchSdkKey), WithTelemetryURL(tg.sink.URL))
			}
			c, err := NewClient(opts...)
			if err != nil {
				t.Fatalf("%s/%s: NewClient: %v", sc.ID, tel, err)
			}
			defer c.Close()
			tg.client = c
			targets = append(targets, tg)
		}
	}
	if len(targets) == 0 {
		t.Fatalf("no scenario matches QUONFIG_BENCH_ONLY=%q", only)
	}

	// Correctness first: every case once (one_of cases 200 times).
	for _, tg := range targets {
		for _, bc := range tg.sc.Cases {
			ctx := benchContextSet(bc.Context)
			n := 1
			if len(bc.Expected.OneOf) > 0 {
				n = 200
			}
			for i := 0; i < n; i++ {
				v, ok, err := benchRead(tg.client, tg.sc, ctx)
				if !benchExpectedOK(bc, v, ok, err) {
					t.Fatalf("%s/%s/%s: read = %v %v %v, want %+v", tg.sc.ID, bc.ID, tg.telemetry, v, ok, err, bc.Expected)
				}
			}
		}
	}

	// Telemetry "default" must really be sending: before measuring, wait up
	// to one default sync interval (60s) plus margin for every scenario's sink
	// to receive a POST, and fail when none of them did. A scenario whose
	// reads give the SDK nothing to report (miss: an unknown key and no
	// context) may legitimately send nothing; its count is logged, and the
	// run's check is that the sink received at least one POST.
	deadline := time.Now().Add(75 * time.Second)
	for {
		waiting := false
		for _, tg := range targets {
			if tg.sink != nil && tg.sink.posts.Load() == 0 {
				waiting = true
				// Keep reading so there is something to send.
				_, _, _ = benchRead(tg.client, tg.sc, benchContextSet(tg.sc.Cases[0].Context))
			}
		}
		if !waiting || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	var posts int64
	for _, tg := range targets {
		if tg.sink != nil {
			posts += tg.sink.posts.Load()
			t.Logf("telemetry sink for %s: %d POSTs before measuring", tg.sc.ID, tg.sink.posts.Load())
		}
	}
	if posts == 0 {
		t.Fatal("the telemetry sink received no POST: telemetry \"default\" is not sending, so its lines would be mislabeled")
	}

	date := time.Now().UTC().Format(time.RFC3339)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	for _, tg := range targets {
		for _, bc := range tg.sc.Cases {
			modes := []string{"per_call", "reused"}
			if bc.Context == nil {
				modes = []string{"none"}
			}
			for _, mode := range modes {
				fn := benchLoop(tg.client, tg.sc, bc, mode)
				// Warmup: one full run (>= 1s and far more than 10,000 ops).
				if w := testing.Benchmark(fn); w.N < 10000 {
					t.Fatalf("%s/%s: warmup ran only %d ops", tg.sc.ID, bc.ID, w.N)
				}
				var ns, allocs, bytes []float64
				for len(ns) < benchMeasuredRuns {
					r := testing.Benchmark(fn)
					if r.T < benchMinRun {
						continue // too short for the README's rule; run it again
					}
					ns = append(ns, float64(r.T.Nanoseconds())/float64(r.N))
					allocs = append(allocs, float64(r.MemAllocs)/float64(r.N))
					bytes = append(bytes, float64(r.MemBytes)/float64(r.N))
				}
				a, b := round1(median(allocs)), round1(median(bytes))
				line := benchLine{
					Scenario: tg.sc.ID, Case: bc.ID, Telemetry: tg.telemetry, ContextMode: mode,
					NsPerOp: round1(median(ns)), AllocsPerOp: &a, BytesPerOp: &b, AllocMethod: "exact",
					SDK: "sdk-go", SDKVersion: sdkVersion, Runtime: runtime.Version(), CPU: cpu,
					Date: date, ScenariosVersion: f.Version,
				}
				if err := enc.Encode(line); err != nil {
					t.Fatal(err)
				}
				t.Logf("%s/%s telemetry=%s %s: %.1f ns/op, %.0f allocs/op, %.0f B/op (runs: %s)",
					tg.sc.ID, bc.ID, tg.telemetry, mode, line.NsPerOp, a, b, joinFloats(ns))
			}
		}
	}
}

// benchRead calls the scenario's public typed getter.
func benchRead(c *Client, sc benchScenario, ctx *ContextSet) (interface{}, bool, error) {
	switch sc.Getter {
	case "bool":
		return c.GetBoolValue(sc.Key, ctx)
	case "string":
		return c.GetStringValue(sc.Key, ctx)
	}
	panic(fmt.Sprintf("bench scenario %s: unknown getter %q", sc.ID, sc.Getter))
}

// benchLoop is the timed body for one case and context mode. per_call builds
// a fresh nested map and ContextSet inside the loop; reused builds them once;
// none passes no per-call context. The getter is called directly (not
// through benchRead) so the loop measures only the read.
func benchLoop(c *Client, sc benchScenario, bc benchCase, mode string) func(b *testing.B) {
	key := sc.Key
	build := benchContextBuilder(bc.Context)
	var ctx *ContextSet
	if mode == "reused" {
		ctx = build()
	}
	switch {
	case sc.Getter == "bool" && mode == "per_call":
		return func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, _, _ = c.GetBoolValue(key, build())
			}
		}
	case sc.Getter == "bool":
		return func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, _, _ = c.GetBoolValue(key, ctx)
			}
		}
	case sc.Getter == "string" && mode == "per_call":
		return func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, _, _ = c.GetStringValue(key, build())
			}
		}
	case sc.Getter == "string":
		return func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, _, _ = c.GetStringValue(key, ctx)
			}
		}
	}
	panic(fmt.Sprintf("bench scenario %s: unknown getter %q", sc.ID, sc.Getter))
}

func median(xs []float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func round1(x float64) float64 { return float64(int64(x*10+0.5)) / 10 }

func joinFloats(xs []float64) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = fmt.Sprintf("%.1f", x)
	}
	return strings.Join(parts, " ")
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
