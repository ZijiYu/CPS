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

const Limit int64 = 10_000_000 // ten percentage points of the full weekly quota

type Account struct {
	ID, Period string
	ResetAt    time.Time
}
type Period struct {
	Used                       int64  `json:"used_micropercent"`
	Requests                   int64  `json:"requests"`
	Pending                    string `json:"pending"`
	Input, Output, Read, Write int64
}
type Attempt struct {
	ID, Account, Period, RequestID, SelectionID, AuthID, State string
	Before                                                     float64
	CreatedAt                                                  time.Time
	SettleAfter                                                time.Time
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
// charged. A later official period is required to open a fresh local allowance.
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
		if p.Pending != "" {
			var attempt Attempt
			if err := get(tx, attemptBucket, p.Pending, &attempt); err != nil {
				return err
			}
			if attempt.State == "awaiting_snapshot" && !now.Before(attempt.SettleAfter) {
				if used+0.000001 < attempt.Before {
					return errors.New("provider_usage_decreased_unconfirmed")
				}
				delta := math.Max(0, used-attempt.Before)
				p.Used += int64(math.Ceil(delta*1e6 - 0.000001))
				p.Requests++
				p.Pending = ""
				attempt.State = "settled"
				if err := put(tx, attemptBucket, attempt.ID, attempt); err != nil {
					return err
				}
			}
		}
		if err := put(tx, accountBucket, id, a); err != nil {
			return err
		}
		return put(tx, periodBucket, key(id, a.Period), p)
	})
}
func valid(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100 }
func (s *Store) Read(id string, now time.Time) (Period, string, error) {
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
		case p.Used >= Limit:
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
func (s *Store) Begin(a Attempt, now time.Time) error {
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
		if p.Used >= Limit {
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
		if err := put(tx, periodBucket, key(a.Account, a.Period), p); err != nil {
			return err
		}
		return tx.Bucket(receiptBucket).Put([]byte(receipt), []byte{1})
	})
}
