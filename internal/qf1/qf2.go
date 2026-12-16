package qf1

import "runtime"

// qf2 constants (qf2 spec 5.1). Everything not listed here is shared with
// qf1: keyset names, base64url rules, the env var parse, fingerprints, HKDF,
// AES-256-GCM and the error classes.
const (
	qf2Version            = "qf2"
	qf2PrivateKeyPrefix   = "qf2-priv-"
	mlkemPublicKeyLength  = 1184
	xwingPublicKeyLength  = mlkemPublicKeyLength + 32 // pk_M || pk_X
	mlkemCiphertextLength = 1088
	xwingCiphertextLength = mlkemCiphertextLength + 32 // ct_M || ct_X
	qf2MinPayloadLength   = xwingCiphertextLength + tagLength
)

var (
	qf2HkdfInfo = []byte("quonfig.com/qf2/X-Wing")
	// xwingLabel is the six ASCII bytes `\.//^\` (qf2 spec 5.1).
	xwingLabel = []byte{0x5c, 0x2e, 0x2f, 0x2f, 0x5e, 0x5c}
)

// xwingAvailable is this process's capability probe (qf2 spec 9.4). For Go a
// missing package is a compile error, not something to probe at run time, so
// the answer is fixed by the build: X-Wing needs crypto/mlkem and crypto/sha3
// (Go 1.24). It is a variable only so tests can force it to say no.
var xwingAvailable = func() bool { return xwingBuilt }

// XWingAvailable reports whether this build can read qf2 values. The
// generated integration tests use it to pick a `requires: xwing` case's
// expectation; it never compares version numbers.
func XWingAvailable() bool { return xwingAvailable() }

// errNoXWing is unsupported_runtime for one qf2 value (qf2 spec 9.2): it names
// the keyset, the fingerprint, what is missing and the version that has it.
func errNoXWing(ct *Ciphertext) *Error {
	return fail(UnsupportedRuntime,
		"value is encrypted to %s fingerprint %s with a post-quantum key; this needs Go 1.24 or later for crypto/mlkem and crypto/sha3 (this SDK was built with %s%s)",
		displayKeysetName(ct.Keyset), ct.Fingerprint, runtime.Version(), xwingBuildNote)
}
