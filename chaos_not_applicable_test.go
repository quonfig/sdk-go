//go:build chaos

package quonfig

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// ITD v2026.12.14 chaos/README.md Timeline rules 4 and 5: the not_applicable
// expectation key, and no probe answering with the caller default when there
// is no client object to ask.

const case7Expr = "client.initState() == 'pending' AND client.getString('config.with.only.default.env.row', 'CODE-DEFAULT') == 'CODE-DEFAULT'"

// Without the key, a client.getString leaf with no client object fails the
// leaf. The probe used to return the caller default, which passed case 7
// vacuously.
func TestChaosExprGetStringWithNoClientFails(t *testing.T) {
	p := newChaosProbe()
	p.setInitState("pending")
	ec := &evalCtx{probe: p}
	r := evaluate(case7Expr, ec)
	if r.verdict != verdictFail {
		t.Fatalf("verdict=%s why=%q, want fail (no client object)", r.verdict, r.why)
	}
	if !strings.Contains(r.why, "no client object") {
		t.Fatalf("why=%q does not say there is no client object", r.why)
	}
}

func TestChaosLoaderAcceptsNotApplicable(t *testing.T) {
	doc := `
function: init_failure
tests:
  - name: t
    expectations:
      - within_ms: 5000
        must_hold_for_ms: 4500
        assert: "client.initState() == 'pending'"
        not_applicable:
          when: no_client_object_while_init_pending
          reason: "go NewClient returns no client object until init decides"
`
	if _, err := parseChaosScenario([]byte(doc)); err != nil {
		t.Fatalf("loader rejected not_applicable: %v", err)
	}
}

// The loader rejects a not_applicable object with an unknown key, an unknown
// when value, or a missing/blank reason, naming the problem.
func TestChaosLoaderRejectsBadNotApplicable(t *testing.T) {
	cases := map[string]struct{ body, wantInErr string }{
		"unknown when": {
			body:      "when: client_is_sad\n          reason: \"r\"",
			wantInErr: "client_is_sad",
		},
		"extra key": {
			body:      "when: no_client_object_while_init_pending\n          reason: \"r\"\n          until_ms: 5",
			wantInErr: "until_ms",
		},
		"missing reason": {
			body:      "when: no_client_object_while_init_pending",
			wantInErr: "reason",
		},
		"blank reason": {
			body:      "when: no_client_object_while_init_pending\n          reason: \"   \"",
			wantInErr: "reason",
		},
		"missing when": {
			body:      "reason: \"r\"",
			wantInErr: "when",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			doc := `
function: init_failure
tests:
  - name: t
    expectations:
      - within_ms: 5000
        assert: "client.initState() == 'pending'"
        not_applicable:
          ` + tc.body + "\n"
			_, err := parseChaosScenario([]byte(doc))
			if err == nil {
				t.Fatalf("want an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("error %q does not name %q", err, tc.wantInErr)
			}
		})
	}
	// Unknown sibling keys on the expectation are still rejected.
	doc := `
function: init_failure
tests:
  - name: t
    expectations:
      - within_ms: 5000
        assert: "x"
        not_applicable_when: no_client_object_while_init_pending
`
	if _, err := parseChaosScenario([]byte(doc)); err == nil || !strings.Contains(err.Error(), "not_applicable_when") {
		t.Fatalf("want an error naming not_applicable_when, got %v", err)
	}
}

func TestChaosLoaderDecodesNotApplicable(t *testing.T) {
	doc := `
function: init_failure
tests:
  - name: t
    expectations:
      - within_ms: 5000
        assert: "x"
        not_applicable:
          when: no_client_object_while_init_pending
          reason: "because"
`
	s, err := parseChaosScenario([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	na := s.Tests[0].Expectations[0].NotApplicable
	if na == nil || na.When != naNoClientWhileInitPending || na.Reason != "because" {
		t.Fatalf("decoded %+v", na)
	}
}

// case7Exp is case 7 as ITD v2026.12.14 ships it.
func case7Exp(withKey bool) chaosExpectation {
	e := chaosExpectation{WithinMs: 5000, MustHoldForMs: 4500, Assert: case7Expr}
	if withKey {
		e.NotApplicable = &chaosNotApplicable{When: naNoClientWhileInitPending, Reason: "no object until init decides"}
	}
	return e
}

// driveRunner steps one expectation from t=0 to until on the chaos tick, with
// rs(elapsed) giving the runner's client/initState at each tick and the
// expression evaluated against a probe that mirrors it.
func driveRunner(exp chaosExpectation, until time.Duration, rs func(time.Duration) (client *Client, initState string)) *chaosExpState {
	base := time.Unix(0, 0)
	s := &chaosExpState{exp: exp}
	p := newChaosProbe()
	ec := &evalCtx{probe: p}
	for el := time.Duration(0); el <= until && !s.terminal(); el += chaosTick {
		c, st := rs(el)
		p.mu.Lock()
		p.client = c
		p.initStatus = st
		p.mu.Unlock()
		stepChaosExpectation(s, base.Add(el), el, p.runnerState(), func() exprResult { return evaluate(exp.Assert, ec) })
	}
	finishChaosExpectation(s)
	return s
}

// go NewClient: no client object for the whole pending window, init returns
// after delivery comes back at 5000ms.
func goBlockingInit(el time.Duration) (*Client, string) {
	if el < 5200*time.Millisecond {
		return nil, "pending"
	}
	return &Client{}, "returned"
}

// Key present, never a client while pending: NOT_APPLICABLE at within_ms,
// never PASS, never SKIPPED.
func TestChaosStepNotApplicableWhenNoClientWhilePending(t *testing.T) {
	s := driveRunner(case7Exp(true), 8000*time.Millisecond, goBlockingInit)
	if !s.notApplicable || s.passed || s.failed || s.skipped {
		t.Fatalf("want NOT_APPLICABLE, got %+v", s)
	}
	if got := chaosVerdictOf(s); got != verdictNotApplicable {
		t.Fatalf("verdict=%s, want not applicable", got)
	}
}

// Not terminal before within_ms: the N/A ticks neither pass nor fail.
func TestChaosStepNotApplicableTicksAreNotTerminalBeforeWithin(t *testing.T) {
	base := time.Unix(0, 0)
	s := &chaosExpState{exp: case7Exp(true)}
	p := newChaosProbe()
	p.setInitState("pending")
	ec := &evalCtx{probe: p}
	for el := time.Duration(0); el <= 4800*time.Millisecond; el += chaosTick {
		stepChaosExpectation(s, base.Add(el), el, p.runnerState(), func() exprResult { return evaluate(case7Expr, ec) })
	}
	if s.terminal() || !s.heldSince.IsZero() {
		t.Fatalf("N/A ticks must not start a hold or end the expectation, got %+v", s)
	}
}

// Key present, a client object exists while pending (node/python/net
// shape): evaluated normally. The getter returns the default: PASS.
func TestChaosStepNotApplicableKeyInertWithClientPass(t *testing.T) {
	s := driveRunner(case7Exp(true), 8000*time.Millisecond, func(el time.Duration) (*Client, string) {
		if el < 5200*time.Millisecond {
			return &Client{}, "pending"
		}
		return &Client{}, "returned"
	})
	if !s.passed || s.notApplicable || s.failed {
		t.Fatalf("want PASS, got %+v", s)
	}
}

// Same shape, but the assertion is false (initState never 'pending' AND
// default): FAIL, not NOT_APPLICABLE.
func TestChaosStepNotApplicableKeyInertWithClientFail(t *testing.T) {
	exp := case7Exp(true)
	exp.Assert = "client.initState() == 'pending' AND client.getString('config.with.only.default.env.row', 'CODE-DEFAULT') == 'SOMETHING-ELSE'"
	s := driveRunner(exp, 8000*time.Millisecond, func(el time.Duration) (*Client, string) {
		if el < 5200*time.Millisecond {
			return &Client{}, "pending"
		}
		return &Client{}, "returned"
	})
	if !s.failed || s.passed || s.notApplicable {
		t.Fatalf("want FAIL, got %+v", s)
	}
}

// One tick with a client while pending is enough: the whole window is
// evaluated normally, so a hold that cannot complete FAILS rather than
// reporting NOT_APPLICABLE.
func TestChaosStepOneClientTickWhilePendingForcesNormalEvaluation(t *testing.T) {
	s := driveRunner(case7Exp(true), 8000*time.Millisecond, func(el time.Duration) (*Client, string) {
		switch {
		case el < 1000*time.Millisecond:
			return nil, "pending"
		case el < 5200*time.Millisecond:
			return &Client{}, "pending"
		}
		return &Client{}, "returned"
	})
	if !s.failed || s.passed || s.notApplicable {
		t.Fatalf("want FAIL (hold 4500ms cannot complete from 1000ms by 5000ms), got %+v", s)
	}
}

// Key absent, no client object: the getString leaf fails, so the
// expectation FAILS.
func TestChaosStepNoKeyNoClientFails(t *testing.T) {
	s := driveRunner(case7Exp(false), 8000*time.Millisecond, func(time.Duration) (*Client, string) { return nil, "pending" })
	if !s.failed || s.passed || s.notApplicable {
		t.Fatalf("want FAIL, got %+v", s)
	}
	if !strings.Contains(s.lastReason, "no client object") {
		t.Fatalf("lastReason=%q, want it to name the missing client object", s.lastReason)
	}
}

// Key present but the runner was never pending without a client (init had
// already returned): the declared state never occurred, so the expectation
// is evaluated and FAILS.
func TestChaosStepNotApplicableNeedsTheDeclaredState(t *testing.T) {
	s := driveRunner(case7Exp(true), 8000*time.Millisecond, func(time.Duration) (*Client, string) {
		return &Client{}, "returned"
	})
	if !s.failed || s.notApplicable {
		t.Fatalf("want FAIL, got %+v", s)
	}
}

// The run summary counts NOT_APPLICABLE on its own and the report prints the
// YAML reason.
func TestChaosSkipTallyCountsNotApplicable(t *testing.T) {
	tally := newChaosSkipTally()
	rec := &recordingTB{TB: t}
	exp := case7Exp(true)
	reportChaosExpectation(rec, tally, 1, exp, verdictNotApplicable, 0, "", nil)
	tally.report(rec)
	out := strings.Join(rec.lines, "\n")
	for _, want := range []string{"NOT_APPLICABLE", exp.NotApplicable.Reason, "not applicable: 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("report output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "PASS") || strings.Contains(out, "SKIP ") {
		t.Errorf("NOT_APPLICABLE must not be reported as PASS or SKIP:\n%s", out)
	}
	if rec.failed {
		t.Errorf("NOT_APPLICABLE must not fail the test")
	}
}

// recordingTB captures Logf/Errorf output.
type recordingTB struct {
	testing.TB
	lines  []string
	failed bool
}

func (r *recordingTB) Helper() {}
func (r *recordingTB) Logf(format string, args ...any) {
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}
func (r *recordingTB) Errorf(format string, args ...any) {
	r.failed = true
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

// The init goroutine binds the client and flips initState to 'returned' in
// one step, and runnerState reads both together, so no tick can observe a
// client object while init is still 'pending' (that would make case 7
// applicable on go and fail it).
func TestChaosProbeBindReturnedClientIsAtomic(t *testing.T) {
	for i := 0; i < 20000; i++ {
		p := newChaosProbe()
		p.setInitState("pending")
		done := make(chan struct{})
		seen := make(chan bool, 1)
		go func() {
			bad := false
			for {
				select {
				case <-done:
					seen <- bad
					return
				default:
				}
				if rs := p.runnerState(); rs.hasClient && rs.initState == "pending" {
					bad = true
				}
			}
		}()
		p.bindReturnedClient(&Client{})
		for j := 0; j < 50; j++ {
			p.runnerState()
		}
		close(done)
		if <-seen {
			t.Fatalf("iteration %d: a tick saw a client object while initState was 'pending'", i)
		}
	}
}
