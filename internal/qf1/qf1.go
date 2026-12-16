// Package qf1 is the read side of the qf1 and qf2 secret formats: it parses a
// stored "qf1:<KEYSET>:<FINGERPRINT>:<PAYLOAD>" or "qf2:..." value, finds the
// private key by (keyset name, format, fingerprint) in the env var named by
// the keyset, and decrypts it. qf1 uses X25519; qf2 uses the X-Wing KEM
// (X25519 and ML-KEM-768); both then use HKDF-SHA256 and AES-256-GCM.
//
// Spec: project/plans/secrets-qf1-spec.md (sections 2 to 9) and its delta
// project/plans/secrets-qf2-spec.md (same section numbers). Section numbers
// in comments refer to the qf1 spec unless they say qf2. The package keeps
// its qf1 name: qf2 shares every part of the qf1 machinery but the KEM.
// There is no writer here: SDKs only read.
package qf1

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// Class is a normative reader error class (spec 9.1).
type Class string

// Reader error classes (spec 9.1).
const (
	Malformed           Class = "malformed"
	UnsupportedVersion  Class = "unsupported_version"
	InvalidKeysetName   Class = "invalid_keyset_name"
	KeysetMissing       Class = "keyset_missing"
	KeysetInvalid       Class = "keyset_invalid"
	KeyNotHeld          Class = "key_not_held"
	InvalidEphemeralKey Class = "invalid_ephemeral_key"
	DecryptFailed       Class = "decrypt_failed"
	InvalidKeyEntry     Class = "invalid_key_entry"
	// UnsupportedRuntime: the value is qf2 and this build cannot perform
	// X-Wing (qf2 spec 9.1).
	UnsupportedRuntime Class = "unsupported_runtime"
)

// Error is a qf1 or qf2 failure. Its text is "<format> <class>: <detail>"
// (spec 9.2), where format is the value's format, and never contains key
// material, any part of a keyset env value, the payload or the plaintext.
type Error struct {
	Class  Class
	format string // "qf1" or "qf2"; empty means qf1
	detail string
}

func (e *Error) Error() string {
	format := e.format
	if format == "" {
		format = version
	}
	return format + " " + string(e.Class) + ": " + e.detail
}

func fail(class Class, format string, args ...any) *Error {
	return &Error{Class: class, detail: fmt.Sprintf(format, args...)}
}

// inFormat returns err with its text prefixed by the value's format. A keyset
// error is built once, shared by both paths and cached, so it is copied, not
// changed.
func inFormat(err error, f valueFormat) error {
	qe, ok := err.(*Error)
	if !ok || f.version == version {
		return err
	}
	c := *qe
	c.format = f.version
	return &c
}

// LookupFunc looks up an environment variable by name.
type LookupFunc func(name string) (string, bool)

const (
	version           = "qf1"
	privateKeyPrefix  = "qf1-priv-"
	keyLength         = 32
	tagLength         = 16
	minPayloadLength  = keyLength + tagLength
	okmLength         = 44
	keysetNamePattern = `^QUONFIG_KEYSET(_[A-Z0-9]+)*$`
	envTrimSet        = " \t\r\n" // spec 6.2: ONLY these, never a general trim
)

var (
	hkdfInfo = []byte("quonfig.com/qf1/X25519")

	// Full-string matches (spec 0): \A and \z, never line anchors.
	keysetNameRE  = regexp.MustCompile(`\AQUONFIG_KEYSET(?:_[A-Z0-9]+)*\z`)
	fingerprintRE = regexp.MustCompile(`\A[0-9a-f]{8}\z`)
	otherVersion  = regexp.MustCompile(`\Aqf[1-9][0-9]*:`)
	base64urlRE   = regexp.MustCompile(`\A[A-Za-z0-9_-]+\z`)
	// futureEntryRE matches a private key entry of a later format (qf3 and
	// up, no leading zero), qf2 spec 6.2 step 4. Such an entry is skipped.
	// qf2 is no longer "future": a qf2-priv- entry is parsed.
	futureEntryRE = regexp.MustCompile(`\A(qf(?:[3-9]|[1-9][0-9]+))-priv-[A-Za-z0-9_-]+\z`)
)

// ValidKeysetName reports whether name is a keyset name (spec 2).
func ValidKeysetName(name string) bool { return keysetNameRE.MatchString(name) }

// decodeBase64url is the strict canonical unpadded decoder of spec 3.4. The
// alphabet check comes first: Go's decoder silently skips CR and LF.
func decodeBase64url(s string) ([]byte, bool) {
	if s == "" || !base64urlRE.MatchString(s) || len(s)%4 == 1 {
		return nil, false
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, false
	}
	if base64.RawURLEncoding.EncodeToString(b) != s {
		return nil, false // non-zero unused trailing bits
	}
	return b, true
}

// Ciphertext is a parsed qf1 or qf2 value (spec 3.5, qf2 spec 3.5).
type Ciphertext struct {
	Keyset      string
	Fingerprint string
	format      valueFormat
	aad         []byte // "<format>:<KEYSET>:<FINGERPRINT>:" (spec 5.4)
	// ephemeral is what the HKDF salt starts with, as transmitted: E (32
	// bytes) for qf1, the X-Wing ciphertext CT (1120 bytes) for qf2.
	ephemeral []byte
	sealed    []byte // C || T
}

// valueFormat is what differs between the qf1 and qf2 parse (3.5): the
// version, the length of the KEM part that starts the payload, and the
// minimum payload length. In both formats the last byte of the KEM part is an
// X25519 u-coordinate whose top bit must be clear.
type valueFormat struct {
	version    string
	kemLength  int
	minPayload int
	hkdfInfo   []byte
}

var (
	qf1Format = valueFormat{version: version, kemLength: keyLength, minPayload: minPayloadLength, hkdfInfo: hkdfInfo}
	qf2Format = valueFormat{version: qf2Version, kemLength: xwingCiphertextLength, minPayload: qf2MinPayloadLength, hkdfInfo: qf2HkdfInfo}
)

// displayKeysetName renders a VALID keyset name for an error: names are
// ASCII A-Z, 0-9 and _, so the only rule is the 64-character cap of spec 9.2.
// An invalid keyset field is never echoed at all (it could be a pasted
// private key or plaintext); see Parse.
func displayKeysetName(name string) string {
	if len(name) > 64 {
		return name[:64] + "..."
	}
	return name
}

// errRuntimeRefusedX25519 is the failure when this runtime's crypto/ecdh
// refuses X25519 itself (GODEBUG=fips140=only does that). It is about the
// runtime, not the key entry, and fails the value closed.
func errRuntimeRefusedX25519(keyset string) *Error {
	return fail(DecryptFailed, "this runtime refused X25519 for %s (crypto/ecdh disallows it, for example under GODEBUG=fips140=only); secrets cannot be read in this mode", displayKeysetName(keyset))
}

// Parse applies spec 3.5 in order; the first failing step decides the class.
// It reads no environment. It parses qf1 only (a qf2 string is
// unsupported_version here); Reader.Decrypt dispatches on the prefix first.
func Parse(v string) (*Ciphertext, error) { return parseValue(v, qf1Format) }

// ParseQf2 applies qf2 spec 3.5. It reads no environment.
func ParseQf2(v string) (*Ciphertext, error) {
	ct, err := parseValue(v, qf2Format)
	return ct, inFormat(err, qf2Format)
}

func parseValue(v string, f valueFormat) (*Ciphertext, error) {
	if !strings.HasPrefix(v, f.version+":") {
		if otherVersion.MatchString(v) {
			return nil, fail(UnsupportedVersion, "value uses an unsupported qf version; this SDK reads qf1 and qf2")
		}
		return nil, fail(Malformed, "value is not a %s string", f.version)
	}
	fields := strings.Split(v, ":") // keeps empty fields, trailing ones too
	if len(fields) != 4 {
		return nil, fail(Malformed, "value has %d colon-separated fields, want 4", len(fields))
	}
	keyset, fp, payloadText := fields[1], fields[2], fields[3]
	if !keysetNameRE.MatchString(keyset) {
		// Never echo the field: it is writer-controlled and could hold a
		// pasted private key or plaintext. Its length is enough to debug.
		return nil, fail(InvalidKeysetName, "keyset field is not a valid keyset name (%d bytes; names match %s)", len(keyset), keysetNamePattern)
	}
	if !fingerprintRE.MatchString(fp) {
		return nil, fail(Malformed, "fingerprint field is not 8 lowercase hex characters")
	}
	payload, ok := decodeBase64url(payloadText)
	if !ok {
		return nil, fail(Malformed, "payload is not canonical unpadded base64url")
	}
	if len(payload) < f.minPayload {
		return nil, fail(Malformed, "payload is %d bytes, want at least %d", len(payload), f.minPayload)
	}
	// qf1: E is the first 32 bytes. qf2: ct_X is bytes 1088 to 1119, the
	// last 32 of CT; payload byte 1119 is its top byte (qf2 spec 3.5 step 6).
	if payload[f.kemLength-1]&0x80 != 0 {
		return nil, fail(Malformed, "ephemeral key has its top bit set")
	}
	return &Ciphertext{
		Keyset:      keyset,
		Fingerprint: fp,
		format:      f,
		aad:         []byte(f.version + ":" + keyset + ":" + fp + ":"),
		ephemeral:   payload[:f.kemLength],
		sealed:      payload[f.kemLength:],
	}, nil
}

// ParsePrivateKeyEntry parses "qf1-priv-" + 43 canonical base64url characters
// into the raw (unclamped) 32-byte X25519 scalar (spec 6.1).
func ParsePrivateKeyEntry(s string) ([]byte, error) {
	return parsePrivateKeyEntry(s, privateKeyPrefix, version)
}

// ParseQf2PrivateKeyEntry parses "qf2-priv-" + 43 canonical base64url
// characters into the 32-byte X-Wing seed (qf2 spec 6.1). Any 32 bytes are
// a valid seed.
func ParseQf2PrivateKeyEntry(s string) ([]byte, error) {
	return parsePrivateKeyEntry(s, qf2PrivateKeyPrefix, qf2Version)
}

func parsePrivateKeyEntry(s, prefix, format string) ([]byte, error) {
	body, ok := strings.CutPrefix(s, prefix)
	if !ok || len(body) != 43 {
		return nil, fail(InvalidKeyEntry, "not a %s private key entry", format)
	}
	b, ok := decodeBase64url(body)
	if !ok || len(b) != keyLength {
		return nil, fail(InvalidKeyEntry, "not a %s private key entry", format)
	}
	return b, nil
}

// heldKey is one usable private key of a keyset. Lookup is by fingerprint
// and then format (qf2 spec 8 step 4): a reader never tries a key of the
// other format.
type heldKey struct {
	version string           // "qf1" or "qf2"
	private *ecdh.PrivateKey // qf1
	xwing   *xwingKey        // qf2
	public  []byte           // qf1: 32 bytes; qf2: 1216 bytes (pk_M || pk_X)
}

// Keyset is a parsed keyset env var: fingerprint -> key of either format
// (qf2 spec 6.2). On a build without X-Wing a qf2 entry is checked for form
// and then held, not usable: it is not in keys and not in the collision check.
type Keyset struct {
	name string
	keys map[string]heldKey
	// skipped lists the future-version entries the parse skipped (spec 6.2
	// step 4), in order. It never holds any part of an entry's body.
	skipped []SkippedEntry
}

// SkippedEntry is a future-version private key entry (such as qf3-priv-...)
// that ParseKeyset skipped. It names only the entry's 1-based position and
// its version prefix, never its body (spec 9.2).
type SkippedEntry struct {
	Position int
	Version  string
}

// Skipped returns the future-version entries the parse skipped, in order.
func (k *Keyset) Skipped() []SkippedEntry {
	return append([]SkippedEntry(nil), k.skipped...)
}

// SkippedWarning returns the one warning for a parse that skipped entries
// (spec 6.2 step 4, 9.2), or "" when nothing was skipped. It names only the
// keyset and each skipped entry's position and version prefix.
func (k *Keyset) SkippedWarning() string {
	if len(k.skipped) == 0 {
		return ""
	}
	parts := make([]string, len(k.skipped))
	for i, s := range k.skipped {
		parts[i] = fmt.Sprintf("entry %d (%s)", s.Position, s.Version)
	}
	verb := "is a later key format"
	if len(parts) > 1 {
		verb = "are a later key format"
	}
	return fmt.Sprintf("qf1: %s %s %s; skipped", displayKeysetName(k.name), strings.Join(parts, ", "), verb)
}

// Fingerprints returns the fingerprints of the usable keys of both formats,
// sorted.
func (k *Keyset) Fingerprints() []string {
	out := make([]string, 0, len(k.keys))
	for fp := range k.keys {
		out = append(out, fp)
	}
	sort.Strings(out)
	return out
}

// heldList renders the held fingerprints for key_not_held, each marked with
// its format (qf2 spec 9.2).
func (k *Keyset) heldList() string {
	fps := k.Fingerprints()
	for i, fp := range fps {
		fps[i] = fp + " (" + k.keys[fp].version + ")"
	}
	return strings.Join(fps, " ")
}

func fingerprint(pub []byte) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:4])
}

// ParseKeyset parses the value of the env var named name (spec 6.2). set is
// false when the variable is unset.
func ParseKeyset(name, value string, set bool) (*Keyset, error) {
	shown := displayKeysetName(name)
	if !set {
		return nil, fail(KeysetMissing, "this runtime has no %s", shown)
	}
	var entries []string
	for _, piece := range strings.Split(value, ",") {
		if piece = strings.Trim(piece, envTrimSet); piece != "" {
			entries = append(entries, piece)
		}
	}
	if len(entries) == 0 {
		return nil, fail(KeysetMissing, "%s is set but holds no keys", shown)
	}
	// Step 4 (qf2 spec 6.2): every entry's format is checked before any key
	// is derived, so a malformed entry is always reported as such (by its
	// position), even in a runtime that would refuse X25519 for the good
	// ones. A future-version entry (qf3-priv-... and later) is skipped, not
	// parsed and not an error; if every entry is skipped the keyset is
	// present and holds no key (key_not_held).
	type rawEntry struct {
		version string
		raw     []byte
	}
	raws := make([]rawEntry, 0, len(entries))
	var skipped []SkippedEntry
	for i, entry := range entries {
		if m := futureEntryRE.FindStringSubmatch(entry); m != nil {
			skipped = append(skipped, SkippedEntry{Position: i + 1, Version: m[1]})
			continue
		}
		if strings.HasPrefix(entry, qf2PrivateKeyPrefix) {
			raw, err := ParseQf2PrivateKeyEntry(entry)
			if err != nil {
				return nil, fail(KeysetInvalid, "%s entry %d is not a qf2 private key", shown, i+1)
			}
			raws = append(raws, rawEntry{qf2Version, raw})
			continue
		}
		raw, err := ParsePrivateKeyEntry(entry)
		if err != nil {
			return nil, fail(KeysetInvalid, "%s entry %d is not a qf1 private key", shown, i+1)
		}
		raws = append(raws, rawEntry{version, raw})
	}
	// Step 5: derive, and apply the collision rule across both formats
	// (qf2 spec 4). Any 32 bytes are a valid X25519 private key and a valid
	// X-Wing seed, so a library refusal here is the runtime's restriction
	// (FIPS-only mode), not a bad key.
	ks := &Keyset{name: name, keys: make(map[string]heldKey, len(raws)), skipped: skipped}
	for _, e := range raws {
		var held heldKey
		switch e.version {
		case qf2Version:
			if !xwingAvailable() {
				// Held, not usable (qf2 spec 6.2): no public key, no
				// collision check, no warning. A qf2 value fails
				// unsupported_runtime before it gets here.
				continue
			}
			xk, err := newXWingKey(e.raw)
			if err != nil {
				return nil, errRuntimeRefusedX25519(name)
			}
			held = heldKey{version: qf2Version, xwing: xk, public: xk.public()}
		default:
			priv, err := ecdh.X25519().NewPrivateKey(e.raw)
			if err != nil {
				return nil, errRuntimeRefusedX25519(name)
			}
			held = heldKey{version: version, private: priv, public: priv.PublicKey().Bytes()}
		}
		fp := fingerprint(held.public)
		if existing, ok := ks.keys[fp]; ok {
			if existing.version == held.version && hmac.Equal(existing.public, held.public) {
				continue // the same key twice, or a clamp-equivalent qf1 encoding
			}
			return nil, fail(KeysetInvalid, "%s holds two different keys with fingerprint %s", shown, fp)
		}
		ks.keys[fp] = held
	}
	return ks, nil
}

// x25519 computes X25519(scalar, u). crypto/ecdh clamps the scalar, masks
// nothing (callers reject a set top bit first, 3.5 step 6) and reduces a
// non-canonical u. It returns an error for a small-order u, which is the
// all-zero check of spec 5.2.
func x25519(scalar, u []byte) ([]byte, error) {
	priv, err := ecdh.X25519().NewPrivateKey(scalar)
	if err != nil {
		return nil, err
	}
	return x25519With(priv, u)
}

// errPublicKeyRefused marks a NewPublicKey refusal: u is always 32 bytes
// here, so only a runtime restriction (FIPS-only mode) produces it.
var errPublicKeyRefused = fmt.Errorf("crypto/ecdh refused the X25519 public key")

func x25519With(priv *ecdh.PrivateKey, u []byte) ([]byte, error) {
	pub, err := ecdh.X25519().NewPublicKey(u)
	if err != nil {
		return nil, errPublicKeyRefused
	}
	return priv.ECDH(pub)
}

func hkdfSalt(ephemeral, recipientPublic []byte) []byte {
	salt := make([]byte, 0, len(ephemeral)+len(recipientPublic))
	return append(append(salt, ephemeral...), recipientPublic...)
}

// hkdfExtract and hkdfExpand are RFC 5869 written out over HMAC-SHA256
// (spec 5.3 requires that, and the module's Go floor predates crypto/hkdf).
func hkdfExtract(salt, ikm []byte) []byte {
	m := hmac.New(sha256.New, salt)
	m.Write(ikm)
	return m.Sum(nil)
}

func hkdfExpand(prk, info []byte, length int) []byte {
	var okm, t []byte
	for i := byte(1); len(okm) < length; i++ {
		m := hmac.New(sha256.New, prk)
		m.Write(t)
		m.Write(info)
		m.Write([]byte{i})
		t = m.Sum(nil)
		okm = append(okm, t...)
	}
	return okm[:length]
}

// deriveKeyNonce is spec 5.3 for either format: salt = ephemeral ||
// recipientPublic (qf1: E || pub_r; qf2: CT || pub), IKM = the shared secret.
func deriveKeyNonce(info, shared, ephemeral, recipientPublic []byte) (key, nonce []byte) {
	okm := hkdfExpand(hkdfExtract(hkdfSalt(ephemeral, recipientPublic), shared), info, okmLength)
	return okm[:32], okm[32:]
}

func allZero(b []byte) bool {
	var acc byte
	for _, x := range b {
		acc |= x
	}
	return acc == 0
}

// open decrypts ct with the key of ct's format this keyset holds for its
// fingerprint (spec 8 steps 3 to 7, qf2 spec 8 steps 4 to 7). There is no
// trial decryption and no key of the other format is tried.
func (k *Keyset) open(ct *Ciphertext) (string, error) {
	plain, err := k.openFormat(ct)
	return plain, inFormat(err, ct.format)
}

func (k *Keyset) openFormat(ct *Ciphertext) (string, error) {
	shown := displayKeysetName(ct.Keyset)
	held, ok := k.keys[ct.Fingerprint]
	if !ok || held.version != ct.format.version {
		return "", fail(KeyNotHeld, "value is encrypted to %s fingerprint %s; this runtime holds %s fingerprints [%s]",
			shown, ct.Fingerprint, displayKeysetName(k.name), k.heldList())
	}
	var shared []byte
	var err error
	if held.version == qf2Version {
		_, _, shared, err = held.xwing.decapsulate(ct.ephemeral)
	} else {
		shared, err = x25519With(held.private, ct.ephemeral)
	}
	if err == errPublicKeyRefused {
		return "", errRuntimeRefusedX25519(ct.Keyset)
	}
	if err != nil || allZero(shared) {
		// crypto/ecdh refuses a small-order point with an error: that refusal
		// IS the all-zero failure (spec 5.2, qf2 spec 5.2).
		return "", fail(InvalidEphemeralKey, "X25519 shared secret for %s fingerprint %s is all zero", shown, ct.Fingerprint)
	}
	key, nonce := deriveKeyNonce(ct.format.hkdfInfo, shared, ct.ephemeral, held.public)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fail(DecryptFailed, "AES setup failed for %s fingerprint %s", shown, ct.Fingerprint)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fail(DecryptFailed, "GCM setup failed for %s fingerprint %s", shown, ct.Fingerprint)
	}
	plain, err := gcm.Open(nil, nonce, ct.sealed, ct.aad)
	if err != nil {
		return "", fail(DecryptFailed, "authentication failed for %s fingerprint %s", shown, ct.Fingerprint)
	}
	if !utf8.Valid(plain) {
		return "", fail(DecryptFailed, "plaintext for %s fingerprint %s is not valid UTF-8", shown, ct.Fingerprint)
	}
	return string(plain), nil
}

// Reader decrypts qf1 values with keysets read lazily from its lookup. A
// parsed keyset is cached per env var and reused while the variable's value
// is unchanged (spec 6.2 / decision 33 allow caching for the process; keying
// on the value also keeps a changed variable honest). Safe for concurrent use.
type Reader struct {
	lookup LookupFunc
	warn   func(msg string)

	mu    sync.Mutex
	cache map[string]cachedKeyset
}

// cachedKeyset remembers a parse result and a SHA-256 of the env value it
// came from, so the cache never keeps a second long-lived copy of the
// private entries.
type cachedKeyset struct {
	digest [sha256.Size]byte
	keyset *Keyset
	err    error
}

// NewReader returns a Reader that reads keyset env vars through lookup.
func NewReader(lookup LookupFunc) *Reader {
	return &Reader{lookup: lookup, cache: make(map[string]cachedKeyset)}
}

// NewReaderWithWarn is NewReader plus warn, which receives the one warning a
// keyset parse emits when it skips future-version entries (spec 6.2 step 4).
// The warning names only the keyset and each skipped entry's position and
// version prefix. A cached parse does not warn again. warn may be nil.
func NewReaderWithWarn(lookup LookupFunc, warn func(msg string)) *Reader {
	r := NewReader(lookup)
	r.warn = warn
	return r
}

func (r *Reader) keyset(name string) (*Keyset, error) {
	value, set := r.lookup(name)
	if !set {
		return ParseKeyset(name, "", false)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	digest := sha256.Sum256([]byte(value))
	if c, ok := r.cache[name]; ok && c.digest == digest {
		return c.keyset, c.err
	}
	ks, err := ParseKeyset(name, value, true)
	if err == nil && r.warn != nil {
		if msg := ks.SkippedWarning(); msg != "" {
			r.warn(msg)
		}
	}
	// Cache a parsed keyset or a keyset_invalid verdict (both depend only on
	// the value). Never cache a runtime refusal: FIPS enforcement can differ
	// per goroutine (crypto/fips140.WithoutEnforcement), so a refusal on one
	// read must not poison the keyset for the client's life.
	var qe *Error
	if err == nil || (errors.As(err, &qe) && qe.Class == KeysetInvalid) {
		r.cache[name] = cachedKeyset{digest: digest, keyset: ks, err: err}
	}
	return ks, err
}

// Decrypt reads one stored qf1 or qf2 value (spec 8, qf2 spec 8): it
// dispatches on the prefix, and both formats share one parse of the keyset
// env var. Only the env var named by the value's keyset field is read, and
// only after that name passes spec 2. A qf2 value on a build without X-Wing
// fails unsupported_runtime before any env var is read.
func (r *Reader) Decrypt(v string) (string, error) {
	var ct *Ciphertext
	var err error
	if strings.HasPrefix(v, qf2Version+":") {
		if ct, err = ParseQf2(v); err != nil {
			return "", err
		}
		if !xwingAvailable() {
			return "", inFormat(errNoXWing(ct), qf2Format)
		}
	} else if ct, err = Parse(v); err != nil {
		return "", err
	}
	ks, err := r.keyset(ct.Keyset)
	if err != nil {
		if qe, ok := err.(*Error); ok && qe.Class == KeysetMissing {
			err = fail(KeysetMissing, "value is encrypted to %s fingerprint %s; %s", displayKeysetName(ct.Keyset), ct.Fingerprint, qe.detail)
		}
		return "", inFormat(err, ct.format)
	}
	return ks.open(ct)
}
