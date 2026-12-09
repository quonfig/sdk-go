package quonfig

// Loader for the canonical SDK benchmark workload, integration-test-data
// bench/ (qfg-hcu43.1): bench/workspace (a datadir workspace) and
// bench/scenarios.yaml. Used by BenchmarkLogLevelLookup,
// TestLogLevelLookupAllocations and the bench/ runner (bench_itd_test.go).

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"

	"gopkg.in/yaml.v3"
)

type benchScenarioFile struct {
	Version     int             `yaml:"version"`
	Workspace   string          `yaml:"workspace"`
	Environment string          `yaml:"environment"`
	Scenarios   []benchScenario `yaml:"scenarios"`
}

type benchScenario struct {
	ID            string                            `yaml:"id"`
	Key           string                            `yaml:"key"`
	Getter        string                            `yaml:"getter"`
	GlobalContext map[string]map[string]interface{} `yaml:"global_context"`
	HeadlineCase  string                            `yaml:"headline_case"`
	Cases         []benchCase                       `yaml:"cases"`
}

type benchCase struct {
	ID       string                            `yaml:"id"`
	Context  map[string]map[string]interface{} `yaml:"context"`
	Expected struct {
		Value interface{}   `yaml:"value"`
		OneOf []interface{} `yaml:"one_of"`
		Found *bool         `yaml:"found"`
	} `yaml:"expected"`
}

// benchITDDir returns integration-test-data/bench: the integration-test-data
// checkout next to this repo (where CI checks it out at the pinned tag and
// where the generated internal/fixtures tests read it), or QUONFIG_ITD_DIR
// when set. A missing directory fails the test; it never skips.
func benchITDDir(t testing.TB) string {
	t.Helper()
	root := os.Getenv("QUONFIG_ITD_DIR")
	if root == "" {
		_, file, _, _ := runtime.Caller(0)
		root = filepath.Join(filepath.Dir(file), "..", "integration-test-data")
	}
	dir := filepath.Join(root, "bench")
	if _, err := os.Stat(filepath.Join(dir, "scenarios.yaml")); err != nil {
		t.Fatalf("integration-test-data bench/ not found at %s: %v (check out integration-test-data next to sdk-go at the tag pinned in .github/workflows/test.yaml, or set QUONFIG_ITD_DIR)", dir, err)
	}
	return dir
}

// loadBenchScenarios reads bench/scenarios.yaml and returns it with the
// absolute workspace path.
func loadBenchScenarios(t testing.TB) (*benchScenarioFile, string) {
	t.Helper()
	dir := benchITDDir(t)
	raw, err := os.ReadFile(filepath.Join(dir, "scenarios.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var f benchScenarioFile
	if err := yaml.Unmarshal(raw, &f); err != nil {
		t.Fatalf("bench/scenarios.yaml: %v", err)
	}
	if len(f.Scenarios) == 0 {
		t.Fatal("bench/scenarios.yaml has no scenarios")
	}
	return &f, filepath.Join(dir, f.Workspace)
}

func (f *benchScenarioFile) scenario(t testing.TB, id string) benchScenario {
	t.Helper()
	for _, s := range f.Scenarios {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("bench/scenarios.yaml has no scenario %q", id)
	return benchScenario{}
}

// benchContextSet builds a ContextSet from a scenario context with the public
// builder, keeping YAML's value types (request.status stays an int). nil in,
// nil out.
func benchContextSet(ctx map[string]map[string]interface{}) *ContextSet {
	if ctx == nil {
		return nil
	}
	return benchContextBuilder(ctx)()
}

// benchContextBuilder returns a function that, on every call, builds a fresh
// native nested map (one map per named context) from the case's values and
// wraps it in a ContextSet: the per_call work bench/README.md describes, the
// same thing request middleware does. The values are read out of the YAML
// once, so the call itself does what a map literal would.
func benchContextBuilder(ctx map[string]map[string]interface{}) func() *ContextSet {
	type field struct {
		name  string
		value interface{}
	}
	type named struct {
		name   string
		fields []field
	}
	var contexts []named
	for name, props := range ctx {
		n := named{name: name}
		for k, v := range props {
			n.fields = append(n.fields, field{k, v})
		}
		sort.Slice(n.fields, func(i, j int) bool { return n.fields[i].name < n.fields[j].name })
		contexts = append(contexts, n)
	}
	sort.Slice(contexts, func(i, j int) bool { return contexts[i].name < contexts[j].name })
	return func() *ContextSet {
		cs := NewContextSet()
		for _, n := range contexts {
			m := make(map[string]interface{}, len(n.fields))
			for _, f := range n.fields {
				m[f.name] = f.value
			}
			cs.WithNamedContextValues(n.name, m)
		}
		return cs
	}
}

// benchExpectedOK reports whether a typed read's result matches a case's
// expected block.
func benchExpectedOK(c benchCase, v interface{}, ok bool, err error) bool {
	if c.Expected.Found != nil && !*c.Expected.Found {
		return !ok
	}
	if !ok || err != nil {
		return false
	}
	if len(c.Expected.OneOf) > 0 {
		for _, want := range c.Expected.OneOf {
			if want == v {
				return true
			}
		}
		return false
	}
	return c.Expected.Value == v
}
