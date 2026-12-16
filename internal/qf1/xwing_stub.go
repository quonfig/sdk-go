//go:build !go1.24 || quonfig_noxwing

package qf1

import "errors"

// A build without X-Wing: Go before 1.24 has no crypto/mlkem or crypto/sha3
// (qf2 spec 9.4). Every qf2 value fails unsupported_runtime; qf2-priv- entries
// are checked for form and held, not usable; qf1 is unaffected. The
// quonfig_noxwing tag selects this file on a newer toolchain, for tests.

const xwingBuilt = false

// errXWingUnavailable is what the X-Wing functions return here. Readers check
// xwingAvailable first and never reach them.
var errXWingUnavailable = errors.New("this build has no X-Wing")

const xwingBuildNote = ", without X-Wing"

type xwingKey struct{}

func xwingExpand([]byte) []byte { return nil }

func newXWingKey([]byte) (*xwingKey, error) { return nil, errXWingUnavailable }

func (k *xwingKey) public() []byte { return nil }

func (k *xwingKey) decapsulate([]byte) (ssM, ssX, ss []byte, err error) {
	return nil, nil, nil, errXWingUnavailable
}
