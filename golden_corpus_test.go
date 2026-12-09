package quonfig_test

// Replay of the shared golden evaluation corpus, integration-test-data
// corpus/golden-v1 (qfg-hcu43.2). The corpus README is the contract; this file
// follows its "Running a case" and "How SDKs use this corpus" sections.
//
// Every read goes through the PUBLIC client: the datadir constructor, the
// global-context option, WithContext for the block (and local) tier, the typed
// getters and FeatureIsOn. Telemetry runs at default settings with the SDK's
// own HTTP sender posting to a local sink.
//
// Two things come out of a replay:
//
//  1. The own pin. Each case writes one line to the canonical output stream:
//     the case id, then the canonical JSON of each read in read order, tab
//     separated. A read whose expected output is expected_one_of writes the
//     literal one_of once its output is checked to be a member of the set, so
//     the stream does not depend on the random draw. The SHA-256 of the stream
//     must equal goldenV1WantHash, which was produced on unmodified code. A
//     performance change that alters any output of this SDK fails here.
//     QUONFIG_GOLDEN_V1_DUMP=/some/file writes the stream to that file, so two
//     commits can be diffed case by case.
//
//  2. The reference comparison, report only. Outputs that differ from the
//     corpus's expected outputs (sdk-go v2.2.1's answers) are counted and
//     grouped by shape in the test log, and written in full to
//     QUONFIG_GOLDEN_V1_REPORT when set. Differences never fail the test and
//     no case is skipped; they are reported on bead qfg-gqdob.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	quonfig "github.com/quonfig/sdk-go/v2"
)

// goldenV1WantHash is the SHA-256 of this SDK's canonical output stream on
// corpus/golden-v1 (integration-test-data v2026.12.09), produced on sdk-go
// v2.2.1 (dd14158) before any change to the evaluation path. Change it only
// for an intended behavior change, after diffing QUONFIG_GOLDEN_V1_DUMP output
// from the old and the new commit.
const goldenV1WantHash = "249016f71ac6599406403c2a0b7e78f6aa9799b25e21a3095e616c6ff03feb03"

// goldenV1SdkKey is a dummy key in the <id>-<environment>-<secret>-SDK shape,
// as the corpus README requires. Telemetry goes to the local sink only.
const goldenV1SdkKey = "123-production-golden-SDK"

type goldenV1Read struct {
	Function      string            `json:"function"`
	Type          string            `json:"type,omitempty"`
	Expected      json.RawMessage   `json:"expected,omitempty"`
	ExpectedOneOf []json.RawMessage `json:"expected_one_of,omitempty"`
}

type goldenV1Header struct {
	Corpus       string            `json:"corpus"`
	Cases        int               `json:"cases"`
	Workspace    string            `json:"workspace"`
	Environment  string            `json:"environment"`
	EnvVars      map[string]string `json:"env_vars"`
	UnsetEnvVars []string          `json:"unset_env_vars"`
	Reads        []goldenV1Read    `json:"reads"`
}

type goldenV1Case struct {
	ID       string          `json:"id"`
	Key      string          `json:"key"`
	Contexts json.RawMessage `json:"contexts"`
	Reads    []goldenV1Read  `json:"reads"`
}

// goldenV1Diff is one read whose output differs from the expected output.
type goldenV1Diff struct {
	id, key, read, got, want string
}

func TestGoldenCorpusV1(t *testing.T) {
	dir := mustITDPath(t, "corpus", "golden-v1")
	// Read the dump and report paths before every QUONFIG_* variable is
	// cleared below.
	dumpPath := os.Getenv("QUONFIG_GOLDEN_V1_DUMP")
	reportPath := os.Getenv("QUONFIG_GOLDEN_V1_REPORT")

	f, err := os.Open(filepath.Join(dir, "cases.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	if !sc.Scan() {
		t.Fatalf("empty corpus: %v", sc.Err())
	}
	var hdr goldenV1Header
	if err := json.Unmarshal(sc.Bytes(), &hdr); err != nil {
		t.Fatalf("header: %v", err)
	}
	if hdr.Corpus != "golden-v1" {
		t.Fatalf("corpus header names %q, want golden-v1", hdr.Corpus)
	}

	// Process environment: clear every QUONFIG_* variable, then set exactly
	// the corpus's variables. t.Setenv restores everything afterwards.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "QUONFIG_") {
			t.Setenv(name, "")
			_ = os.Unsetenv(name)
		}
	}
	for k, v := range hdr.EnvVars {
		t.Setenv(k, v)
	}
	for _, k := range hdr.UnsetEnvVars {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}

	sink := newTelemetrySink()
	defer sink.Close()
	pool := &goldenV1Pool{
		workspace:   filepath.Join(dir, hdr.Workspace),
		environment: hdr.Environment,
		sinkURL:     sink.URL,
		clients:     map[string]*quonfig.Client{},
	}
	closed := false
	defer func() {
		if !closed {
			pool.close()
		}
	}()

	dump := io.Discard
	if dumpPath != "" {
		df, err := os.Create(dumpPath)
		if err != nil {
			t.Fatal(err)
		}
		bw := bufio.NewWriter(df)
		defer func() {
			if err := bw.Flush(); err != nil {
				t.Errorf("flush %s: %v", dumpPath, err)
			}
			if err := df.Close(); err != nil {
				t.Errorf("close %s: %v", dumpPath, err)
			}
		}()
		dump = bw
	}
	hash := sha256.New()
	stream := io.MultiWriter(hash, dump)

	var diffs []goldenV1Diff
	total, reads := 0, 0
	for sc.Scan() {
		var c goldenV1Case
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatalf("case line %d: %v", total+2, err)
		}
		if len(c.Reads) != len(hdr.Reads) {
			t.Fatalf("%s: %d reads, header lists %d", c.ID, len(c.Reads), len(hdr.Reads))
		}
		tiers, err := goldenV1Tiers(c.Contexts)
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		client, err := pool.get(tiers["global"])
		if err != nil {
			t.Fatalf("%s: new client: %v", c.ID, err)
		}
		block, hasBlock := tiers["block"]
		r := goldenV1ReaderFor(client, goldenV1ContextSet(block), goldenV1ContextSet(tiers["local"]), hasBlock)

		line := []string{c.ID}
		for i, rd := range c.Reads {
			if rd.Function != hdr.Reads[i].Function || rd.Type != hdr.Reads[i].Type {
				t.Fatalf("%s: read %d is %s %s, header says %s %s", c.ID, i, rd.Function, rd.Type, hdr.Reads[i].Function, hdr.Reads[i].Type)
			}
			got, err := goldenV1DoRead(r, c.Key, rd)
			if err != nil {
				t.Fatalf("%s: %s %s: %v", c.ID, rd.Function, rd.Type, err)
			}
			reads++
			out := got
			if len(rd.ExpectedOneOf) > 0 {
				member := false
				for _, e := range rd.ExpectedOneOf {
					if string(e) == got {
						member = true
					}
				}
				if member {
					out = "one_of"
				} else {
					parts := make([]string, len(rd.ExpectedOneOf))
					for j, e := range rd.ExpectedOneOf {
						parts[j] = string(e)
					}
					diffs = append(diffs, goldenV1Diff{c.ID, c.Key, goldenV1ReadName(rd), got, "one of [" + strings.Join(parts, ", ") + "]"})
				}
			} else if string(rd.Expected) != got {
				diffs = append(diffs, goldenV1Diff{c.ID, c.Key, goldenV1ReadName(rd), got, string(rd.Expected)})
			}
			line = append(line, out)
		}
		if _, err := io.WriteString(stream, strings.Join(line, "\t")+"\n"); err != nil {
			t.Fatal(err)
		}
		total++
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if total != hdr.Cases {
		t.Fatalf("corpus header says %d cases, file has %d", hdr.Cases, total)
	}

	// Closing flushes telemetry. No POST means the replay did not run with
	// telemetry at default settings.
	pool.close()
	closed = true
	if sink.posts.Load() == 0 {
		t.Fatal("the telemetry sink received no POST: the replay did not run with telemetry at default settings")
	}

	goldenV1Report(t, diffs, reads, reportPath)

	got := hex.EncodeToString(hash.Sum(nil))
	t.Logf("golden-v1: %d cases, %d reads, %d telemetry POSTs, own hash %s", total, reads, sink.posts.Load(), got)
	if got != goldenV1WantHash {
		t.Errorf("golden-v1 output stream hash = %s, want %s\nSome output of this SDK changed. Set QUONFIG_GOLDEN_V1_DUMP=/some/file on the old and the new commit and diff the files to see which cases moved.", got, goldenV1WantHash)
	}
}

// goldenV1Report logs the reference comparison grouped by shape and, when
// path is set (QUONFIG_GOLDEN_V1_REPORT), writes every differing read to it.
// It never fails the test.
func goldenV1Report(t *testing.T, diffs []goldenV1Diff, reads int, path string) {
	t.Helper()
	type group struct {
		shape string
		diffs []goldenV1Diff
	}
	byShape := map[string]*group{}
	for _, d := range diffs {
		want, got := goldenV1Class(d.want), goldenV1Class(d.got)
		shape := fmt.Sprintf("%s: expected %s, got %s", d.read, want, got)
		if want == got {
			shape = fmt.Sprintf("%s: %s with a different value", d.read, want)
		}
		g := byShape[shape]
		if g == nil {
			g = &group{shape: shape}
			byShape[shape] = g
		}
		g.diffs = append(g.diffs, d)
	}
	groups := make([]*group, 0, len(byShape))
	for _, g := range byShape {
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool {
		if len(groups[i].diffs) != len(groups[j].diffs) {
			return len(groups[i].diffs) > len(groups[j].diffs)
		}
		return groups[i].shape < groups[j].shape
	})

	var b strings.Builder
	fmt.Fprintf(&b, "sdk-go vs golden-v1 reference: %d of %d reads differ, %d shapes\n", len(diffs), reads, len(groups))
	for _, g := range groups {
		fmt.Fprintf(&b, "\n## %s (%d reads)\n", g.shape, len(g.diffs))
		for _, d := range g.diffs {
			fmt.Fprintf(&b, "%s key=%s got=%s expected=%s\n", d.id, d.key, d.got, d.want)
		}
	}
	if path != "" {
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Errorf("write report: %v", err)
		}
	}
	t.Logf("reference comparison (report only): %d of %d reads differ from the expected outputs", len(diffs), reads)
	for _, g := range groups {
		ex := g.diffs
		if len(ex) > 3 {
			ex = ex[:3]
		}
		ids := make([]string, len(ex))
		for i, d := range ex {
			ids[i] = d.id
		}
		t.Logf("  %d x %s (e.g. %s)", len(g.diffs), g.shape, strings.Join(ids, ", "))
	}
}

// goldenV1Class names the outcome class of a canonical output for grouping.
func goldenV1Class(out string) string {
	if strings.HasPrefix(out, "one of [") {
		return "one_of"
	}
	var v struct {
		Found *bool           `json:"found"`
		Value json.RawMessage `json:"value"`
		Error string          `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return out
	}
	switch {
	case v.Found == nil:
		return "value " + string(v.Value)
	case *v.Found:
		return "found"
	}
	return v.Error
}

func goldenV1ReadName(rd goldenV1Read) string {
	if rd.Function == "enabled" {
		return "enabled"
	}
	return "get " + rd.Type
}

// telemetrySink is the local telemetry endpoint: 200 to everything, body
// discarded, POSTs counted.
type telemetrySink struct {
	*httptest.Server
	posts atomic.Int64
}

func newTelemetrySink() *telemetrySink {
	s := &telemetrySink{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodPost {
			s.posts.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	return s
}

// goldenV1Pool builds one client per distinct global context.
type goldenV1Pool struct {
	workspace, environment, sinkURL string
	clients                         map[string]*quonfig.Client
}

func (p *goldenV1Pool) get(global map[string]interface{}) (*quonfig.Client, error) {
	key := "<none>"
	if global != nil {
		b, err := json.Marshal(global)
		if err != nil {
			return nil, err
		}
		key = string(b)
	}
	if c, ok := p.clients[key]; ok {
		return c, nil
	}
	opts := []quonfig.Option{
		quonfig.WithDataDir(p.workspace),
		quonfig.WithEnvironment(p.environment),
		quonfig.WithSdkKey(goldenV1SdkKey),
		quonfig.WithTelemetryURL(p.sinkURL),
		quonfig.WithQuonfigUserContext(false),
		quonfig.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	}
	if global != nil {
		opts = append(opts, quonfig.WithGlobalContext(goldenV1ContextSet(global)))
	}
	c, err := quonfig.NewClient(opts...)
	if err != nil {
		return nil, err
	}
	p.clients[key] = c
	return c, nil
}

func (p *goldenV1Pool) close() {
	for _, c := range p.clients {
		c.Close()
	}
}

// goldenV1Tiers decodes a case's contexts object, keeping integer and
// fractional numbers apart (json.Number).
func goldenV1Tiers(raw []byte) (map[string]map[string]interface{}, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var tiers map[string]interface{}
	if err := dec.Decode(&tiers); err != nil {
		return nil, err
	}
	out := map[string]map[string]interface{}{}
	for k, v := range tiers {
		m, ok := v.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("context tier %q is not an object", k)
		}
		out[k] = m
	}
	return out, nil
}

// goldenV1ContextSet builds a ContextSet from one tier with the public
// builder. nil means the tier is absent.
func goldenV1ContextSet(tier map[string]interface{}) *quonfig.ContextSet {
	if tier == nil {
		return nil
	}
	cs := quonfig.NewContextSet()
	names := make([]string, 0, len(tier))
	for n := range tier {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		data, _ := tier[n].(map[string]interface{})
		vals := make(map[string]interface{}, len(data))
		for f, v := range data {
			vals[f] = goldenV1Value(v)
		}
		cs.WithNamedContextValues(n, vals)
	}
	return cs
}

// goldenV1Value maps a decoded JSON value to the corpus value model: an
// integer token is an int64, a token with '.', 'e' or 'E' a float64.
func goldenV1Value(v interface{}) interface{} {
	switch t := v.(type) {
	case json.Number:
		s := t.String()
		if strings.ContainsAny(s, ".eE") {
			f, _ := t.Float64()
			return f
		}
		i, _ := t.Int64()
		return i
	case []interface{}:
		out := make([]interface{}, len(t))
		for i, x := range t {
			out[i] = goldenV1Value(x)
		}
		return out
	}
	return v
}

// goldenV1Reader is the read surface shared by *quonfig.Client with a
// per-call context and *quonfig.ContextBoundClient.
type goldenV1Reader interface {
	str(key string) (string, bool, error)
	int(key string) (int64, bool, error)
	bool(key string) (bool, bool, error)
	float(key string) (float64, bool, error)
	list(key string) ([]string, bool, error)
	dur(key string) (time.Duration, bool, error)
	json(key string) (interface{}, bool, error)
	on(key string) (bool, bool)
}

type goldenV1ClientReader struct {
	c   *quonfig.Client
	ctx *quonfig.ContextSet
}

func (r goldenV1ClientReader) str(k string) (string, bool, error) {
	return r.c.GetStringValue(k, r.ctx)
}
func (r goldenV1ClientReader) int(k string) (int64, bool, error) { return r.c.GetIntValue(k, r.ctx) }
func (r goldenV1ClientReader) bool(k string) (bool, bool, error) { return r.c.GetBoolValue(k, r.ctx) }
func (r goldenV1ClientReader) float(k string) (float64, bool, error) {
	return r.c.GetFloatValue(k, r.ctx)
}
func (r goldenV1ClientReader) list(k string) ([]string, bool, error) {
	return r.c.GetStringSliceValue(k, r.ctx)
}
func (r goldenV1ClientReader) dur(k string) (time.Duration, bool, error) {
	return r.c.GetDurationValue(k, r.ctx)
}
func (r goldenV1ClientReader) json(k string) (interface{}, bool, error) {
	return r.c.GetJSONValue(k, r.ctx)
}
func (r goldenV1ClientReader) on(k string) (bool, bool) { return r.c.FeatureIsOn(k, r.ctx) }

type goldenV1BoundReader struct{ b *quonfig.ContextBoundClient }

func (r goldenV1BoundReader) str(k string) (string, bool, error)    { return r.b.GetStringValue(k) }
func (r goldenV1BoundReader) int(k string) (int64, bool, error)     { return r.b.GetIntValue(k) }
func (r goldenV1BoundReader) bool(k string) (bool, bool, error)     { return r.b.GetBoolValue(k) }
func (r goldenV1BoundReader) float(k string) (float64, bool, error) { return r.b.GetFloatValue(k) }
func (r goldenV1BoundReader) list(k string) ([]string, bool, error) {
	return r.b.GetStringSliceValue(k)
}
func (r goldenV1BoundReader) dur(k string) (time.Duration, bool, error) {
	return r.b.GetDurationValue(k)
}
func (r goldenV1BoundReader) json(k string) (interface{}, bool, error) { return r.b.GetJSONValue(k) }
func (r goldenV1BoundReader) on(k string) (bool, bool)                 { return r.b.FeatureIsOn(k) }

// goldenV1ReaderFor: with no block tier, the client itself with the local
// tier as the per-call context; with one, client.WithContext(block), and the
// local tier bound on top with a second WithContext (sdk-go's bound client
// takes no per-call context).
func goldenV1ReaderFor(c *quonfig.Client, block, local *quonfig.ContextSet, hasBlock bool) goldenV1Reader {
	if !hasBlock {
		return goldenV1ClientReader{c: c, ctx: local}
	}
	b := c.WithContext(block)
	if local != nil {
		b = b.WithContext(local)
	}
	return goldenV1BoundReader{b: b}
}

// goldenV1DoRead performs one read and returns its canonical output (corpus
// README, "Canonical output").
func goldenV1DoRead(r goldenV1Reader, key string, rd goldenV1Read) (string, error) {
	if rd.Function == "enabled" {
		on, _ := r.on(key)
		return `{"value":` + strconv.FormatBool(on) + `}`, nil
	}
	found := func(v string) string { return `{"found":true,"value":` + v + `}` }
	switch rd.Type {
	case "STRING":
		v, ok, err := r.str(key)
		if ok && err == nil {
			return found(goldenV1JSONString(v)), nil
		}
		return goldenV1NotFound(ok, err)
	case "INT":
		v, ok, err := r.int(key)
		if ok && err == nil {
			return found(strconv.FormatInt(v, 10)), nil
		}
		return goldenV1NotFound(ok, err)
	case "BOOLEAN":
		v, ok, err := r.bool(key)
		if ok && err == nil {
			return found(strconv.FormatBool(v)), nil
		}
		return goldenV1NotFound(ok, err)
	case "DOUBLE":
		v, ok, err := r.float(key)
		if ok && err == nil {
			s, err := goldenV1Double(v)
			if err != nil {
				return "", err
			}
			return found(s), nil
		}
		return goldenV1NotFound(ok, err)
	case "STRING_LIST":
		v, ok, err := r.list(key)
		if ok && err == nil {
			parts := make([]string, len(v))
			for i, s := range v {
				parts[i] = goldenV1JSONString(s)
			}
			return found("[" + strings.Join(parts, ",") + "]"), nil
		}
		return goldenV1NotFound(ok, err)
	case "DURATION":
		v, ok, err := r.dur(key)
		if ok && err == nil {
			if v%time.Millisecond != 0 {
				return "", fmt.Errorf("duration %v is not a whole number of milliseconds", v)
			}
			return found(strconv.FormatInt(v.Milliseconds(), 10)), nil
		}
		return goldenV1NotFound(ok, err)
	case "JSON":
		v, ok, err := r.json(key)
		if ok && err == nil {
			s, err := goldenV1JSONValue(v)
			if err != nil {
				return "", err
			}
			return found(s), nil
		}
		return goldenV1NotFound(ok, err)
	}
	return "", fmt.Errorf("unknown read %+v", rd)
}

// goldenV1NotFound maps a typed getter's (ok, err) to the corpus error
// vocabulary (the one tests/eval/get_or_raise.yaml uses). An error outside
// that vocabulary is a test failure, not a class.
func goldenV1NotFound(ok bool, err error) (string, error) {
	var class string
	switch {
	case err == nil && !ok:
		class = "missing_default"
	case errors.Is(err, quonfig.ErrNotFound):
		class = "missing_default"
	case errors.Is(err, quonfig.ErrTypeMismatch):
		class = "type_mismatch"
	case errors.Is(err, quonfig.ErrUnableToCoerce):
		class = "unable_to_coerce_env_var"
	case errors.Is(err, quonfig.ErrMissingEnvVar):
		class = "missing_env_var"
	case errors.Is(err, quonfig.ErrUnableToDecrypt):
		class = "unable_to_decrypt"
	default:
		return "", fmt.Errorf("error outside the corpus vocabulary: %v", err)
	}
	return `{"found":false,"error":"` + class + `"}`, nil
}

// goldenV1JSONString encodes s as a JSON string without HTML escaping.
func goldenV1JSONString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// goldenV1Double formats a binary64 as the corpus specifies: the ECMAScript
// Number::toString layout of the shortest round-trip digits, with ".0"
// appended when that form has no '.' or 'e'.
func goldenV1Double(f float64) (string, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "", fmt.Errorf("non-finite double %v has no canonical form", f)
	}
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0", nil
		}
		return "0.0", nil
	}
	sign := ""
	if f < 0 {
		sign, f = "-", -f
	}
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mant, expPart, _ := strings.Cut(e, "e")
	digits := strings.Replace(mant, ".", "", 1)
	exp, err := strconv.Atoi(expPart)
	if err != nil {
		return "", err
	}
	k := len(digits)
	n := exp + 1
	var s string
	switch {
	case k <= n && n <= 21:
		s = digits + strings.Repeat("0", n-k) + ".0"
	case 0 < n && n <= 21:
		s = digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		s = "0." + strings.Repeat("0", -n) + digits
	default:
		s = digits[:1]
		if k > 1 {
			s += "." + digits[1:]
		}
		if n-1 >= 0 {
			s += "e+" + strconv.Itoa(n-1)
		} else {
			s += "e-" + strconv.Itoa(-(n - 1))
		}
	}
	return sign + s, nil
}

const goldenV1MaxExactInt = 1 << 53

// goldenV1JSONValue renders a json-typed value canonically: sorted object
// keys, no whitespace, numbers as integers when whole and within ±2^53, else
// as canonical doubles.
func goldenV1JSONValue(v interface{}) (string, error) {
	switch t := v.(type) {
	case nil:
		return "null", nil
	case bool:
		return strconv.FormatBool(t), nil
	case string:
		return goldenV1JSONString(t), nil
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return goldenV1JSONValue(i)
		}
		f, err := t.Float64()
		if err != nil {
			return "", err
		}
		return goldenV1JSONValue(f)
	case int:
		return goldenV1JSONValue(int64(t))
	case int64:
		if t > -goldenV1MaxExactInt && t < goldenV1MaxExactInt {
			return strconv.FormatInt(t, 10), nil
		}
		return goldenV1JSONValue(float64(t))
	case float64:
		if t == math.Trunc(t) && math.Abs(t) <= goldenV1MaxExactInt && !math.IsInf(t, 0) {
			return strconv.FormatInt(int64(t), 10), nil
		}
		return goldenV1Double(t)
	case []interface{}:
		parts := make([]string, len(t))
		for i, x := range t {
			s, err := goldenV1JSONValue(x)
			if err != nil {
				return "", err
			}
			parts[i] = s
		}
		return "[" + strings.Join(parts, ",") + "]", nil
	case map[string]interface{}:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			s, err := goldenV1JSONValue(t[k])
			if err != nil {
				return "", err
			}
			parts[i] = goldenV1JSONString(k) + ":" + s
		}
		return "{" + strings.Join(parts, ",") + "}", nil
	}
	return "", fmt.Errorf("json value of Go type %T has no canonical form", v)
}
