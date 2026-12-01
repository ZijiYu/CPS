// Package weekly stores observed percentage deltas. Units are millionths of a
// percentage point; they are never token counts or API-equivalent dollars.
package weekly

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

type Account struct {
	ID, Period string
	ResetAt    time.Time
}
type Period struct {
	Used                       int64  `json:"used_micropercent"`
	Requests                   int64  `json:"requests"`
	Pending                    string `json:"pending"`
	Input, Output, Read, Write int64
	// Local settlement (see SettleLocal). Provisional is the part of Used that
	// came from token estimates. It is replaced by the observed delta since
	// SpanBefore as soon as a snapshot read at or after SpanAfter arrives.
	Provisional int64     `json:"provisional_micropercent"`
	SpanOpen    bool      `json:"span_open"`
	SpanBefore  float64   `json:"span_before"`
	SpanAfter   time.Time `json:"span_after"`
	SpanWeight  int64     `json:"span_weight"`
	Local       int64     `json:"local_settlements"`
	// Weight is the token weight behind the observed part of Used. Their ratio
	// in this same period is the only token-to-percentage rate ever applied.
	Weight int64 `json:"observed_weight"`
}
type Attempt struct {
	ID, Account, Period, RequestID, SelectionID, AuthID, State string
	Before                                                     float64
	CreatedAt                                                  time.Time
	SettleAfter                                                time.Time
	Input, Output, Read, Write                                 int64
	Estimate                                                   int64 // provisional micropercent charged by SettleLocal
}

// MinWeight is the observed token weight a period needs before its own rate
// is trusted for a provisional charge. Provider utilization is reported in
// coarse steps, so a rate taken from a few small requests is mostly noise.
const MinWeight = 40 * 200_000

// weight folds a token receipt into one number using the public relative
// prices of the four token classes (input 1, output 5, cache write 1.25,
// cache read 0.1), scaled by 40 to stay in integers. It only apportions an
// observed percentage between requests; it is never an absolute capacity.
func weight(input, output, read, write int64) int64 {
	return 40*input + 200*output + 4*read + 50*write
}

// observe replaces every provisional charge of the open span, plus the attempt
// being closed with it, by the provider delta that covers them.
func (p *Period) observe(delta float64, attempt int64) {
	p.Used += int64(math.Ceil(math.Max(0, delta)*1e6-0.000001)) - p.Provisional
	p.Weight += p.SpanWeight + attempt
	p.Provisional, p.SpanOpen, p.SpanBefore, p.SpanAfter, p.SpanWeight = 0, false, 0, time.Time{}, 0
}

type Store struct{ db *bolt.DB }

var accountBucket = []byte("accounts")
var periodBucket = []byte("periods")
var attemptBucket = []byte("attempts")
var receiptBucket = []byte("receipts")

func key(id, period string) string { return id + "\x00" + period }
func get(tx *bolt.Tx, bucket []byte, id string, value any) error {
	raw := tx.Bucket(bucket).Get([]byte(id))
	if raw == nil {
		return os.ErrNotExist
	}
	return json.Unmarshal(raw, value)
}
func put(tx *bolt.Tx, bucket []byte, id string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return tx.Bucket(bucket).Put([]byte(id), raw)
}
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	s := &Store{db}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{accountBucket, periodBucket, attemptBucket, receiptBucket} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		var pending []Attempt
		if err := tx.Bucket(attemptBucket).ForEach(func(_, raw []byte) error {
			var a Attempt
			if err := json.Unmarshal(raw, &a); err != nil {
				return err
			}
			if a.State == "running" {
				pending = append(pending, a)
			}
			return nil
		}); err != nil {
			return err
		}
		for _, a := range pending {
			a.State = "interrupted"
			if err := put(tx, attemptBucket, a.ID, a); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() error { return s.db.Close() }

// Observe settles only completed local request windows. Idle changes are never
// charged, except inside a span that SettleLocal opened: there the whole delta
// since the span began replaces the provisional charges. A later official
// period is required to open a fresh local allowance.
func (s *Store) Observe(id string, reset time.Time, used float64, now time.Time) error {
	if id == "" || reset.IsZero() || !reset.After(now) || reset.After(now.Add(8*24*time.Hour)) || !valid(used) {
		return errors.New("invalid_quota_snapshot")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		var a Account
		err := get(tx, accountBucket, id, &a)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if a.Period == "" {
			a = Account{id, reset.UTC().Format(time.RFC3339Nano), reset}
		} else if reset.Sub(a.ResetAt) > time.Minute || a.ResetAt.Sub(reset) > time.Minute {
			if now.Before(a.ResetAt) || !reset.After(a.ResetAt.Add(24*time.Hour)) {
				return errors.New("weekly_reset_unconfirmed")
			}
			a = Account{id, reset.UTC().Format(time.RFC3339Nano), reset}
		}
		var p Period
		err = get(tx, periodBucket, key(id, a.Period), &p)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		var attempt Attempt
		if p.Pending != "" {
			if err := get(tx, attemptBucket, p.Pending, &attempt); err != nil {
				return err
			}
		}
		switch {
		case attempt.State == "awaiting_snapshot" && !now.Before(attempt.SettleAfter):
			if used+0.000001 < attempt.Before {
				return errors.New("provider_usage_decreased_unconfirmed")
			}
			before := attempt.Before
			if p.SpanOpen {
				before = math.Min(before, p.SpanBefore)
			}
			p.observe(used-before, weight(attempt.Input, attempt.Output, attempt.Read, attempt.Write))
			p.Requests++
			p.Pending = ""
			attempt.State = "settled"
			if err := put(tx, attemptBucket, attempt.ID, attempt); err != nil {
				return err
			}
		case p.Pending == "" && p.SpanOpen && !now.Before(p.SpanAfter) && used+0.000001 >= p.SpanBefore:
			// A lower read cannot be attributed; the provisional charge stands
			// until a later read confirms the span.
			p.observe(used-p.SpanBefore, 0)
		}
		if err := put(tx, accountBucket, id, a); err != nil {
			return err
		}
		return put(tx, periodBucket, key(id, a.Period), p)
	})
}
func valid(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100 }

// Read returns the current period of an account and whether it may serve.
// limit is the account's weekly share in the store's units.
func (s *Store) Read(id string, limit int64, now time.Time) (Period, string, error) {
	var p Period
	reason := "quota_unknown"
	err := s.db.View(func(tx *bolt.Tx) error {
		var a Account
		if err := get(tx, accountBucket, id, &a); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		if err := get(tx, periodBucket, key(id, a.Period), &p); err != nil {
			return err
		}
		switch {
		case !now.Before(a.ResetAt):
			reason = "awaiting_weekly_reset"
		case p.Used >= limit:
			reason = "local_budget_exhausted"
		case p.Pending != "":
			reason = "usage_unconfirmed"
		default:
			reason = "ready"
		}
		return nil
	})
	return p, reason, err
}

// Begin opens the single request window of an account, unless it has already
// used limit this period.
func (s *Store) Begin(a Attempt, limit int64, now time.Time) error {
	if a.ID == "" || a.RequestID == "" || a.SelectionID == "" || a.AuthID == "" || !valid(a.Before) {
		return errors.New("request_attribution_missing")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		var account Account
		if err := get(tx, accountBucket, a.Account, &account); err != nil {
			return errors.New("quota_unknown")
		}
		var p Period
		if err := get(tx, periodBucket, key(a.Account, account.Period), &p); err != nil {
			return err
		}
		if !now.Before(account.ResetAt) {
			return errors.New("awaiting_weekly_reset")
		}
		if p.Used >= limit {
			return errors.New("local_budget_exhausted")
		}
		if p.Pending != "" {
			return errors.New("account_busy")
		}
		if tx.Bucket(attemptBucket).Get([]byte(a.ID)) != nil {
			return errors.New("duplicate_selection")
		}
		a.Period = account.Period
		a.State = "running"
		a.CreatedAt = now
		p.Pending = a.ID
		if err := put(tx, attemptBucket, a.ID, a); err != nil {
			return err
		}
		return put(tx, periodBucket, key(a.Account, account.Period), p)
	})
}
func (s *Store) Complete(request string) ([]string, error) {
	return s.CompleteAfter(request, 0, time.Time{})
}

func (s *Store) CompleteAfter(request string, delay time.Duration, now time.Time) ([]string, error) {
	accounts := []string{}
	err := s.db.Update(func(tx *bolt.Tx) error {
		var completed []Attempt
		if err := tx.Bucket(attemptBucket).ForEach(func(_, raw []byte) error {
			var a Attempt
			if err := json.Unmarshal(raw, &a); err != nil {
				return err
			}
			if a.RequestID == request && a.State == "running" {
				completed = append(completed, a)
			}
			return nil
		}); err != nil {
			return err
		}
		for _, a := range completed {
			a.State = "awaiting_snapshot"
			a.SettleAfter = now.Add(delay)
			if err := put(tx, attemptBucket, a.ID, a); err != nil {
				return err
			}
			accounts = append(accounts, a.Account)
		}
		return nil
	})
	return accounts, err
}

// SettleLocal closes a completed attempt whose provider snapshot has not
// arrived grace after it was due, so one unanswered quota read cannot hold the
// account. The charge is provisional: the attempt's token weight at the rate
// this period has observed so far (nothing until MinWeight is observed), and
// the next snapshot replaces it with the provider delta since the span began.
// It reports whether an attempt was closed.
func (s *Store) SettleLocal(id string, grace time.Duration, now time.Time) (bool, error) {
	closed := false
	err := s.db.Update(func(tx *bolt.Tx) error {
		var a Account
		if err := get(tx, accountBucket, id, &a); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		var p Period
		if err := get(tx, periodBucket, key(id, a.Period), &p); errors.Is(err, os.ErrNotExist) || p.Pending == "" {
			return nil
		} else if err != nil {
			return err
		}
		var attempt Attempt
		if err := get(tx, attemptBucket, p.Pending, &attempt); err != nil {
			return err
		}
		if attempt.State != "awaiting_snapshot" || now.Before(attempt.SettleAfter.Add(grace)) {
			return nil
		}
		w := weight(attempt.Input, attempt.Output, attempt.Read, attempt.Write)
		if observed := p.Used - p.Provisional; observed > 0 && p.Weight >= MinWeight {
			attempt.Estimate = int64(math.Ceil(float64(w) * float64(observed) / float64(p.Weight)))
		}
		if !p.SpanOpen || attempt.Before < p.SpanBefore {
			p.SpanBefore = attempt.Before
		}
		if attempt.SettleAfter.After(p.SpanAfter) {
			p.SpanAfter = attempt.SettleAfter
		}
		p.SpanOpen = true
		p.SpanWeight += w
		p.Provisional += attempt.Estimate
		p.Used += attempt.Estimate
		p.Requests++
		p.Local++
		p.Pending = ""
		attempt.State = "settled_local"
		if err := put(tx, attemptBucket, attempt.ID, attempt); err != nil {
			return err
		}
		closed = true
		return put(tx, periodBucket, key(id, a.Period), p)
	})
	return closed, err
}
func (s *Store) Tokens(selection, auth, receipt string, input, output, read, write int64) error {
	if selection == "" || auth == "" || receipt == "" || input < 0 || output < 0 || read < 0 || write < 0 {
		return errors.New("invalid_usage")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		if tx.Bucket(receiptBucket).Get([]byte(receipt)) != nil {
			return nil
		}
		var matches []Attempt
		if err := tx.Bucket(attemptBucket).ForEach(func(_, raw []byte) error {
			var a Attempt
			if err := json.Unmarshal(raw, &a); err != nil {
				return err
			}
			if a.SelectionID == selection && a.AuthID == auth {
				matches = append(matches, a)
			}
			return nil
		}); err != nil {
			return err
		}
		if len(matches) != 1 {
			return nil
		}
		a := matches[0]
		var p Period
		if err := get(tx, periodBucket, key(a.Account, a.Period), &p); err != nil {
			return err
		}
		p.Input += input
		p.Output += output
		p.Read += read
		p.Write += write
		a.Input += input
		a.Output += output
		a.Read += read
		a.Write += write
		if err := put(tx, attemptBucket, a.ID, a); err != nil {
			return err
		}
		// A receipt that arrives after its attempt was closed still belongs to
		// the same evidence: observed, or waiting in the open span.
		switch w := weight(input, output, read, write); {
		case a.State == "settled_local" && p.SpanOpen:
			p.SpanWeight += w
		case a.State == "settled" || a.State == "settled_local":
			p.Weight += w
		}
		if err := put(tx, periodBucket, key(a.Account, a.Period), p); err != nil {
			return err
		}
		return tx.Bucket(receiptBucket).Put([]byte(receipt), []byte{1})
	})
}
