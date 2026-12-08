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

func TestShareHasAStoredDefaultAndPerAccountOverride(t *testing.T) {
	s, now := fixture(t)
	if e := s.Observe("b", "Account B", now.Add(24*time.Hour), 50, nil, nil, now); e != nil {
		t.Fatal(e)
	}
	s.ConfigureAccount("b", "", 10000, false, now)
	view := func(id string) View {
		t.Helper()
		views, e := s.Views(100, time.Hour, now)
		if e != nil {
			t.Fatal(e)
		}
		for _, v := range views {
			if v.ID == id {
				return v
			}
		}
		t.Fatal("no view for", id)
		return View{}
	}
	// Nothing set: ten percentage points, as before the setting existed.
	if share, _ := s.DefaultShare(); share != DefaultShare || view("a").Budget != 1000 || view("a").LocalLimitPercent != 10 || view("a").SharePercent != nil {
		t.Fatalf("wrong initial share: %d %+v", share, view("a"))
	}
	// The default moves every account that has no share of its own.
	if e := s.SetDefaultShare(20_000_000, now); e != nil {
		t.Fatal(e)
	}
	if e := s.SetShare("b", 2_500_000, now); e != nil {
		t.Fatal(e)
	}
	a, b := view("a"), view("b")
	if a.Budget != 2000 || a.Limit != 20_000_000 || a.SharePercent != nil {
		t.Fatalf("default not applied: %+v", a)
	}
	if b.Budget != 250 || b.LocalLimitPercent != 2.5 || b.SharePercent == nil || *b.SharePercent != 2.5 {
		t.Fatalf("override not applied: %+v", b)
	}
	if share, _ := s.Share("b"); share != 2_500_000 {
		t.Fatal("wrong share in force", share)
	}
	// The budget in force is what admits a reservation: 250 for b.
	r := entry("r", 200)
	r.AccountID = "b"
	if e := s.Reserve(r, time.Hour, 2, now); e != nil {
		t.Fatal(e)
	}
	r = entry("r2", 100)
	r.AccountID = "b"
	if s.Reserve(r, time.Hour, 2, now) == nil {
		t.Fatal("reservation beyond the account's own share admitted")
	}
	// 0 returns an account to the default; renaming or pausing keeps its share.
	s.SetShare("a", 5_000_000, now)
	s.ConfigureAccount("a", "Renamed", 10000, false, now)
	if view("a").Limit != 5_000_000 {
		t.Fatal("account settings dropped the share")
	}
	s.SetShare("a", 0, now)
	if view("a").Limit != 20_000_000 || view("a").SharePercent != nil {
		t.Fatal("account did not return to the default")
	}
	for _, bad := range []int64{-1, 1, MinShare - 1, MaxShare + 1} {
		if s.SetShare("a", bad, now) == nil || (bad != 0 && s.SetDefaultShare(bad, now) == nil) {
			t.Fatal("accepted share", bad)
		}
	}
	if s.SetDefaultShare(0, now) == nil || s.SetShare("missing", MinShare, now) == nil {
		t.Fatal("accepted an empty default or an unknown account")
	}
	// The setting survives a restart.
	path := s.db.Path()
	s.Close()
	s2, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s2.Close()
	if share, _ := s2.DefaultShare(); share != 20_000_000 {
		t.Fatal("default share not persisted", share)
	}
	if share, _ := s2.Share("b"); share != 2_500_000 {
		t.Fatal("account share not persisted", share)
	}
}

func TestPinnedAccountIsStoredAndValidated(t *testing.T) {
	s, now := fixture(t)
	if id, _ := s.Pinned(); id != "" {
		t.Fatal("pinned before anything was chosen", id)
	}
	if e := s.SetPinned("missing", now); e == nil || e.Error() != "account_not_found" {
		t.Fatal("unknown account accepted", e)
	}
	if e := s.SetPinned("a", now); e != nil {
		t.Fatal(e)
	}
	events, _ := s.Events()
	if id, _ := s.Pinned(); id != "a" || len(events) == 0 || events[0].Kind != "pin" {
		t.Fatal("pin not stored or not recorded", id, events)
	}
	path := s.db.Path()
	s.Close()
	s2, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s2.Close()
	if id, _ := s2.Pinned(); id != "a" {
		t.Fatal("pin not persisted", id)
	}
	if e := s2.SetPinned("", now); e != nil {
		t.Fatal(e)
	}
	if id, _ := s2.Pinned(); id != "" {
		t.Fatal("pin not cleared", id)
	}
}
