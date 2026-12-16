//go:build go1.24 && !quonfig_noxwing

package qf1

import (
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/sha3"
)

// X-Wing (draft-connolly-cfrg-xwing-kem-11 section 5, restated in qf2 spec
// 5.2), composed from crypto/mlkem, crypto/ecdh and crypto/sha3. Go's
// crypto/hpke has X-Wing but does not expose the bare shared secret.
//
// This file needs Go 1.24. go.mod stays at go 1.23 (qf2 spec decision B), so
// an older toolchain builds xwing_stub.go instead and every qf2 value fails
// unsupported_runtime. The quonfig_noxwing build tag forces the stub on a
// newer toolchain, so CI can run the whole suite as a build without X-Wing.

const xwingBuilt = true

const xwingBuildNote = ""

type xwingKey struct {
	dk  *mlkem.DecapsulationKey768
	skX *ecdh.PrivateKey // sk_X, used unclamped as stored and clamped at use
	pub []byte           // pk_M || pk_X, 1216 bytes
}

// xwingExpand is SHAKE256(seed, 96): d || z for ML-KEM-768, then sk_X.
func xwingExpand(seed []byte) []byte { return sha3.SumSHAKE256(seed, 96) }

// newXWingKey expands a 32-byte seed. Any 32 bytes are a valid seed and a
// valid X25519 scalar, so an error here is a runtime restriction (crypto/ecdh
// refusing X25519 under fips140=only), not a bad key.
func newXWingKey(seed []byte) (*xwingKey, error) {
	expanded := xwingExpand(seed)
	dk, err := mlkem.NewDecapsulationKey768(expanded[0:64])
	if err != nil {
		return nil, err
	}
	skX, err := ecdh.X25519().NewPrivateKey(expanded[64:96])
	if err != nil {
		return nil, err
	}
	pub := make([]byte, 0, xwingPublicKeyLength)
	pub = append(append(pub, dk.EncapsulationKey().Bytes()...), skX.PublicKey().Bytes()...)
	return &xwingKey{dk: dk, skX: skX, pub: pub}, nil
}

func (k *xwingKey) public() []byte { return k.pub }

// decapsulate returns ss_M, ss_X and the combined ss for a 1120-byte X-Wing
// ciphertext (qf2 spec 5.2). The error is errPublicKeyRefused (a runtime
// restriction) or the library's refusal of a small-order ct_X, which IS the
// all-zero failure (invalid_ephemeral_key). ML-KEM decapsulation of a
// 1088-byte input never fails: a ciphertext not made for this key yields a
// pseudorandom secret (implicit rejection) and the GCM tag then fails.
func (k *xwingKey) decapsulate(ct []byte) (ssM, ssX, ss []byte, err error) {
	ctM, ctX := ct[:mlkemCiphertextLength], ct[mlkemCiphertextLength:xwingCiphertextLength]
	ssM, err = k.dk.Decapsulate(ctM)
	if err != nil {
		return nil, nil, nil, err
	}
	ssX, err = x25519With(k.skX, ctX)
	if err != nil {
		return nil, nil, nil, err
	}
	pkX := k.pub[mlkemPublicKeyLength:]
	h := sha3.New256()
	for _, part := range [][]byte{ssM, ssX, ctX, pkX, xwingLabel} {
		h.Write(part)
	}
	return ssM, ssX, h.Sum(nil), nil
}
