package quonfig_test

import (
	"os"
	"path/filepath"
	"testing"
)

// itdRoot returns the integration-test-data checkout the corpus and bench
// tests read: the sibling directory next to this repo, the same place
// integration_test.go and the generated internal/fixtures tests read it from
// (CI checks it out there at the tag pinned in .github/workflows).
//
// QUONFIG_ITD_DIR overrides it, for a local run where the sibling checkout is
// at another tag. It must name the integration-test-data root.
func itdRoot() string {
	if dir := os.Getenv("QUONFIG_ITD_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(projectRoot(), "integration-test-data")
}

// mustITDPath returns a path inside integration-test-data and fails the test
// when it is missing. It never skips: a missing corpus must fail CI, not
// quietly pass it.
func mustITDPath(t testing.TB, parts ...string) string {
	t.Helper()
	p := filepath.Join(append([]string{itdRoot()}, parts...)...)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("integration-test-data path %s not found: %v (check out integration-test-data next to sdk-go at the tag pinned in .github/workflows/test.yaml, or set QUONFIG_ITD_DIR)", p, err)
	}
	return p
}
