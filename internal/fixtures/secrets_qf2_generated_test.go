// Code generated from integration-test-data/tests/eval-qf2/secrets_qf2.yaml. DO NOT EDIT.
// Regenerate with:
//   cd integration-test-data/generators && npm run generate -- --target=go --with=qf2
// Source: integration-test-data/generators/src/targets/go.ts

package fixtures

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// decrypts a qf2 secret on a keyset holding a qf1 and a qf2 key
func TestSecretsQf2_DecryptsAQf2SecretOnAKeysetHoldingAQf1AndAQf2Key(t *testing.T) {
	if xwingAvailable() {
		t.Setenv("QUONFIG_KEYSET", qf1TestKeyset("QUONFIG_KEYSET/1"))
		t.Setenv("QUONFIG_KEYSETX", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
		t.Setenv("QUONFIG_KEYSET_TEST", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
		t.Setenv("QUONFIG_KEYSET_TEST_MIXED", qf2TestKeyset("QUONFIG_KEYSET_TEST/1", "qf2:QUONFIG_KEYSET_TEST_MIXED key 2"))
		t.Setenv("QUONFIG_KEYSET_TEST_PROD", qf1TestKeyset("QUONFIG_KEYSET_TEST_PROD/new", "QUONFIG_KEYSET_TEST_PROD/old"))
		c := mustPublicClient(t)
		got, ok, _ := c.GetStringValue("qf2.secret.mixed", nil)
		if !ok {
			got = "DEFAULT"
		}
		want := "sk_test_mixed_keyset_value"
		assert.Equal(t, want, got)
	} else {
		t.Setenv("QUONFIG_KEYSET", qf1TestKeyset("QUONFIG_KEYSET/1"))
		t.Setenv("QUONFIG_KEYSETX", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
		t.Setenv("QUONFIG_KEYSET_TEST", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
		t.Setenv("QUONFIG_KEYSET_TEST_MIXED", qf2TestKeyset("QUONFIG_KEYSET_TEST/1", "qf2:QUONFIG_KEYSET_TEST_MIXED key 2"))
		t.Setenv("QUONFIG_KEYSET_TEST_PROD", qf1TestKeyset("QUONFIG_KEYSET_TEST_PROD/new", "QUONFIG_KEYSET_TEST_PROD/old"))
		c := mustPublicClient(t)
		got, ok, _ := c.GetStringValue("qf2.secret.mixed", nil)
		if !ok {
			got = "DEFAULT"
		}
		want := "DEFAULT"
		assert.Equal(t, want, got)
	}
}

// decrypts a qf1 secret on a keyset that also holds a qf2 key, on every runtime
func TestSecretsQf2_DecryptsAQf1SecretOnAKeysetThatAlsoHoldsAQf2KeyOnEveryRuntime(t *testing.T) {
	t.Setenv("QUONFIG_KEYSET", qf1TestKeyset("QUONFIG_KEYSET/1"))
	t.Setenv("QUONFIG_KEYSETX", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST_MIXED", qf2TestKeyset("QUONFIG_KEYSET_TEST/1", "qf2:QUONFIG_KEYSET_TEST_MIXED key 2"))
	t.Setenv("QUONFIG_KEYSET_TEST_PROD", qf1TestKeyset("QUONFIG_KEYSET_TEST_PROD/new", "QUONFIG_KEYSET_TEST_PROD/old"))
	c := mustPublicClient(t)
	got, ok, _ := c.GetStringValue("qf2.secret.mixed.legacy", nil)
	if !ok {
		got = "DEFAULT"
	}
	want := "qf1 value, mixed keyset"
	assert.Equal(t, want, got)
}

// qf2 secret whose fingerprint names the keyset's qf1 key returns the default
func TestSecretsQf2_Qf2SecretWhoseFingerprintNamesTheKeysetSQf1KeyReturnsTheDefault(t *testing.T) {
	t.Setenv("QUONFIG_KEYSET", qf1TestKeyset("QUONFIG_KEYSET/1"))
	t.Setenv("QUONFIG_KEYSETX", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST_MIXED", qf2TestKeyset("QUONFIG_KEYSET_TEST/1", "qf2:QUONFIG_KEYSET_TEST_MIXED key 2"))
	t.Setenv("QUONFIG_KEYSET_TEST_PROD", qf1TestKeyset("QUONFIG_KEYSET_TEST_PROD/new", "QUONFIG_KEYSET_TEST_PROD/old"))
	c := mustPublicClient(t)
	got, ok, _ := c.GetStringValue("qf2.secret.names.legacy", nil)
	if !ok {
		got = "DEFAULT"
	}
	want := "DEFAULT"
	assert.Equal(t, want, got)
}

// qf1 secret whose fingerprint names the keyset's qf2 key returns the default
func TestSecretsQf2_Qf1SecretWhoseFingerprintNamesTheKeysetSQf2KeyReturnsTheDefault(t *testing.T) {
	t.Setenv("QUONFIG_KEYSET", qf1TestKeyset("QUONFIG_KEYSET/1"))
	t.Setenv("QUONFIG_KEYSETX", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST_MIXED", qf2TestKeyset("QUONFIG_KEYSET_TEST/1", "qf2:QUONFIG_KEYSET_TEST_MIXED key 2"))
	t.Setenv("QUONFIG_KEYSET_TEST_PROD", qf1TestKeyset("QUONFIG_KEYSET_TEST_PROD/new", "QUONFIG_KEYSET_TEST_PROD/old"))
	c := mustPublicClient(t)
	got, ok, _ := c.GetStringValue("qf2.secret.legacy.names.pq", nil)
	if !ok {
		got = "DEFAULT"
	}
	want := "DEFAULT"
	assert.Equal(t, want, got)
}

// qf2 secret on a keyset that holds only a qf1 key returns the default
func TestSecretsQf2_Qf2SecretOnAKeysetThatHoldsOnlyAQf1KeyReturnsTheDefault(t *testing.T) {
	t.Setenv("QUONFIG_KEYSET", qf1TestKeyset("QUONFIG_KEYSET/1"))
	t.Setenv("QUONFIG_KEYSETX", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST_MIXED", qf2TestKeyset("QUONFIG_KEYSET_TEST/1", "qf2:QUONFIG_KEYSET_TEST_MIXED key 2"))
	t.Setenv("QUONFIG_KEYSET_TEST_PROD", qf1TestKeyset("QUONFIG_KEYSET_TEST_PROD/new", "QUONFIG_KEYSET_TEST_PROD/old"))
	c := mustPublicClient(t)
	got, ok, _ := c.GetStringValue("qf2.secret.keyset.legacy.only", nil)
	if !ok {
		got = "DEFAULT"
	}
	want := "DEFAULT"
	assert.Equal(t, want, got)
}

// secret in a later format (qf3) returns the default
func TestSecretsQf2_SecretInALaterFormatQf3ReturnsTheDefault(t *testing.T) {
	t.Setenv("QUONFIG_KEYSET", qf1TestKeyset("QUONFIG_KEYSET/1"))
	t.Setenv("QUONFIG_KEYSETX", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST_MIXED", qf2TestKeyset("QUONFIG_KEYSET_TEST/1", "qf2:QUONFIG_KEYSET_TEST_MIXED key 2"))
	t.Setenv("QUONFIG_KEYSET_TEST_PROD", qf1TestKeyset("QUONFIG_KEYSET_TEST_PROD/new", "QUONFIG_KEYSET_TEST_PROD/old"))
	c := mustPublicClient(t)
	got, ok, _ := c.GetStringValue("qf2.secret.future.version", nil)
	if !ok {
		got = "DEFAULT"
	}
	want := "DEFAULT"
	assert.Equal(t, want, got)
}

// qf2 secret whose X25519 ciphertext has the top bit set is refused
func TestSecretsQf2_Qf2SecretWhoseX25519CiphertextHasTheTopBitSetIsRefused(t *testing.T) {
	t.Setenv("QUONFIG_KEYSET", qf1TestKeyset("QUONFIG_KEYSET/1"))
	t.Setenv("QUONFIG_KEYSETX", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST", qf1TestKeyset("QUONFIG_KEYSET_TEST/1"))
	t.Setenv("QUONFIG_KEYSET_TEST_MIXED", qf2TestKeyset("QUONFIG_KEYSET_TEST/1", "qf2:QUONFIG_KEYSET_TEST_MIXED key 2"))
	t.Setenv("QUONFIG_KEYSET_TEST_PROD", qf1TestKeyset("QUONFIG_KEYSET_TEST_PROD/new", "QUONFIG_KEYSET_TEST_PROD/old"))
	c := mustPublicClient(t)
	got, ok, _ := c.GetStringValue("qf2.secret.kem.top.bit", nil)
	if !ok {
		got = "DEFAULT"
	}
	want := "DEFAULT"
	assert.Equal(t, want, got)
}
