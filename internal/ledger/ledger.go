// Package ledger owns the durable, proxy-local weekly budget. No provider
// utilization delta is ever charged to this ledger.
package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

// Shares are millionths of a percentage point, like the weekly store. An
// account uses its own share if one was set and the stored default otherwise.
const (
	DefaultShare int64 = 10_000_000  // ten percentage points until changed
	MinShare     int64 = 100_000     // 0.1
	MaxShare     int64 = 100_000_000 // the whole weekly quota
)

type Account struct {
	ID            string     `json:"id"`
	Label         string     `json:"label"`
	Capacity      int64      `json:"capacity_microusd"`
	Paused        bool       `json:"paused"`
	Share         int64      `json:"share_micropercent,omitempty"` // 0 follows the default
	Period        string     `json:"period"`
	ResetAt       time.Time  `json:"reset_at"`
	ObservedAt    time.Time  `json:"observed_at"`
	ProviderUsed  float64    `json:"provider_used_percent"`
	FiveHourUsed  *float64   `json:"five_hour_used_percent,omitempty"`
	FiveHourReset *time.Time `json:"five_hour_reset_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
}

type Period struct {
	AccountID  string `json:"account_id"`
	ID         string `json:"id"`
	Spent      int64  `json:"spent_microusd"`
	Held       int64  `json:"reserved_microusd"`
	Requests   int64  `json:"requests"`
	Input      int64  `json:"input_tokens"`
	Output     int64  `json:"output_tokens"`
	CacheRead  int64  `json:"cache_read_tokens"`
	CacheWrite int64  `json:"cache_write_tokens"`
	Uncertain  bool   `json:"uncertain"`
	Overrun    bool   `json:"reservation_overrun"`
	corrupt    bool
}

type Reservation struct {
	ID          string    `json:"id"`
	RequestID   string    `json:"request_id"`
	SelectionID string    `json:"selection_id"`
	AccountID   string    `json:"account_id"`
	AuthID      string    `json:"auth_id"`
	Period      string    `json:"period"`
	Model       string    `json:"model"`
	Amount      int64     `json:"amount_microusd"`
	Rates       [4]int64  `json:"rates_per_million_microusd"`
	CreatedAt   time.Time `json:"created_at"`
	Uncertain   bool      `json:"uncertain"`
}

type Tokens struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
	Read   int64 `json:"cache_read"`
	Write  int64 `json:"cache_write"`
}

type Event struct {
	At        time.Time `json:"at"`
	AccountID string    `json:"account_id,omitempty"`
	Kind      string    `json:"kind"`
	Message   string    `json:"message"`
}

type View struct {
	Account
	Usage             Period   `json:"usage"`
	Budget            int64    `json:"budget_microusd"`
	Reason            string   `json:"reason"`
	LocalUsedPercent  *float64 `json:"local_used_percent"`
	LocalLimitPercent float64  `json:"local_limit_percent"` // the share in force for this account
	SharePercent      *float64 `json:"share_percent"`       // this account's own share; null follows the default
	Limit             int64    `json:"-"`                   // LocalLimitPercent in exact units
	// Part of LocalUsedPercent that is a token estimate awaiting a snapshot.
	LocalProvisionalPercent float64 `json:"local_provisional_percent"`
	// Routing, filled in by the plugin: position in the order accounts are
	// used, whether this is the account in use, whether a request is running
	// on it, whether it was chosen by hand, and when it was last picked.
	Order      int        `json:"order"`
	Active     bool       `json:"active"`
	InFlight   bool       `json:"in_flight"`
	Pinned     bool       `json:"pinned"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

type Store struct{ db *bolt.DB }

var accounts = []byte("accounts")
var periods = []byte("periods")
var reservations = []byte("reservations")
var receipts = []byte("receipts")
var events = []byte("events")
var settings = []byte("settings")

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	s := &Store{db: db}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{accounts, periods, reservations, receipts, events, settings} {
			if _, e := tx.CreateBucketIfNotExists(b); e != nil {
				return e
			}
		}
		// Unknown in-flight calls after restart must never silently regain budget.
		pending, e := pendingInTx(tx)
		if e != nil {
			return e
		}
		for _, r := range pending {
			r.Uncertain = true
			p := getPeriod(tx, r.AccountID, r.Period)
			if p.corrupt {
				return errors.New("ledger_corrupt")
			}
			p.Uncertain = true
			if e := put(tx, periods, periodKey(r.AccountID, r.Period), p); e != nil {
				return e
			}
			if e := put(tx, reservations, r.ID, r); e != nil {
				return e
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
func (s *Store) Close() error            { return s.db.Close() }
func periodKey(id, period string) string { return id + "\x00" + period }
func put(tx *bolt.Tx, b []byte, k string, v any) error {
	raw, e := json.Marshal(v)
	if e != nil {
		return e
	}
	return tx.Bucket(b).Put([]byte(k), raw)
}
func getAccount(tx *bolt.Tx, id string) (Account, error) {
	var a Account
	raw := tx.Bucket(accounts).Get([]byte(id))
	if raw == nil {
		return a, errors.New("account_not_found")
	}
	err := json.Unmarshal(raw, &a)
	return a, err
}
func getPeriod(tx *bolt.Tx, id, period string) Period {
	p := Period{AccountID: id, ID: period}
	if raw := tx.Bucket(periods).Get([]byte(periodKey(id, period))); raw != nil {
		if json.Unmarshal(raw, &p) != nil {
			p.corrupt = true
		}
	}
	return p
}
func appendEvent(tx *bolt.Tx, e Event) error {
	b := tx.Bucket(events)
	n, err := b.NextSequence()
	if err != nil {
		return err
	}
	if err = put(tx, events, fmt.Sprintf("%020d", n), e); err != nil {
		return err
	}
	if n > 500 {
		return b.Delete([]byte(fmt.Sprintf("%020d", n-500)))
	}
	return nil
}

// Budget is the given share of a manually calibrated capacity, rounded down.
func Budget(a Account, share int64) int64 {
	return a.Capacity/MaxShare*share + a.Capacity%MaxShare*share/MaxShare
}
func defaultShare(tx *bolt.Tx) int64 {
	var share int64
	if raw := tx.Bucket(settings).Get([]byte("share")); raw == nil || json.Unmarshal(raw, &share) != nil || share < MinShare || share > MaxShare {
		return DefaultShare
	}
	return share
}
func shareOf(tx *bolt.Tx, a Account) int64 {
	if a.Share >= MinShare && a.Share <= MaxShare {
		return a.Share
	}
	return defaultShare(tx)
}

// DefaultShare returns the share used by accounts that have none of their own.
func (s *Store) DefaultShare() (int64, error) {
	var share int64
	err := s.db.View(func(tx *bolt.Tx) error {
		share = defaultShare(tx)
		return nil
	})
	return share, err
}

// SetDefaultShare changes the share of every account that follows the default.
// Usage already recorded this week is kept and counts against the new share.
func (s *Store) SetDefaultShare(share int64, now time.Time) error {
	if share < MinShare || share > MaxShare {
		return errors.New("share_out_of_range")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		if defaultShare(tx) == share {
			return nil
		}
		if e := put(tx, settings, "share", share); e != nil {
			return e
		}
		return appendEvent(tx, Event{now, "", "share", "Default weekly share updated; usage was preserved."})
	})
}

// Pinned returns the account chosen by hand, or "" when routing is automatic.
func (s *Store) Pinned() (string, error) {
	var id string
	err := s.db.View(func(tx *bolt.Tx) error {
		if raw := tx.Bucket(settings).Get([]byte("pinned")); raw != nil {
			_ = json.Unmarshal(raw, &id)
		}
		return nil
	})
	return id, err
}

// SetPinned makes one known account the preferred one; "" restores the
// automatic order.
func (s *Store) SetPinned(id string, now time.Time) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		var current string
		if raw := tx.Bucket(settings).Get([]byte("pinned")); raw != nil {
			_ = json.Unmarshal(raw, &current)
		}
		if current == id {
			return nil
		}
		message := "Routing returned to the automatic order."
		if id != "" {
			if _, e := getAccount(tx, id); e != nil {
				return e
			}
			message = "Account chosen by hand for new requests."
		}
		if e := put(tx, settings, "pinned", id); e != nil {
			return e
		}
		return appendEvent(tx, Event{now, id, "pin", message})
	})
}

// Share returns the share in force for one account.
func (s *Store) Share(id string) (int64, error) {
	var share int64
	err := s.db.View(func(tx *bolt.Tx) error {
		a, e := getAccount(tx, id)
		if e != nil {
			return e
		}
		share = shareOf(tx, a)
		return nil
	})
	return share, err
}

// SetShare gives one account its own share; 0 makes it follow the default.
func (s *Store) SetShare(id string, share int64, now time.Time) error {
	if share != 0 && (share < MinShare || share > MaxShare) {
		return errors.New("share_out_of_range")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		a, e := getAccount(tx, id)
		if e != nil || a.Share == share {
			return e
		}
		a.Share = share
		if e = put(tx, accounts, id, a); e != nil {
			return e
		}
		return appendEvent(tx, Event{now, id, "share", "Account weekly share updated; usage was preserved."})
	})
}

func (s *Store) Discover(id, label string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if _, e := getAccount(tx, id); e == nil {
			return nil
		}
		return put(tx, accounts, id, Account{ID: id, Label: label})
	})
}

func (s *Store) Observe(id, label string, reset time.Time, used float64, five *float64, fiveReset *time.Time, now time.Time) error {
	if id == "" || reset.IsZero() || reset.Before(now.Add(-time.Minute)) || reset.After(now.Add(8*24*time.Hour)) || math.IsNaN(used) || math.IsInf(used, 0) || used < 0 || used > 100 {
		return errors.New("invalid_quota_snapshot")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		a, err := getAccount(tx, id)
		if err != nil {
			a = Account{ID: id, Label: label}
		}
		if a.Period == "" {
			a.Period = reset.UTC().Format(time.RFC3339Nano)
			a.ResetAt = reset
		}
		if !reset.Equal(a.ResetAt) {
			// Only a fresh post-deadline observation of a materially later weekly
			// window may create a new budget. OAuth refresh and clock passage do not.
			if !now.Before(a.ResetAt) && reset.After(a.ResetAt.Add(24*time.Hour)) && reset.After(now) {
				a.Period = reset.UTC().Format(time.RFC3339Nano)
				a.ResetAt = reset
				if err := appendEvent(tx, Event{now, id, "weekly_reset", "Confirmed new provider weekly window; opened a new local ledger."}); err != nil {
					return err
				}
			} else if reset.Sub(a.ResetAt) > time.Minute || a.ResetAt.Sub(reset) > time.Minute {
				a.LastError = "weekly_reset_unconfirmed"
				a.ObservedAt = now
				return put(tx, accounts, id, a)
			}
		}
		a.ObservedAt = now
		a.ProviderUsed = used
		a.FiveHourUsed = five
		a.FiveHourReset = fiveReset
		a.LastError = ""
		return put(tx, accounts, id, a)
	})
}

// Account returns the stored summary and last provider evidence of one account.
func (s *Store) Account(id string) (Account, error) {
	var a Account
	err := s.db.View(func(tx *bolt.Tx) error {
		var e error
		a, e = getAccount(tx, id)
		return e
	})
	return a, err
}

func (s *Store) MarkError(id, code string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		a, e := getAccount(tx, id)
		if e != nil {
			return e
		}
		a.LastError = code
		return put(tx, accounts, id, a)
	})
}
func (s *Store) ConfigureAccount(id, label string, capacity int64, paused bool, now time.Time) error {
	if capacity < 0 || capacity > 1_000_000_000_000 {
		return errors.New("capacity_out_of_range")
	}
	if utf8.RuneCountInString(label) > 80 {
		return errors.New("label_too_long")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		a, e := getAccount(tx, id)
		if e != nil {
			return e
		}
		a.Capacity = capacity
		a.Paused = paused
		if label != "" {
			a.Label = label
		}
		if e = put(tx, accounts, id, a); e != nil {
			return e
		}
		return appendEvent(tx, Event{now, id, "settings", "Account budget or pause setting updated; usage was preserved."})
	})
}

func reason(a Account, p Period, share, reserve int64, maxAge time.Duration, now time.Time) string {
	budget := Budget(a, share)
	switch {
	case p.corrupt:
		return "ledger_corrupt"
	case a.Paused:
		return "paused"
	case a.Capacity <= 0:
		return "budget_not_configured"
	case a.LastError != "":
		return a.LastError
	case a.Period == "" || a.ResetAt.IsZero():
		return "quota_unknown"
	case !now.Before(a.ResetAt):
		return "awaiting_weekly_reset"
	case now.Before(a.ObservedAt.Add(-time.Minute)) || now.Sub(a.ObservedAt) > maxAge:
		return "quota_stale"
	case a.ProviderUsed >= 100:
		return "provider_weekly_exhausted"
	case a.FiveHourUsed != nil && *a.FiveHourUsed >= 100:
		return "provider_five_hour_exhausted"
	case p.Uncertain:
		return "usage_unconfirmed"
	case p.Overrun:
		return "reservation_overrun"
	case p.Spent >= budget:
		return "local_budget_exhausted"
	case reserve <= 0 || p.Spent+p.Held > budget-reserve:
		return "insufficient_reservation_budget"
	default:
		return "ready"
	}
}

func (s *Store) Views(reserve int64, maxAge time.Duration, now time.Time) ([]View, error) {
	out := []View{}
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(accounts).ForEach(func(_, raw []byte) error {
			var a Account
			if e := json.Unmarshal(raw, &a); e != nil {
				return e
			}
			p := getPeriod(tx, a.ID, a.Period)
			share := shareOf(tx, a)
			v := View{Account: a, Usage: p, Budget: Budget(a, share), Reason: reason(a, p, share, reserve, maxAge, now), LocalLimitPercent: float64(share) / 1e6, Limit: share}
			if a.Share == share {
				own := float64(a.Share) / 1e6
				v.SharePercent = &own
			}
			out = append(out, v)
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, err
}

func (s *Store) Reserve(r Reservation, maxAge time.Duration, maxInflight int, now time.Time) error {
	if r.ID == "" || r.RequestID == "" || r.SelectionID == "" || r.Amount <= 0 {
		return errors.New("invalid_reservation")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		if tx.Bucket(reservations).Get([]byte(r.ID)) != nil {
			return errors.New("duplicate_selection")
		}
		a, e := getAccount(tx, r.AccountID)
		if e != nil {
			return e
		}
		p := getPeriod(tx, a.ID, a.Period)
		if why := reason(a, p, shareOf(tx, a), r.Amount, maxAge, now); why != "ready" {
			return errors.New(why)
		}
		active := 0
		if e := tx.Bucket(reservations).ForEach(func(_, v []byte) error {
			var q Reservation
			if e := json.Unmarshal(v, &q); e != nil {
				return e
			}
			if q.AccountID == a.ID && q.Period == a.Period {
				active++
			}
			return nil
		}); e != nil {
			return e
		}
		if active >= maxInflight {
			return errors.New("account_busy")
		}
		r.Period = a.Period
		r.CreatedAt = now
		p.Held += r.Amount
		if e = put(tx, periods, periodKey(a.ID, a.Period), p); e != nil {
			return e
		}
		return put(tx, reservations, r.ID, r)
	})
}

// Settle is idempotent per execution receipt. A failed request without usage
// keeps its reservation and freezes that period until evidence or a new week.
func (s *Store) Settle(reservationID, receiptID string, cost int64, t Tokens, now time.Time) error {
	if receiptID == "" || cost < 0 || t.Input < 0 || t.Output < 0 || t.Read < 0 || t.Write < 0 {
		return errors.New("invalid_usage")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		if tx.Bucket(receipts).Get([]byte(receiptID)) != nil {
			return nil
		}
		raw := tx.Bucket(reservations).Get([]byte(reservationID))
		if raw == nil {
			return errors.New("reservation_not_found")
		}
		var r Reservation
		if e := json.Unmarshal(raw, &r); e != nil {
			return e
		}
		p := getPeriod(tx, r.AccountID, r.Period)
		if p.corrupt {
			return errors.New("ledger_corrupt")
		}
		if cost == 0 && t.Input+t.Output+t.Read+t.Write == 0 {
			r.Uncertain = true
			p.Uncertain = true
			if e := put(tx, reservations, r.ID, r); e != nil {
				return e
			}
			return put(tx, periods, periodKey(r.AccountID, r.Period), p)
		}
		p.Held -= r.Amount
		p.Spent += cost
		p.Requests++
		p.Input += t.Input
		p.Output += t.Output
		p.CacheRead += t.Read
		p.CacheWrite += t.Write
		if cost > r.Amount {
			p.Overrun = true
			if e := appendEvent(tx, Event{now, r.AccountID, "reservation_overrun", "Actual equivalent cost exceeded the request reservation; account paused for this period."}); e != nil {
				return e
			}
		}
		if e := tx.Bucket(reservations).Delete([]byte(r.ID)); e != nil {
			return e
		}
		// Recompute uncertainty after late usage resolves an interrupted request.
		p.Uncertain = false
		if e := tx.Bucket(reservations).ForEach(func(_, v []byte) error {
			var q Reservation
			if e := json.Unmarshal(v, &q); e != nil {
				return e
			}
			if q.AccountID == r.AccountID && q.Period == r.Period && q.Uncertain {
				p.Uncertain = true
			}
			return nil
		}); e != nil {
			return e
		}
		if e := put(tx, periods, periodKey(r.AccountID, r.Period), p); e != nil {
			return e
		}
		return put(tx, receipts, receiptID, map[string]any{"at": now, "account_id": r.AccountID, "period": r.Period, "cost_microusd": cost, "model": r.Model})
	})
}

func (s *Store) Pending(requestID string) ([]Reservation, error) {
	out := []Reservation{}
	e := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(reservations).ForEach(func(_, v []byte) error {
			var r Reservation
			if e := json.Unmarshal(v, &r); e != nil {
				return e
			}
			if requestID == "" || r.RequestID == requestID {
				out = append(out, r)
			}
			return nil
		})
	})
	return out, e
}
func (s *Store) Freeze(requestID string, now time.Time) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		pending, e := pendingInTx(tx)
		if e != nil {
			return e
		}
		for _, r := range pending {
			if r.RequestID != requestID || r.Uncertain {
				continue
			}
			r.Uncertain = true
			p := getPeriod(tx, r.AccountID, r.Period)
			if p.corrupt {
				return errors.New("ledger_corrupt")
			}
			p.Uncertain = true
			if e := put(tx, periods, periodKey(r.AccountID, r.Period), p); e != nil {
				return e
			}
			if e := appendEvent(tx, Event{now, r.AccountID, "usage_unconfirmed", "Request ended without a settled usage receipt; reservation retained."}); e != nil {
				return e
			}
			if e := put(tx, reservations, r.ID, r); e != nil {
				return e
			}
		}
		return nil
	})
}

func pendingInTx(tx *bolt.Tx) ([]Reservation, error) {
	out := []Reservation{}
	err := tx.Bucket(reservations).ForEach(func(_, raw []byte) error {
		var r Reservation
		if e := json.Unmarshal(raw, &r); e != nil {
			return e
		}
		out = append(out, r)
		return nil
	})
	return out, err
}
func (s *Store) Events() ([]Event, error) {
	out := []Event{}
	e := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(events).Cursor()
		for _, v := c.Last(); v != nil; _, v = c.Prev() {
			var event Event
			if e := json.Unmarshal(v, &event); e != nil {
				return e
			}
			out = append(out, event)
		}
		return nil
	})
	return out, e
}
