package plugin

import (
	"context"
	"github.com/ZijiYu/CPS/internal/ledger"
	"github.com/ZijiYu/CPS/internal/weekly"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"sort"
	"time"
)

func (r *Runtime) percentageViews(views []ledger.View, cfg Config) {
	now := time.Now()
	for i := range views {
		v := &views[i]
		v.Budget = 0
		if r.weekly == nil {
			v.Reason = "quota_unknown"
			continue
		}
		p, reason, err := r.weekly.Read(v.ID, v.Limit, time.Now())
		if err != nil {
			v.Reason = "ledger_read_failed"
			continue
		}
		used := float64(p.Used) / 1e6
		if reason != "quota_unknown" {
			v.LocalUsedPercent = &used
			v.LocalProvisionalPercent = float64(p.Provisional) / 1e6
		}
		v.Reason = reason
		v.Usage.Requests = p.Requests
		v.Usage.Input = p.Input
		v.Usage.Output = p.Output
		v.Usage.CacheRead = p.Read
		v.Usage.CacheWrite = p.Write
		switch {
		case v.Paused:
			v.Reason = "paused"
		case v.LastError != "" && !(transientQuota(v.LastError) && cfg.standIn(quotaDoc{Weekly: window{&v.ProviderUsed, &v.ResetAt}, Five: window{v.FiveHourUsed, v.FiveHourReset}}, v.ObservedAt, now)):
			// A failed quota read alone does not stop an account whose last
			// snapshot is still fresh and has room; guardPercentage applies
			// the same rule to the exact snapshot it uses.
			v.Reason = v.LastError
		case v.Period == "":
			v.Reason = "quota_unknown"
		case time.Since(v.ObservedAt) > cfg.MaxAge:
			v.Reason = "quota_stale"
		case v.ProviderUsed >= 100:
			v.Reason = "provider_weekly_exhausted"
		case v.FiveHourUsed != nil && *v.FiveHourUsed >= 100:
			v.Reason = "provider_five_hour_exhausted"
		}
	}
}
func (r *Runtime) pickPercentage(req pluginapi.SchedulerPickRequest) pluginapi.SchedulerPickResponse {
	deny := pluginapi.SchedulerPickResponse{Handled: true, Reject: true, RejectCode: "local_weekly_share_unavailable", RejectReason: "No Claude account has an available estimated weekly share."}
	views, err := r.store.Views(1, r.config().MaxAge, time.Now())
	if err != nil {
		return deny
	}
	r.percentageViews(views, r.config())
	ready := map[string]bool{}
	for _, v := range views {
		ready[v.ID] = v.Reason == "ready"
	}
	candidates := append([]pluginapi.SchedulerAuthCandidate(nil), req.Candidates...)
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Priority != candidates[j].Priority {
			return candidates[i].Priority > candidates[j].Priority
		}
		return candidates[i].ID < candidates[j].ID
	})
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, candidate := range candidates {
		c, ok := r.creds[candidate.ID]
		if ok && !c.Entry.Disabled && !c.Entry.Unavailable && ready[c.Key] {
			return pluginapi.SchedulerPickResponse{Handled: true, AuthID: candidate.ID}
		}
	}
	return deny
}
func (r *Runtime) guardPercentage(req pluginapi.RequestInterceptRequest, c credential, id string) pluginapi.RequestInterceptResponse {
	selection := meta(req.Metadata, "selection_id")
	if req.RequestID == "" || selection == "" || r.weekly == nil {
		return terminated("request_attribution_missing", false)
	}
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// Usually the cached snapshot. When the provider cannot be asked, a fresh
	// enough snapshot with headroom keeps the account serving.
	q, at, err := r.quota(ctx, c, time.Time{})
	if err != nil && !(transientQuota(err.Error()) && r.config().standIn(q, at, time.Now())) {
		return terminated(err.Error(), true)
	}
	if *q.Weekly.Used >= 100 || (q.Five.Used != nil && *q.Five.Used >= 100) {
		return terminated("provider_quota_exhausted", true)
	}
	a := weekly.Attempt{ID: reservationID(req.RequestID, selection, id), Account: c.Key, RequestID: req.RequestID, SelectionID: selection, AuthID: id, Before: *q.Weekly.Used}
	limit, err := r.store.Share(c.Key)
	if err != nil {
		return terminated("account_unavailable", true)
	}
	if err = r.weekly.Begin(a, limit, time.Now()); err != nil {
		return terminated(err.Error(), true)
	}
	return pluginapi.RequestInterceptResponse{}
}

// scheduleSettle closes the attempt an account completed, once its snapshot is
// due: from a provider read if the gate lets one through within
// settle_timeout, otherwise from the attempt's own token receipt.
func (r *Runtime) scheduleSettle(key string, due time.Time) {
	r.mu.Lock()
	ctx := r.ctx
	if ctx == nil || ctx.Err() != nil {
		r.mu.Unlock()
		return
	}
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		cfg := r.config()
		deadline := due.Add(cfg.SettleLimit)
		for next := due; ; {
			timer := time.NewTimer(time.Until(next))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			r.mu.RLock()
			var c credential
			found := false
			for _, candidate := range r.creds {
				if candidate.Key == key && !candidate.Entry.Disabled && !candidate.Entry.Unavailable {
					c = candidate
					found = true
					break
				}
			}
			r.mu.RUnlock()
			if !found {
				_ = r.store.MarkError(key, "credential_unavailable")
			} else if _, at, err := r.quota(ctx, c, due); err == nil && !at.Before(due) {
				return // that snapshot settled the attempt
			}
			// Wait for the gate only if it opens before the deadline.
			now := time.Now()
			next = r.gate(key).opensAt(cfg.QuotaEvery)
			if next.Before(now.Add(time.Second)) {
				next = now.Add(time.Second)
			}
			if !found || next.After(deadline) {
				if _, err := r.weekly.SettleLocal(key, 0, now); err != nil {
					_ = r.store.MarkError(key, err.Error())
				}
				return
			}
		}
	}()
}
