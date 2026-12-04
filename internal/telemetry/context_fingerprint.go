package telemetry

import (
	"hash/maphash"
	"math"
	"math/bits"
	"sync"
	"time"
)

// Context dedupe before the queue (qfg-d20qz).
//
// Every evaluation records its context. Recording means a deep copy, a channel
// send and a wake-up of the consumer goroutine, and for a context the
// aggregators have already taken in this window all of that work ends in a
// no-op. The types here let the evaluating goroutine recognize that case and
// skip the record entirely.
//
// The skip is exact, not a sampling shortcut. A context is skipped only when
// processing it right now would change nothing in either aggregator:
//
//   - The consumer adds a fingerprint to the recorded set only after it has
//     processed that context and seen that processing it again is a no-op:
//     every field is stored with the same type, and its example is either
//     already held or rate-limited until a known time.
//   - Everything that could turn that no-op back into a change removes the
//     fingerprint first: a flush (which clears the shapes) empties the set
//     before the aggregators are cleared, a field that changes type empties
//     it, and the rate-limit expiry is stored with the entry and checked
//     against the clock.
//   - The evaluating goroutine skips only while no context record is queued,
//     so no context recorded before this one is still waiting to change the
//     context aggregators. Queued evaluation records never touch them.
//
// Contexts holding anything but plain scalars and string lists are not
// fingerprinted and are always recorded, as before.

// ContextFingerprint identifies everything about a context set that the
// context aggregators look at: the context names, each field's name and Go
// type, and (when example contexts are collected) the values of the "key" and
// "trackingId" fields. Two context sets with the same fingerprint are
// interchangeable to the aggregators. The zero value is not valid.
type ContextFingerprint struct {
	a, b  uint64
	valid bool
}

// Valid reports whether the fingerprint describes a context set. An invalid
// fingerprint never matches the recorded set.
func (f ContextFingerprint) Valid() bool { return f.valid }

// ContextFingerprinter builds a ContextFingerprint without allocating. Call
// BeginContext, Field for each property and EndContext for every named
// context, in any order, then Sum. Two independent 64-bit hashes are kept so
// that a collision between two different context sets is not a practical
// concern.
type ContextFingerprinter struct {
	seedA, seedB maphash.Seed
	withIdentity bool

	a, b         uint64 // sum over the finished contexts
	nameA, nameB uint64 // hash of the open context's name
	fieldsA      uint64 // sum over the open context's fields
	fieldsB      uint64
	fields       uint64 // number of fields in the open context
	unsupported  bool
}

// Go types a fingerprint covers. Each has a fixed inferFieldType and passes
// through the context copy unchanged (or, for []string, as a copy of the same
// type), so the type alone decides what the shape aggregator stores.
const (
	fpNil uint64 = iota + 1
	fpString
	fpBool
	fpInt
	fpInt32
	fpInt64
	fpFloat32
	fpFloat64
	fpStringSlice
)

const (
	fpMulType  = 0x9e3779b97f4a7c15
	fpMulValue = 0xc2b2ae3d27d4eb4f
	fpMulCount = 0x165667b19e3779f9
)

// fpMix is the splitmix64 finalizer.
func fpMix(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

// BeginContext starts a named context.
func (f *ContextFingerprinter) BeginContext(name string) {
	f.fieldsA, f.fieldsB, f.fields = 0, 0, 0
	if f.unsupported {
		return
	}
	f.nameA = maphash.String(f.seedA, name)
	f.nameB = maphash.String(f.seedB, name)
}

// Field adds one property of the open context.
func (f *ContextFingerprinter) Field(name string, value interface{}) {
	if f.unsupported {
		return
	}
	identity := f.withIdentity && (name == "key" || name == "trackingId")

	var code, valueA, valueB uint64
	switch v := value.(type) {
	case nil:
		code = fpNil
	case string:
		code = fpString
		if identity {
			valueA, valueB = maphash.String(f.seedA, v), maphash.String(f.seedB, v)
		}
	case bool:
		code = fpBool
		if v {
			valueA = 1
		}
		valueB = valueA
	case int:
		code, valueA, valueB = fpInt, uint64(v), uint64(v)
	case int32:
		code, valueA, valueB = fpInt32, uint64(v), uint64(v)
	case int64:
		code, valueA, valueB = fpInt64, uint64(v), uint64(v)
	case float32:
		code = fpFloat32
		valueA = uint64(math.Float32bits(v))
		valueB = valueA
	case float64:
		code = fpFloat64
		valueA = math.Float64bits(v)
		valueB = valueA
	case []string:
		if identity {
			f.unsupported = true
			return
		}
		code = fpStringSlice
	default:
		f.unsupported = true
		return
	}
	if !identity {
		valueA, valueB = 0, 0
	}

	f.fieldsA += fpMix(maphash.String(f.seedA, name) + code*fpMulType + fpMix(valueA)*fpMulValue)
	f.fieldsB += fpMix(maphash.String(f.seedB, name) + code*fpMulType + fpMix(valueB^fpMulCount)*fpMulValue)
	f.fields++
}

// EndContext finishes the open context.
func (f *ContextFingerprinter) EndContext() {
	if f.unsupported {
		return
	}
	f.a += fpMix(f.nameA ^ bits.RotateLeft64(f.fieldsA, 31) ^ (f.fields+1)*fpMulCount)
	f.b += fpMix(f.nameB ^ bits.RotateLeft64(f.fieldsB, 29) ^ (f.fields+1)*fpMulCount)
}

// Sum returns the fingerprint. It is invalid if any value had a type the
// fingerprint does not cover.
func (f *ContextFingerprinter) Sum() ContextFingerprint {
	if f.unsupported {
		return ContextFingerprint{}
	}
	return ContextFingerprint{a: f.a, b: f.b, valid: true}
}

// maxRecordedContexts caps the recorded set. A workload with more distinct
// contexts than this in one window simply records the rest as before.
const maxRecordedContexts = 4096

// recordedContexts is the set of fingerprints whose contexts need no
// recording right now. The value is the time the entry stops being true (the
// example rate limit expiring); the zero time means it holds until cleared.
type recordedContexts struct {
	mu sync.RWMutex
	m  map[ContextFingerprint]time.Time
}

func (r *recordedContexts) lookup(fp ContextFingerprint) (until time.Time, ok bool) {
	r.mu.RLock()
	until, ok = r.m[fp]
	r.mu.RUnlock()
	return until, ok
}

func (r *recordedContexts) add(fp ContextFingerprint, until time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = make(map[ContextFingerprint]time.Time)
	}
	if _, ok := r.m[fp]; !ok && len(r.m) >= maxRecordedContexts {
		return
	}
	r.m[fp] = until
}

func (r *recordedContexts) clear() {
	r.mu.Lock()
	if len(r.m) > 0 {
		r.m = nil
	}
	r.mu.Unlock()
}

func (r *recordedContexts) len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.m)
}
