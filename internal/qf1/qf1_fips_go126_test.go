//go:build go1.26

package qf1

import (
	"crypto/ecdh"
	"crypto/fips140"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// These tests need crypto/fips140.WithoutEnforcement (Go 1.26), which lifts
// fips140=only enforcement for one goroutine. GODEBUG is read at process
// start, so each runs its checks in a child test process.

func runFIPSChild(t *testing.T, name string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.v")
	cmd.Env = append(os.Environ(), "QF1_FIPS126_CHILD=1", "GODEBUG=fips140=only")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child failed: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "--- SKIP") {
		t.Skipf("child skipped:\n%s", out)
	}
	if !strings.Contains(string(out), "FIPS126_CHILD_OK") {
		t.Fatalf("child did not run the check:\n%s", out)
	}
}

func fipsChild(t *testing.T) bool {
	if os.Getenv("QF1_FIPS126_CHILD") != "1" {
		return false
	}
	if _, err := ecdh.X25519().NewPrivateKey(make([]byte, 32)); err == nil {
		t.Skip("this toolchain does not restrict X25519 under fips140=only")
	}
	return true
}

// TestFIPSRefusalInOpen: a keyset parsed while enforcement was lifted, then
// used with enforcement on, fails in open() with the runtime-restriction
// error, not "shared secret is all zero".
func TestFIPSRefusalInOpen(t *testing.T) {
	if !fipsChild(t) {
		runFIPSChild(t, "TestFIPSRefusalInOpen")
		return
	}
	v := loadVectors(t)
	c := v.Positive[0]
	var ks *Keyset
	var err error
	fips140.WithoutEnforcement(func() { ks, err = ParseKeyset(c.Keyset, v.PositiveEnv[c.Keyset], true) })
	if err != nil {
		t.Fatalf("ParseKeyset without enforcement: %v", err)
	}
	ct, err := Parse(c.Ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ks.open(ct)
	if err == nil || classOf(err) != DecryptFailed || !strings.Contains(err.Error(), "refused X25519") {
		t.Fatalf("open under enforcement: %v, want the runtime refusal", err)
	}
	fmt.Println("FIPS126_CHILD_OK")
}

// TestFIPSRefusalNotCached: a runtime refusal is not cached, so a later read
// on a goroutine without enforcement decrypts.
func TestFIPSRefusalNotCached(t *testing.T) {
	if !fipsChild(t) {
		runFIPSChild(t, "TestFIPSRefusalNotCached")
		return
	}
	v := loadVectors(t)
	c := v.Positive[0]
	r := NewReader(mapLookup(v.PositiveEnv))
	if _, err := r.Decrypt(c.Ciphertext); err == nil || !strings.Contains(err.Error(), "refused X25519") {
		t.Fatalf("enforced read: %v, want the runtime refusal", err)
	}
	var got string
	var err error
	fips140.WithoutEnforcement(func() { got, err = r.Decrypt(c.Ciphertext) })
	if err != nil || got != c.Plaintext {
		t.Fatalf("read without enforcement after a refusal: %q %v", got, err)
	}
	fmt.Println("FIPS126_CHILD_OK")
}
