package weekly

import (
	"path/filepath"
	"testing"
	"time"
)

// limit is the share most tests run under: ten percentage points.
const limit int64 = 10_000_000

func TestLocalWindowsExcludeIdleAndDoNotRegainBudget(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	s, err := Open(filepath.Join(t.TempDir(), "weekly.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	observe := func(used float64) {
		t.Helper()
		if err := s.Observe("a", reset, used, now); err != nil {
			t.Fatal(err)
		}
	}
	observe(20)
	observe(60) // other users while idle: never charged
	for i, before := range []float64{60, 66} {
		a := Attempt{ID: string(rune('a' + i)), Account: "a", RequestID: string(rune('r' + i)), SelectionID: string(rune('s' + i)), AuthID: "auth", Before: before}
		if err := s.Begin(a, limit, now); err != nil {
			t.Fatal(err)
		}
		if err := s.Begin(Attempt{ID: "concurrent", Account: "a", RequestID: "r", SelectionID: "s", AuthID: "auth", Before: before}, limit, now); err == nil {
			t.Fatal("concurrent window admitted")
		}
		if _, err := s.Complete(a.RequestID); err != nil {
			t.Fatal(err)
		}
		observe(before + 6)
	}
	p, reason, _ := s.Read("a", limit, now)
	if p.Used != 12_000_000 || p.Requests != 2 || reason != "local_budget_exhausted" {
		t.Fatal(p, reason)
	}
	observe(90)
	p, _, _ = s.Read("a", limit, now)
	if p.Used != 12_000_000 {
		t.Fatal("idle consumption charged")
	}
	if err := s.Observe("a", reset.Add(7*24*time.Hour), 5, now); err == nil {
		t.Fatal("early reset accepted")
	}
	if err := s.Observe("a", reset.Add(7*24*time.Hour), 5, reset.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	p, reason, _ = s.Read("a", limit, reset.Add(time.Minute))
	if p.Used != 0 || reason != "ready" {
		t.Fatal("new week did not recover", p, reason)
	}
}
func TestRestartKeepsUnknownAttemptFrozen(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "weekly.db")
	s, _ := Open(path)
	s.Observe("a", now.Add(time.Hour), 20, now)
	s.Begin(Attempt{ID: "a", Account: "a", RequestID: "r", SelectionID: "s", AuthID: "auth", Before: 20}, limit, now)
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Observe("a", now.Add(time.Hour), 25, now)
	_, reason, _ := s.Read("a", limit, now)
	if reason != "usage_unconfirmed" {
		t.Fatal("interrupted attempt lost", reason)
	}
}

func TestCompletedSnapshotRetryAndLateUsageAreDurable(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	path := filepath.Join(t.TempDir(), "weekly.db")
	s, _ := Open(path)
	if err := s.Observe("a", reset, 20, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Begin(Attempt{ID: "attempt", Account: "a", RequestID: "lifecycle", SelectionID: "selection", AuthID: "auth", Before: 20}, limit, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete("lifecycle"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Observe("a", reset, 19, now); err == nil {
		t.Fatal("backward read settled a request")
	}
	if err = s.Observe("a", reset, 23, now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = s.Tokens("selection", "auth", "execution", 1000, 100, 50, 10); err != nil {
			t.Fatal(err)
		}
	}
	p, reason, err := s.Read("a", limit, now)
	if err != nil || p.Used != 3_000_000 || p.Requests != 1 || p.Input != 1000 || reason != "ready" {
		t.Fatal(p, reason, err)
	}
}

func TestEarlyBackgroundReadCannotShortenSettlementDelay(t *testing.T) {
	now := time.Now()
	s, err := Open(filepath.Join(t.TempDir(), "weekly.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reset := now.Add(time.Hour)
	s.Observe("a", reset, 20, now)
	s.Begin(Attempt{ID: "a", Account: "a", RequestID: "r", SelectionID: "s", AuthID: "auth", Before: 20}, limit, now)
	s.CompleteAfter("r", 2*time.Second, now)
	s.Observe("a", reset, 20, now.Add(time.Second))
	p, reason, _ := s.Read("a", limit, now.Add(time.Second))
	if p.Requests != 0 || reason != "usage_unconfirmed" {
		t.Fatal("early poll released pending request", p, reason)
	}
	s.Observe("a", reset, 23, now.Add(3*time.Second))
	p, reason, _ = s.Read("a", limit, now.Add(3*time.Second))
	if p.Used != 3_000_000 || reason != "ready" {
		t.Fatal(p, reason)
	}
}

// begin, tokens, complete: one request window that ended at `at`.
func window(t *testing.T, s *Store, id string, before float64, input int64, at time.Time) {
	t.Helper()
	if err := s.Begin(Attempt{ID: id, Account: "a", RequestID: "r" + id, SelectionID: "s" + id, AuthID: "auth", Before: before}, limit, at); err != nil {
		t.Fatal(err)
	}
	if err := s.Tokens("s"+id, "auth", "receipt"+id, input, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompleteAfter("r"+id, 2*time.Second, at); err != nil {
		t.Fatal(err)
	}
}

func TestLocalSettlementIsProvisionalUntilTheNextSnapshot(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	s, err := Open(filepath.Join(t.TempDir(), "weekly.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Observe("a", reset, 20, now)
	// One window settled by the provider gives this period its rate:
	// 3 points for 300k input tokens.
	window(t, s, "1", 20, 300_000, now)
	if closed, _ := s.SettleLocal("a", 10*time.Second, now.Add(5*time.Second)); closed {
		t.Fatal("settled locally before the grace period ended")
	}
	if err = s.Observe("a", reset, 23, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	// Two windows without a snapshot are charged by token weight and release
	// the account each time.
	now = now.Add(time.Minute)
	window(t, s, "2", 23, 100_000, now)
	if _, reason, _ := s.Read("a", limit, now); reason != "usage_unconfirmed" {
		t.Fatal(reason)
	}
	if closed, err := s.SettleLocal("a", 10*time.Second, now.Add(12*time.Second)); !closed || err != nil {
		t.Fatal("not settled locally after the grace period", err)
	}
	window(t, s, "3", 23, 200_000, now.Add(20*time.Second))
	if closed, _ := s.SettleLocal("a", 0, now.Add(22*time.Second)); !closed {
		t.Fatal("second window not settled locally")
	}
	p, reason, _ := s.Read("a", limit, now)
	if p.Used != 6_000_000 || p.Provisional != 3_000_000 || p.Requests != 3 || p.Local != 2 || reason != "ready" {
		t.Fatal(p, reason)
	}
	// A snapshot read before the last window was due settles nothing, and a
	// lower read is never turned into a refund.
	s.Observe("a", reset, 30, now.Add(21*time.Second))
	s.Observe("a", reset, 22, now.Add(time.Minute))
	if p, _, _ = s.Read("a", limit, now); p.Used != 6_000_000 || !p.SpanOpen {
		t.Fatal("span closed without usable evidence", p)
	}
	// The next good snapshot replaces both estimates with the delta since the
	// snapshot the span started from; later idle growth is free again.
	s.Observe("a", reset, 25, now.Add(2*time.Minute))
	s.Observe("a", reset, 60, now.Add(3*time.Minute))
	p, _, _ = s.Read("a", limit, now)
	if p.Used != 5_000_000 || p.Provisional != 0 || p.SpanOpen || p.Requests != 3 {
		t.Fatal(p)
	}
	// The trued-up span joined the evidence: 5 points for 600k tokens.
	window(t, s, "4", 60, 120_000, now.Add(4*time.Minute))
	s.SettleLocal("a", 0, now.Add(5*time.Minute))
	if p, _, _ = s.Read("a", limit, now); p.Provisional != 1_000_000 {
		t.Fatal("rate did not include the reconciled span", p)
	}
}

func TestSpanClosesWithTheNextProviderSettledWindowAndEarlyRateIsNotTrusted(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	s, err := Open(filepath.Join(t.TempDir(), "weekly.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Observe("a", reset, 20, now)
	// 1 point observed for 1k tokens is a reporting step, not a rate.
	window(t, s, "1", 20, 1_000, now)
	s.Observe("a", reset, 21, now.Add(3*time.Second))
	window(t, s, "2", 21, 500_000, now.Add(10*time.Second))
	s.SettleLocal("a", 0, now.Add(13*time.Second))
	p, _, _ := s.Read("a", limit, now)
	if p.Used != 1_000_000 || p.Provisional != 0 || !p.SpanOpen {
		t.Fatal("untrusted rate was charged", p)
	}
	// A snapshot during the next running window cannot be split; the window's
	// own snapshot then covers the span and itself in one delta.
	window(t, s, "3", 21, 100_000, now.Add(20*time.Second))
	s.Observe("a", reset, 24, now.Add(21*time.Second))
	if p, _, _ = s.Read("a", limit, now); p.Used != 1_000_000 {
		t.Fatal("span reconciled under a pending window", p)
	}
	if err = s.Observe("a", reset, 26, now.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	p, reason, _ := s.Read("a", limit, now)
	if p.Used != 6_000_000 || p.Requests != 3 || p.SpanOpen || reason != "ready" {
		t.Fatal(p, reason)
	}
}

func TestLimitIsAppliedAsGivenAndCanChangeWithinAPeriod(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	s, err := Open(filepath.Join(t.TempDir(), "weekly.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Observe("a", reset, 20, now)
	window(t, s, "1", 20, 1_000, now)
	s.Observe("a", reset, 23, now.Add(3*time.Second))
	// Three points used: over a 2.5 limit, inside the default ten.
	attempt := Attempt{ID: "2", Account: "a", RequestID: "r2", SelectionID: "s2", AuthID: "auth", Before: 23}
	if _, reason, _ := s.Read("a", 2_500_000, now); reason != "local_budget_exhausted" {
		t.Fatal(reason)
	}
	if err := s.Begin(attempt, 2_500_000, now); err == nil || err.Error() != "local_budget_exhausted" {
		t.Fatal("window opened beyond the limit", err)
	}
	// Raising the limit reopens the account without touching what it used.
	if p, reason, _ := s.Read("a", limit, now); reason != "ready" || p.Used != 3_000_000 {
		t.Fatal(p, reason)
	}
	if err := s.Begin(attempt, limit, now); err != nil {
		t.Fatal(err)
	}
}
