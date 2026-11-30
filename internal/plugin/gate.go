package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// quotaBurst is how many provider reads one account may make inside one
// quota_min_interval: the before and after sample of a single request window.
// Every other request in that interval reuses the snapshot.
const quotaBurst = 2

// quotaGate is the per-account throttle and cache in front of the provider's
// quota endpoint. Its mutex also makes concurrent callers share one read.
type quotaGate struct {
	mu       sync.Mutex
	doc      quotaDoc
	at       time.Time             // when doc was read and accepted; zero if never
	live     bool                  // doc was read by this process, not restored from the ledger
	reads    [quotaBurst]time.Time // latest upstream attempts, oldest first
	until    time.Time             // failure backoff: no upstream attempt before this
	failures int                   // consecutive transient failures
	code     string                // error code of the last failed attempt
}

// opensAt is opens for callers that do not hold the gate.
func (g *quotaGate) opensAt(every time.Duration) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.opens(every)
}

// opens is the earliest time the gate lets another read through.
func (g *quotaGate) opens(every time.Duration) time.Time {
	at := g.reads[0].Add(every)
	if g.until.After(at) {
		at = g.until
	}
	return at
}

// transientQuota reports whether a code only means the provider could not be
// asked right now, as opposed to evidence that the account must stop.
func transientQuota(code string) bool {
	switch code {
	case "quota_endpoint_rate_limited", "quota_network_error", "quota_endpoint_unavailable", "quota_read_failed", "quota_query_deferred":
		return true
	}
	return false
}

// standIn reports whether a snapshot the provider would not refresh may still
// admit requests: it must be inside max_quota_age and leave
// fallback_headroom_percent on both windows, so growth since the read cannot
// plausibly have exhausted either.
func (c Config) standIn(doc quotaDoc, at, now time.Time) bool {
	if at.IsZero() || now.Sub(at) > c.MaxAge || doc.Weekly.Used == nil || doc.Weekly.Reset == nil || !now.Before(*doc.Weekly.Reset) {
		return false
	}
	limit := 100 - c.FallbackHeadroom
	return *doc.Weekly.Used <= limit && (doc.Five.Used == nil || *doc.Five.Used <= limit)
}

func (r *Runtime) gate(key string) *quotaGate {
	r.gateMu.Lock()
	defer r.gateMu.Unlock()
	g := r.gates[key]
	if g == nil {
		g = &quotaGate{}
		// Evidence stored before a restart may stand in for a failed read
		// until it ages out, but is never taken as a current snapshot.
		if a, err := r.store.Account(key); err == nil && a.Period != "" && !a.ObservedAt.IsZero() && (a.LastError == "" || transientQuota(a.LastError)) {
			used, reset := a.ProviderUsed, a.ResetAt
			g.doc = quotaDoc{Weekly: window{&used, &reset}, Five: window{a.FiveHourUsed, a.FiveHourReset}}
			g.at = a.ObservedAt
		}
		r.gates[key] = g
	}
	return g
}

// quota returns the newest provider snapshot of an account and when it was
// read. A nil error means the snapshot is current: read just now, or younger
// than quota_min_interval and not older than notBefore. Any error means the
// provider was not asked or gave no usable answer; the previous snapshot is
// still returned so the caller can decide whether it may stand in. Failures
// are recorded on the account here, so callers do not mark them again.
func (r *Runtime) quota(ctx context.Context, c credential, notBefore time.Time) (quotaDoc, time.Time, error) {
	g := r.gate(c.Key)
	g.mu.Lock()
	defer g.mu.Unlock()
	fail := func(code string) (quotaDoc, time.Time, error) {
		_ = r.store.MarkError(c.Key, code)
		return g.doc, g.at, errors.New(code)
	}
	if c.Entry.Disabled || c.Entry.Unavailable {
		return fail("account_unavailable")
	}
	cfg := r.config()
	now := time.Now()
	if g.live && !g.at.Before(notBefore) && now.Sub(g.at) < cfg.QuotaEvery {
		return g.doc, g.at, nil
	}
	if now.Before(g.opens(cfg.QuotaEvery)) {
		code := g.code
		if code == "" {
			code = "quota_query_deferred"
		}
		return g.doc, g.at, errors.New(code)
	}
	// Reading the credential is local and does not spend the gate.
	raw, err := r.host("host.auth.get", map[string]string{"auth_index": c.Entry.AuthIndex})
	var auth struct {
		JSON map[string]any `json:"json"`
	}
	if err != nil || json.Unmarshal(raw, &auth) != nil {
		return fail("credential_unavailable")
	}
	token, _ := auth.JSON["access_token"].(string)
	if token == "" {
		return fail("oauth_token_missing")
	}
	proxy, _ := auth.JSON["proxy_url"].(string)
	g.reads[0], g.reads[1] = g.reads[1], now
	doc, err := r.quotaReader(ctx, token, proxy)
	token = ""
	if err != nil {
		g.code = err.Error()
		if transientQuota(g.code) {
			// quota_min_interval, doubled per consecutive failure up to
			// poll_interval; a longer provider hint wins, within an hour.
			g.failures++
			wait := cfg.QuotaEvery
			for i := 1; i < g.failures && wait < cfg.PollEvery; i++ {
				wait *= 2
			}
			wait = min(wait, cfg.PollEvery)
			var hint *quotaError
			if errors.As(err, &hint) && hint.wait > wait {
				wait = min(hint.wait, time.Hour)
			}
			g.until = now.Add(wait)
		}
		return fail(g.code)
	}
	g.failures, g.until, g.code = 0, time.Time{}, ""
	now = time.Now()
	if err = r.store.Observe(c.Key, c.Label, *doc.Weekly.Reset, *doc.Weekly.Used, doc.Five.Used, doc.Five.Reset, now); err != nil {
		return fail("quota_snapshot_rejected")
	}
	if r.weekly != nil {
		if err = r.weekly.Observe(c.Key, *doc.Weekly.Reset, *doc.Weekly.Used, now); err != nil {
			return fail(err.Error())
		}
	}
	g.doc, g.at, g.live = doc, now, true
	return doc, now, nil
}
