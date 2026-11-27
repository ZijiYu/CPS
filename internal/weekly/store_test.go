package weekly

import (
	"path/filepath"
	"testing"
	"time"
)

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
		if err := s.Begin(a, now); err != nil {
			t.Fatal(err)
		}
		if err := s.Begin(Attempt{ID: "concurrent", Account: "a", RequestID: "r", SelectionID: "s", AuthID: "auth", Before: before}, now); err == nil {
			t.Fatal("concurrent window admitted")
		}
		if _, err := s.Complete(a.RequestID); err != nil {
			t.Fatal(err)
		}
		observe(before + 6)
	}
	p, reason, _ := s.Read("a", now)
	if p.Used != 12_000_000 || p.Requests != 2 || reason != "local_budget_exhausted" {
		t.Fatal(p, reason)
	}
	observe(90)
	p, _, _ = s.Read("a", now)
	if p.Used != 12_000_000 {
		t.Fatal("idle consumption charged")
	}
	if err := s.Observe("a", reset.Add(7*24*time.Hour), 5, now); err == nil {
		t.Fatal("early reset accepted")
	}
	if err := s.Observe("a", reset.Add(7*24*time.Hour), 5, reset.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	p, reason, _ = s.Read("a", reset.Add(time.Minute))
	if p.Used != 0 || reason != "ready" {
		t.Fatal("new week did not recover", p, reason)
	}
}
func TestRestartKeepsUnknownAttemptFrozen(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "weekly.db")
	s, _ := Open(path)
	s.Observe("a", now.Add(time.Hour), 20, now)
	s.Begin(Attempt{ID: "a", Account: "a", RequestID: "r", SelectionID: "s", AuthID: "auth", Before: 20}, now)
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Observe("a", now.Add(time.Hour), 25, now)
	_, reason, _ := s.Read("a", now)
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
	if err := s.Begin(Attempt{ID: "attempt", Account: "a", RequestID: "lifecycle", SelectionID: "selection", AuthID: "auth", Before: 20}, now); err != nil {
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
	p, reason, err := s.Read("a", now)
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
	s.Begin(Attempt{ID: "a", Account: "a", RequestID: "r", SelectionID: "s", AuthID: "auth", Before: 20}, now)
	s.CompleteAfter("r", 2*time.Second, now)
	s.Observe("a", reset, 20, now.Add(time.Second))
	p, reason, _ := s.Read("a", now.Add(time.Second))
	if p.Requests != 0 || reason != "usage_unconfirmed" {
		t.Fatal("early poll released pending request", p, reason)
	}
	s.Observe("a", reset, 23, now.Add(3*time.Second))
	p, reason, _ = s.Read("a", now.Add(3*time.Second))
	if p.Used != 3_000_000 || reason != "ready" {
		t.Fatal(p, reason)
	}
}
