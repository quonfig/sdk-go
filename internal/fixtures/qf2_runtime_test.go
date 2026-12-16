package fixtures

import "github.com/quonfig/sdk-go/v3/internal/qf1"

// xwingAvailable is the capability probe the generated qf2 suite
// (secrets_qf2_generated_test.go, integration-test-data --with=qf2) asks to
// choose a `requires: xwing` case's expectation. It is the SDK's own probe
// (qf2 spec 9.4): fixed by the build, true on Go 1.24 or later and false on
// an older toolchain or under the quonfig_noxwing test tag. It never compares
// version numbers. Hand-written; the generator does not emit it.
func xwingAvailable() bool { return qf1.XWingAvailable() }
