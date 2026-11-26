package ledger

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T) (*Store, time.Time) {
	t.Helper()
	s, e := Open(filepath.Join(t.TempDir(), "ledger.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	reset := now.Add(24 * time.Hour)
	if e = s.Observe("a", "Account A", reset, 50, nil, nil, now); e != nil {
		t.Fatal(e)
	}
	if e = s.ConfigureAccount("a", "", 10000, false, now); e != nil {
		t.Fatal(e)
	}
	return s, now
}
func entry(id string, amount int64) Reservation {
	return Reservation{ID: id, RequestID: id, SelectionID: id, AccountID: "a", AuthID: "auth-a", Amount: amount}
}
func current(t *testing.T, s *Store, now time.Time) View {
	t.Helper()
	v, e := s.Views(100, time.Hour, now)
	if e != nil || len(v) != 1 {
		t.Fatalf("views: %v %v", v, e)
	}
	return v[0]
}

func TestLocalBudgetAndExternalUsage(t *testing.T) {
	s, now := fixture(t)
	if e := s.Reserve(entry("r1", 600), time.Hour, 2, now); e != nil {
		t.Fatal(e)
	}
	if e := s.Settle("r1", "receipt", 600, Tokens{Input: 600}, now); e != nil {
		t.Fatal(e)
	}
	// Other people's usage changes the upstream percentage, never our local spend.
	if e := s.Observe("a", "", now.Add(24*time.Hour), 90, nil, nil, now.Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	v := current(t, s, now.Add(time.Minute))
	if v.Usage.Spent != 600 || v.Budget != 1000 {
		t.Fatalf("wrong local budget: %+v", v)
	}
	if e := s.Reserve(entry("r2", 500), time.Hour, 2, now.Add(time.Minute)); e == nil {
		t.Fatal("overspend admitted")
	}
	if e := s.Settle("r1", "receipt", 600, Tokens{Input: 600}, now); e != nil {
		t.Fatal(e)
	}
	if current(t, s, now.Add(time.Minute)).Usage.Spent != 600 {
		t.Fatal("duplicate charged twice")
	}
}
func TestConcurrentReservationsCannotExceedBudget(t *testing.T) {
	s, now := fixture(t)
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := entry(time.Duration(i).String(), 300)
			if s.Reserve(r, time.Hour, 32, now) == nil {
				accepted.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if accepted.Load() != 3 {
		t.Fatalf("accepted %d, want 3", accepted.Load())
	}
	if current(t, s, now).Usage.Held != 900 {
		t.Fatal("reservation ledger mismatch")
	}
}
func TestWeeklyResetRequiresFreshChangedWindow(t *testing.T) {
	s, now := fixture(t)
	reset := now.Add(24 * time.Hour)
	if e := s.Reserve(entry("r", 1000), time.Hour, 1, now); e != nil {
		t.Fatal(e)
	}
	if e := s.Settle("r", "r", 1000, Tokens{Input: 1000}, now); e != nil {
		t.Fatal(e)
	}
	// OAuth re-login/same reset and even a fresh full-quota reading do not clear local spend.
	if e := s.Observe("a", "", reset, 0, nil, nil, now.Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	if current(t, s, now.Add(time.Minute)).Usage.Spent != 1000 {
		t.Fatal("same-window full reading reset budget")
	}
	if current(t, s, reset.Add(time.Second)).Reason != "awaiting_weekly_reset" {
		t.Fatal("clock passage restored quota")
	}
	if e := s.Observe("a", "", reset.Add(7*24*time.Hour), 12, nil, nil, reset.Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	v := current(t, s, reset.Add(time.Minute))
	if v.Usage.Spent != 0 || v.Reason != "ready" {
		t.Fatalf("new week not restored: %+v", v)
	}
}
func TestRestartKeepsSpendAndUncertainReservations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	s, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	s.Observe("a", "A", now.Add(time.Hour), 3, nil, nil, now)
	s.ConfigureAccount("a", "", 10000, false, now)
	s.Reserve(entry("r", 200), time.Hour, 1, now)
	s.Close()
	s, e = Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if current(t, s, now).Reason != "usage_unconfirmed" {
		t.Fatal("crash reservation released")
	}
	if e = s.Settle("r", "late", 150, Tokens{Input: 150}, now); e != nil {
		t.Fatal(e)
	}
	v := current(t, s, now)
	if v.Usage.Spent != 150 || v.Usage.Held != 0 || v.Reason != "ready" {
		t.Fatalf("late settlement failed %+v", v)
	}
}
func TestLatePreviousWeekSettlementDoesNotConsumeNewWeek(t *testing.T) {
	s, now := fixture(t)
	s.Reserve(entry("old", 200), time.Hour, 1, now)
	after := now.Add(24*time.Hour + time.Minute)
	s.Observe("a", "", now.Add(8*24*time.Hour), 1, nil, nil, after)
	if e := s.Settle("old", "old-receipt", 180, Tokens{Input: 180}, after); e != nil {
		t.Fatal(e)
	}
	if current(t, s, after).Usage.Spent != 0 {
		t.Fatal("old receipt charged to new week")
	}
}
func TestOverrunFreezesAccountAndSettingsDoNotClearSpend(t *testing.T) {
	s, now := fixture(t)
	s.Reserve(entry("r", 100), time.Hour, 1, now)
	s.Settle("r", "receipt", 200, Tokens{Input: 200}, now)
	if current(t, s, now).Reason != "reservation_overrun" {
		t.Fatal("overrun did not freeze account")
	}
	s.ConfigureAccount("a", "Renamed", 20000, false, now)
	if current(t, s, now).Usage.Spent != 200 {
		t.Fatal("settings cleared spend")
	}
}
func TestUnconfiguredStaleAndFiveHourExhaustedAreBlocked(t *testing.T) {
	s, now := fixture(t)
	s.ConfigureAccount("a", "", 0, false, now)
	if s.Reserve(entry("r", 100), time.Hour, 1, now) == nil {
		t.Fatal("unconfigured account admitted")
	}
	s.ConfigureAccount("a", "", 10000, false, now)
	if s.Reserve(entry("r", 100), time.Minute, 1, now.Add(2*time.Minute)) == nil {
		t.Fatal("stale quota admitted")
	}
	full := 100.0
	s.Observe("a", "", now.Add(24*time.Hour), 2, &full, nil, now)
	if current(t, s, now).Reason != "provider_five_hour_exhausted" {
		t.Fatal("five-hour exhaustion ignored")
	}
}
