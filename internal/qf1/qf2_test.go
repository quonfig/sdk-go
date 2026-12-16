package qf1

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// The qf2 known-answer vectors (qf2 spec section 14) are the shared
// integration-test-data copy, read from the same sibling checkout as the qf1
// vectors. TEST KEYS ONLY.
var qf2VectorsPath = filepath.Join("..", "..", "..", "integration-test-data", "tests", "secrets", "qf2-vectors.json")

type qf2VectorKey struct {
	Label           string `json:"label"`
	Version         string `json:"version"`
	PrivateKeyHex   string `json:"privateKeyHex"`
	PrivateKey      string `json:"privateKeyEntry"`
	ExpandedSeedHex string `json:"expandedSeedHex"`
	PublicKeyHex    string `json:"publicKeyHex"`
	Fingerprint     string `json:"fingerprint"`
}

type qf2VectorKeyset struct {
	Name     string         `json:"name"`
	EnvValue string         `json:"envValue"`
	Keys     []qf2VectorKey `json:"keys"`
}

type qf2PositiveCase struct {
	Name                  string `json:"name"`
	Keyset                string `json:"keyset"`
	Fingerprint           string `json:"fingerprint"`
	RecipientPublicKeyHex string `json:"recipientPublicKeyHex"`
	Plaintext             string `json:"plaintext"`
	PlaintextHex          string `json:"plaintextHex"`
	KemCiphertextHex      string `json:"kemCiphertextHex"`
	MlkemSharedSecretHex  string `json:"mlkemSharedSecretHex"`
	X25519SharedSecretHex string `json:"x25519SharedSecretHex"`
	SharedSecretHex       string `json:"sharedSecretHex"`
	HkdfSaltSha256Hex     string `json:"hkdfSaltSha256Hex"`
	HkdfInfoHex           string `json:"hkdfInfoHex"`
	PrkHex                string `json:"prkHex"`
	OkmHex                string `json:"okmHex"`
	AesKeyHex             string `json:"aesKeyHex"`
	NonceHex              string `json:"nonceHex"`
	AadASCII              string `json:"aadAscii"`
	AadHex                string `json:"aadHex"`
	CiphertextAndTagHex   string `json:"ciphertextAndTagHex"`
	PayloadSha256Hex      string `json:"payloadSha256Hex"`
	Ciphertext            string `json:"ciphertext"`
}

type qf2Vectors struct {
	Constants struct {
		HkdfInfoASCII       string `json:"hkdfInfoAscii"`
		HkdfInfoHex         string `json:"hkdfInfoHex"`
		OkmLength           int    `json:"okmLength"`
		PrivateKeyPrefix    string `json:"privateKeyPrefix"`
		XWingLabelHex       string `json:"xwingLabelHex"`
		PublicKeyLength     int    `json:"publicKeyLength"`
		KemCiphertextLength int    `json:"kemCiphertextLength"`
		MinPayloadLength    int    `json:"minPayloadLength"`
	} `json:"constants"`
	XWingChecks []struct {
		SeedHex         string `json:"seedHex"`
		PublicKeyHex    string `json:"publicKeyHex"`
		CiphertextHex   string `json:"ciphertextHex"`
		SharedSecretHex string `json:"sharedSecretHex"`
	} `json:"xwingChecks"`
	Keysets       []qf2VectorKeyset `json:"keysets"`
	PositiveEnv   map[string]string `json:"positiveEnv"`
	Positive      []qf2PositiveCase `json:"positive"`
	DecryptOnly   []decryptOnlyCase `json:"decryptOnly"`
	Negative      []negativeCase    `json:"negative"`
	WriterCases   []json.RawMessage `json:"writerCases"`
	KeyEntryCases []keyEntryCase    `json:"keyEntryCases"`
}

var (
	qf2LoadOnce sync.Once
	qf2Loaded   *qf2Vectors
	qf2LoadErr  error
)

func loadQf2Vectors(t *testing.T) *qf2Vectors {
	t.Helper()
	qf2LoadOnce.Do(func() {
		raw, err := os.ReadFile(qf2VectorsPath)
		if err != nil {
			qf2LoadErr = err
			return
		}
		var v qf2Vectors
		if err := json.Unmarshal(raw, &v); err != nil {
			qf2LoadErr = err
			return
		}
		qf2Loaded = &v
	})
	if qf2LoadErr != nil {
		t.Fatalf("reading qf2 vectors %s (the sibling integration-test-data checkout CI uses): %v", qf2VectorsPath, qf2LoadErr)
	}
	return qf2Loaded
}

// withoutXWing makes this process's capability probe say no for one test
// (qf2 spec 9.4: each SDK tests unsupported_runtime by forcing its probe).
// Tests that call it must not run in parallel.
func withoutXWing(t *testing.T) {
	t.Helper()
	prev := xwingAvailable
	xwingAvailable = func() bool { return false }
	t.Cleanup(func() { xwingAvailable = prev })
}

// TestXWingCompiledInWhenRequired stops a build that has lost X-Wing from
// passing CI with every X-Wing test skipped. The X-Wing tests skip, and the
// generated `requires: xwing` cases take their "DEFAULT" branch, whenever
// XWingAvailable() is false. CI's default Test step sets
// QUONFIG_REQUIRE_XWING=1, so there a build without X-Wing fails here instead
// of going green. The quonfig_noxwing step leaves it unset.
func TestXWingCompiledInWhenRequired(t *testing.T) {
	if os.Getenv("QUONFIG_REQUIRE_XWING") != "1" {
		t.Skip("QUONFIG_REQUIRE_XWING is not 1")
	}
	if !XWingAvailable() {
		t.Fatalf("QUONFIG_REQUIRE_XWING=1 but this build has no X-Wing (xwingBuilt=%v); the X-Wing tests would all skip", xwingBuilt)
	}
}

// qf2SecretFragments is secretFragments for both formats: every window of
// every private entry body in env and in both vector files, and of every
// private key's bytes.
func qf2SecretFragments(t *testing.T, v *qf2Vectors, env map[string]string) []string {
	t.Helper()
	var out []string
	for _, val := range env {
		for _, piece := range strings.Split(val, ",") {
			if _, body, ok := strings.Cut(strings.Trim(piece, envTrimSet), "-priv-"); ok && len(body) >= 12 {
				out = append(out, entryWindows(body)...)
			}
		}
	}
	for _, ks := range v.Keysets {
		for _, k := range ks.Keys {
			_, body, _ := strings.Cut(k.PrivateKey, "-priv-")
			out = append(out, entryWindows(body)...)
			out = append(out, byteWindows(mustHex(t, k.PrivateKeyHex))...)
			if k.ExpandedSeedHex != "" {
				out = append(out, byteWindows(mustHex(t, k.ExpandedSeedHex))...)
			}
		}
	}
	return out
}

// parsesAsValue reports whether v passes the parse of its own format (qf2
// spec 3.5, qf1 spec 3.5); a parse failure's class does not depend on the
// runtime.
func parsesAsValue(v string) bool {
	if strings.HasPrefix(v, "qf2:") {
		_, err := ParseQf2(v)
		return err == nil
	}
	_, err := Parse(v)
	return err == nil
}

func TestQf2Constants(t *testing.T) {
	v := loadQf2Vectors(t)
	c := v.Constants
	if string(qf2HkdfInfo) != c.HkdfInfoASCII || hex.EncodeToString(qf2HkdfInfo) != c.HkdfInfoHex {
		t.Fatalf("qf2 hkdf info %q does not match vectors", qf2HkdfInfo)
	}
	if okmLength != c.OkmLength || qf2PrivateKeyPrefix != c.PrivateKeyPrefix {
		t.Fatalf("okm length / prefix mismatch")
	}
	if hex.EncodeToString(xwingLabel) != c.XWingLabelHex {
		t.Fatalf("X-Wing label %x, want %s", xwingLabel, c.XWingLabelHex)
	}
	if xwingPublicKeyLength != c.PublicKeyLength || xwingCiphertextLength != c.KemCiphertextLength || qf2MinPayloadLength != c.MinPayloadLength {
		t.Fatalf("lengths %d/%d/%d do not match vectors", xwingPublicKeyLength, xwingCiphertextLength, qf2MinPayloadLength)
	}
}

// TestXWingDraftVectors checks X-Wing alone against the draft's three test
// vectors (key expansion from the seed, then decapsulation).
func TestXWingDraftVectors(t *testing.T) {
	v := loadQf2Vectors(t)
	if len(v.XWingChecks) != 3 {
		t.Fatalf("%d xwingChecks, want 3", len(v.XWingChecks))
	}
	if !XWingAvailable() {
		for _, c := range v.XWingChecks {
			if _, err := newXWingKey(mustHex(t, c.SeedHex)); err == nil {
				t.Fatal("newXWingKey succeeded on a build without X-Wing")
			}
		}
		t.Skip("this build has no X-Wing (go1.24 or later without the quonfig_noxwing tag); key derivation correctly refused")
	}
	for i, c := range v.XWingChecks {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			k, err := newXWingKey(mustHex(t, c.SeedHex))
			if err != nil {
				t.Fatal(err)
			}
			if got := hex.EncodeToString(k.public()); got != c.PublicKeyHex {
				t.Fatalf("public key mismatch")
			}
			_, _, ss, err := k.decapsulate(mustHex(t, c.CiphertextHex))
			if err != nil {
				t.Fatal(err)
			}
			if got := hex.EncodeToString(ss); got != c.SharedSecretHex {
				t.Fatalf("shared secret %s, want %s", got, c.SharedSecretHex)
			}
		})
	}
}

// TestQf2VectorKeysets parses every keyset's envValue (one qf2-only, one
// mixed) and checks each key's expansion, public key and fingerprint.
func TestQf2VectorKeysets(t *testing.T) {
	v := loadQf2Vectors(t)
	if len(v.Keysets) != 2 {
		t.Fatalf("%d keysets, want 2", len(v.Keysets))
	}
	for _, ks := range v.Keysets {
		t.Run(ks.Name, func(t *testing.T) {
			parsed, err := ParseKeyset(ks.Name, ks.EnvValue, true)
			if err != nil {
				t.Fatalf("ParseKeyset: %v", err)
			}
			var want []string
			for _, k := range ks.Keys {
				if k.Version == "qf2" {
					seed, err := ParseQf2PrivateKeyEntry(k.PrivateKey)
					if err != nil {
						t.Fatalf("%s: %v", k.Label, err)
					}
					if hex.EncodeToString(seed) != k.PrivateKeyHex {
						t.Fatalf("%s seed bytes mismatch", k.Label)
					}
					if !XWingAvailable() {
						if _, ok := parsed.keys[k.Fingerprint]; ok {
							t.Fatalf("%s: a qf2 key is usable on a build without X-Wing", k.Label)
						}
						continue
					}
					if got := hex.EncodeToString(xwingExpand(seed)); got != k.ExpandedSeedHex {
						t.Fatalf("%s SHAKE256 expansion mismatch", k.Label)
					}
				}
				want = append(want, k.Fingerprint)
				held, ok := parsed.keys[k.Fingerprint]
				if !ok {
					t.Fatalf("fingerprint %s not derived", k.Fingerprint)
				}
				if held.version != k.Version {
					t.Fatalf("%s held as %s, want %s", k.Label, held.version, k.Version)
				}
				if got := hex.EncodeToString(held.public); got != k.PublicKeyHex {
					t.Errorf("%s public key mismatch", k.Label)
				}
			}
			sort.Strings(want)
			if got := parsed.Fingerprints(); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("fingerprints %v, want %v", got, want)
			}
		})
	}
}

// TestQf2PositiveDerivation reproduces every intermediate of every positive
// case: the ML-KEM, X25519 and combined shared secrets, the HKDF salt (by its
// SHA-256), PRK, OKM, key, nonce, AAD and the payload split.
func TestQf2PositiveDerivation(t *testing.T) {
	v := loadQf2Vectors(t)
	if len(v.Positive) != 7 {
		t.Fatalf("%d positive vectors, want 7", len(v.Positive))
	}
	if !XWingAvailable() {
		t.Skip("this build has no X-Wing; TestQf2WithoutXWing covers it")
	}
	for _, c := range v.Positive {
		t.Run(c.Name, func(t *testing.T) {
			ct, err := ParseQf2(c.Ciphertext)
			if err != nil {
				t.Fatalf("ParseQf2: %v", err)
			}
			if ct.Keyset != c.Keyset || ct.Fingerprint != c.Fingerprint {
				t.Fatalf("parsed header %s/%s", ct.Keyset, ct.Fingerprint)
			}
			if string(ct.aad) != c.AadASCII || hex.EncodeToString(ct.aad) != c.AadHex {
				t.Fatalf("aad %q, want %q", ct.aad, c.AadASCII)
			}
			if hex.EncodeToString(ct.ephemeral) != c.KemCiphertextHex || hex.EncodeToString(ct.sealed) != c.CiphertextAndTagHex {
				t.Fatalf("payload split mismatch")
			}
			payload := append(append([]byte{}, ct.ephemeral...), ct.sealed...)
			if sum := sha256.Sum256(payload); hex.EncodeToString(sum[:]) != c.PayloadSha256Hex {
				t.Fatalf("payload digest mismatch")
			}
			ks, err := ParseKeyset(c.Keyset, v.PositiveEnv[c.Keyset], true)
			if err != nil {
				t.Fatal(err)
			}
			held := ks.keys[c.Fingerprint]
			if held.version != qf2Version || hex.EncodeToString(held.public) != c.RecipientPublicKeyHex {
				t.Fatalf("recipient key mismatch")
			}
			ssM, ssX, ss, err := held.xwing.decapsulate(ct.ephemeral)
			if err != nil {
				t.Fatal(err)
			}
			if hex.EncodeToString(ssM) != c.MlkemSharedSecretHex || hex.EncodeToString(ssX) != c.X25519SharedSecretHex {
				t.Fatalf("ML-KEM / X25519 shared secret mismatch")
			}
			if hex.EncodeToString(ss) != c.SharedSecretHex {
				t.Fatalf("combined shared secret mismatch")
			}
			salt := hkdfSalt(ct.ephemeral, held.public)
			if sum := sha256.Sum256(salt); hex.EncodeToString(sum[:]) != c.HkdfSaltSha256Hex || len(salt) != 2336 {
				t.Fatalf("salt mismatch")
			}
			if hex.EncodeToString(qf2HkdfInfo) != c.HkdfInfoHex {
				t.Fatalf("info mismatch")
			}
			if hex.EncodeToString(hkdfExtract(salt, ss)) != c.PrkHex {
				t.Fatalf("prk mismatch")
			}
			key, nonce := deriveKeyNonce(qf2HkdfInfo, ss, ct.ephemeral, held.public)
			if hex.EncodeToString(append(append([]byte{}, key...), nonce...)) != c.OkmHex {
				t.Fatalf("okm mismatch")
			}
			if hex.EncodeToString(key) != c.AesKeyHex || hex.EncodeToString(nonce) != c.NonceHex {
				t.Fatalf("key/nonce mismatch")
			}
		})
	}
}

func TestQf2PositiveDecrypt(t *testing.T) {
	v := loadQf2Vectors(t)
	if !XWingAvailable() {
		t.Skip("this build has no X-Wing; TestQf2WithoutXWing covers it")
	}
	r := NewReader(mapLookup(v.PositiveEnv))
	for _, c := range v.Positive {
		t.Run(c.Name, func(t *testing.T) {
			got, err := r.Decrypt(c.Ciphertext)
			if err != nil {
				t.Fatalf("Decrypt: %v", err)
			}
			if got != c.Plaintext || hex.EncodeToString([]byte(got)) != c.PlaintextHex {
				t.Fatalf("plaintext %q, want %q", got, c.Plaintext)
			}
		})
	}
}

// TestQf2DecryptOnly: one of these is a qf1 string (a qf1 value on a keyset
// that also holds a qf2 key); the reader dispatches on the prefix.
func TestQf2DecryptOnly(t *testing.T) {
	v := loadQf2Vectors(t)
	if len(v.DecryptOnly) != 4 {
		t.Fatalf("%d decryptOnly vectors, want 4", len(v.DecryptOnly))
	}
	for _, c := range v.DecryptOnly {
		t.Run(c.Name, func(t *testing.T) {
			if strings.HasPrefix(c.Ciphertext, "qf2:") && !XWingAvailable() {
				t.Skip("this build has no X-Wing; TestQf2WithoutXWing covers it")
			}
			got, err := NewReader(mapLookup(c.Env)).Decrypt(c.Ciphertext)
			if err != nil {
				t.Fatalf("Decrypt: %v", err)
			}
			if got != c.Plaintext || hex.EncodeToString([]byte(got)) != c.PlaintextHex {
				t.Fatalf("plaintext %q, want %q", got, c.Plaintext)
			}
		})
	}
}

// TestQf2Negative requires the exact error class for every negative vector.
// Two of them are qf1 strings; the message prefix follows the value's format.
func TestQf2Negative(t *testing.T) {
	v := loadQf2Vectors(t)
	if len(v.Negative) != 25 {
		t.Fatalf("%d negative vectors, want 25", len(v.Negative))
	}
	must := 0
	for _, c := range v.Negative {
		if c.MustReject {
			must++
		}
		t.Run(c.Name, func(t *testing.T) {
			want := c.ExpectedError
			// Without X-Wing every qf2 value that parses fails
			// unsupported_runtime before any env var is read (spec 8 step 2).
			if !XWingAvailable() && strings.HasPrefix(c.Ciphertext, "qf2:") && parsesAsValue(c.Ciphertext) {
				want = string(UnsupportedRuntime)
			}
			rec := &recordingLookup{env: c.Env}
			got, err := NewReader(rec.lookup).Decrypt(c.Ciphertext)
			if err == nil {
				t.Fatalf("decrypted to %q, want %s (mustReject=%v)", got, want, c.MustReject)
			}
			if got != "" {
				t.Fatalf("returned %q alongside an error", got)
			}
			if cls := classOf(err); string(cls) != want {
				t.Fatalf("class %q, want %q (%v)", cls, want, err)
			}
			// The prefix names the path that answered: qf2 for a qf2:
			// value, qf1 for everything else (qf1 values, and strings that
			// are neither, as a qf1-only reader reported them).
			format := "qf1"
			if strings.HasPrefix(c.Ciphertext, "qf2:") {
				format = "qf2"
			}
			if !strings.HasPrefix(err.Error(), format+" "+want+": ") {
				t.Fatalf("message %q does not start with %s %s:", err.Error(), format, want)
			}
			switch Class(want) {
			case Malformed, UnsupportedVersion, InvalidKeysetName, UnsupportedRuntime:
				if len(rec.asked) != 0 {
					t.Fatalf("read env %q for a %s value", rec.asked, want)
				}
			default:
				if len(rec.asked) == 0 {
					t.Fatalf("read no env var for a %s value", want)
				}
				header := strings.Split(c.Ciphertext, ":")[1]
				for _, name := range rec.asked {
					if name != header {
						t.Fatalf("read env %q, only %q allowed", name, header)
					}
				}
			}
			forbidden := qf2SecretFragments(t, v, c.Env)
			if idx := strings.LastIndex(c.Ciphertext, ":"); idx >= 0 && len(c.Ciphertext)-idx > 20 {
				forbidden = append(forbidden, c.Ciphertext[idx+1:idx+21])
			}
			assertNoLeak(t, err, forbidden...)
		})
	}
	if must != 11 {
		t.Fatalf("%d mustReject vectors, want 11", must)
	}
}

// TestQf2KeyEntryCases runs every reader key entry case. A reader never
// parses public key entries (it derives public keys from the private entries
// it holds), so those eight belong to writers and qfg-verify; and the SDK has no
// writer, so writerCases do not apply.
func TestQf2KeyEntryCases(t *testing.T) {
	v := loadQf2Vectors(t)
	if len(v.KeyEntryCases) != 22 || len(v.WriterCases) != 8 {
		t.Fatalf("%d key entry / %d writer cases, want 22 / 8", len(v.KeyEntryCases), len(v.WriterCases))
	}
	ran := 0
	for _, c := range v.KeyEntryCases {
		switch c.Kind {
		case "privateKeyEntry":
			ran++
			t.Run(c.Name, func(t *testing.T) {
				got, err := ParseQf2PrivateKeyEntry(c.Input)
				if c.ExpectedError != "" {
					if err == nil {
						t.Fatalf("accepted, want %s", c.ExpectedError)
					}
					if string(classOf(err)) != c.ExpectedError {
						t.Fatalf("class %q, want %q", classOf(err), c.ExpectedError)
					}
					_, body, _ := strings.Cut(c.Input, "-")
					assertNoLeak(t, err, body)
					return
				}
				if err != nil {
					t.Fatalf("ParseQf2PrivateKeyEntry: %v", err)
				}
				if c.ExpectedHex == nil || hex.EncodeToString(got) != *c.ExpectedHex {
					t.Fatalf("bytes mismatch")
				}
			})
		case "envValue":
			ran++
			t.Run(c.Name, func(t *testing.T) {
				ks, err := ParseKeyset(c.Keyset, c.Input, true)
				want := c.ExpectedError
				if !XWingAvailable() && c.Name == "env-cross-format-collision" {
					// Held, not usable: the qf2 entry is left out of the
					// collision check (spec 6.2), so the keyset is valid.
					want = ""
				}
				if want != "" {
					if err == nil {
						t.Fatalf("accepted, want %s", want)
					}
					if string(classOf(err)) != want {
						t.Fatalf("class %q, want %q (%v)", classOf(err), want, err)
					}
					if !strings.Contains(err.Error(), c.Keyset) {
						t.Fatalf("error %q does not name keyset %s", err, c.Keyset)
					}
					assertNoLeak(t, err, qf2SecretFragments(t, v, map[string]string{c.Keyset: c.Input})...)
					return
				}
				if err != nil {
					t.Fatalf("ParseKeyset: %v", err)
				}
				if XWingAvailable() {
					want := append([]string{}, c.ExpectedFingerprints...)
					sort.Strings(want)
					if got := ks.Fingerprints(); strings.Join(got, ",") != strings.Join(want, ",") {
						t.Fatalf("fingerprints %v, want %v", got, want)
					}
				}
				if got := ks.Skipped(); fmt.Sprint(got) != fmt.Sprint(c.ExpectedSkipped) {
					t.Fatalf("skipped %v, want %v", got, c.ExpectedSkipped)
				}
			})
		case "publicKeyEntry":
		default:
			t.Errorf("unknown keyEntryCases kind %q", c.Kind)
		}
	}
	if ran != 14 {
		t.Fatalf("%d reader key entry cases ran, want 14", ran)
	}
}

// TestQf2WithoutXWing forces the capability probe to say no (spec 9.4) and
// checks the "held, not usable" rule (6.2) and unsupported_runtime (8 step 2,
// 9.2): every qf2 value that parses fails with a message naming the keyset,
// the fingerprint and the Go version needed, without reading any env var;
// qf1 values on a keyset that also holds a qf2 entry still decrypt; a
// malformed qf2 entry still fails the keyset.
func TestQf2WithoutXWing(t *testing.T) {
	v := loadQf2Vectors(t)
	withoutXWing(t)
	for _, c := range append(append([]decryptOnlyCase{}, v.DecryptOnly...), positivesAsDecryptOnly(v)...) {
		rec := &recordingLookup{env: c.Env}
		if c.Env == nil {
			rec.env = v.PositiveEnv
		}
		got, err := NewReader(rec.lookup).Decrypt(c.Ciphertext)
		if strings.HasPrefix(c.Ciphertext, "qf1:") {
			if err != nil || got != c.Plaintext {
				t.Fatalf("%s: qf1 value on a keyset holding a qf2 entry: %q %v", c.Name, got, err)
			}
			continue
		}
		if classOf(err) != UnsupportedRuntime || got != "" {
			t.Fatalf("%s: %q %v, want unsupported_runtime", c.Name, got, err)
		}
		if len(rec.asked) != 0 {
			t.Fatalf("%s: read env %q before unsupported_runtime", c.Name, rec.asked)
		}
		ct, _ := ParseQf2(c.Ciphertext)
		msg := err.Error()
		if !strings.HasPrefix(msg, "qf2 unsupported_runtime: ") || !strings.Contains(msg, ct.Keyset) ||
			!strings.Contains(msg, ct.Fingerprint) || !strings.Contains(msg, "Go 1.24") {
			t.Fatalf("%s: message %q must name keyset, fingerprint and Go 1.24", c.Name, msg)
		}
	}
	// A malformed qf2 entry still fails the keyset: its form is checked
	// without X-Wing.
	if _, err := ParseKeyset("QUONFIG_KEYSET_TEST", "qf2-priv-AAAA", true); classOf(err) != KeysetInvalid {
		t.Fatalf("short qf2 entry: %v, want keyset_invalid", err)
	}
	// The held, not usable entry is not listed and not usable.
	mixed := v.PositiveEnv["QUONFIG_KEYSET_TEST_MIXED"]
	ks, err := ParseKeyset("QUONFIG_KEYSET_TEST_MIXED", mixed, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := ks.Fingerprints(); len(got) != 1 {
		t.Fatalf("fingerprints %v, want only the qf1 key", got)
	}
	if len(ks.Skipped()) != 0 {
		t.Fatalf("a held, not usable qf2 entry is not a skipped future entry: %v", ks.Skipped())
	}
}

func positivesAsDecryptOnly(v *qf2Vectors) []decryptOnlyCase {
	out := make([]decryptOnlyCase, 0, len(v.Positive))
	for _, c := range v.Positive {
		out = append(out, decryptOnlyCase{Name: c.Name, Ciphertext: c.Ciphertext, Plaintext: c.Plaintext, PlaintextHex: c.PlaintextHex})
	}
	return out
}

// TestQf2HeldNotUsableEmitsNoWarning: spec 6.2 says the runtime emits no
// warning for a held, not usable entry.
func TestQf2HeldNotUsableEmitsNoWarning(t *testing.T) {
	v := loadQf2Vectors(t)
	withoutXWing(t)
	var warnings []string
	r := NewReaderWithWarn(mapLookup(v.PositiveEnv), func(msg string) { warnings = append(warnings, msg) })
	for _, c := range v.DecryptOnly {
		if c.Name == "qf1-value-in-mixed-keyset" {
			if _, err := NewReaderWithWarn(mapLookup(c.Env), func(msg string) { warnings = append(warnings, msg) }).Decrypt(c.Ciphertext); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, _ = r.Decrypt(v.Positive[0].Ciphertext)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings %q", warnings)
	}
}

// TestQf2KeyNotHeldMarksFormats pins the 9.2 text: key_not_held names the
// needed fingerprint and every held one, marked with its format.
func TestQf2KeyNotHeldMarksFormats(t *testing.T) {
	v := loadQf2Vectors(t)
	if !XWingAvailable() {
		t.Skip("this build has no X-Wing")
	}
	for _, c := range v.Negative {
		if c.ExpectedError != string(KeyNotHeld) {
			continue
		}
		_, err := NewReader(mapLookup(c.Env)).Decrypt(c.Ciphertext)
		header := strings.Split(c.Ciphertext, ":")
		ks, kerr := ParseKeyset(header[1], c.Env[header[1]], true)
		if kerr != nil {
			t.Fatal(kerr)
		}
		msg := err.Error()
		if !strings.Contains(msg, header[1]) || !strings.Contains(msg, header[2]) {
			t.Errorf("%s: %q does not name keyset and needed fingerprint", c.Name, msg)
		}
		for _, fp := range ks.Fingerprints() {
			if !strings.Contains(msg, fp+" ("+ks.keys[fp].version+")") {
				t.Errorf("%s: %q does not name held fingerprint %s with its format", c.Name, msg, fp)
			}
		}
	}
}

// TestQf2DecryptFailedDoesNotLeak: a decrypt_failed qf2 error carries none of
// the shared secrets, PRK, OKM, key, nonce or plaintext.
func TestQf2DecryptFailedDoesNotLeak(t *testing.T) {
	v := loadQf2Vectors(t)
	if !XWingAvailable() {
		t.Skip("this build has no X-Wing")
	}
	n := 0
	for _, c := range v.Negative {
		if c.ExpectedError != string(DecryptFailed) {
			continue
		}
		n++
		t.Run(c.Name, func(t *testing.T) {
			ct, err := ParseQf2(c.Ciphertext)
			if err != nil {
				t.Fatal(err)
			}
			ks, err := ParseKeyset(ct.Keyset, c.Env[ct.Keyset], true)
			if err != nil {
				t.Fatal(err)
			}
			held := ks.keys[ct.Fingerprint]
			ssM, ssX, ss, err := held.xwing.decapsulate(ct.ephemeral)
			if err != nil {
				t.Fatal(err)
			}
			prk := hkdfExtract(hkdfSalt(ct.ephemeral, held.public), ss)
			key, nonce := deriveKeyNonce(qf2HkdfInfo, ss, ct.ephemeral, held.public)
			_, derr := NewReader(mapLookup(c.Env)).Decrypt(c.Ciphertext)
			if classOf(derr) != DecryptFailed {
				t.Fatalf("class %q, want decrypt_failed", classOf(derr))
			}
			assertNoLeak(t, derr, forbiddenFrom([][]byte{ssM, ssX, ss, prk, key, nonce}, nil)...)
		})
	}
	if n < 5 {
		t.Fatalf("only %d decrypt_failed vectors", n)
	}
}
