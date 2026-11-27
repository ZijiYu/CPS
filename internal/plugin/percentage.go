package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/ZijiYu/CPS/internal/ledger"
	"github.com/ZijiYu/CPS/internal/weekly"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"sort"
	"time"
)

func (r *Runtime) percentageViews(views []ledger.View, cfg Config) {
	for i := range views {
		v := &views[i]
		v.Budget = 0
		v.LocalLimitPercent = 10
		if r.weekly == nil {
			v.Reason = "quota_unknown"
			continue
		}
		p, reason, err := r.weekly.Read(v.ID, time.Now())
		if err != nil {
			v.Reason = "ledger_read_failed"
			continue
		}
		used := float64(p.Used) / 1e6
		if reason != "quota_unknown" {
			v.LocalUsedPercent = &used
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
		case v.LastError != "":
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
func (r *Runtime) readPercentage(ctx context.Context, c credential) (quotaDoc, error) {
	if c.Entry.Disabled || c.Entry.Unavailable {
		return quotaDoc{}, errors.New("account_unavailable")
	}
	raw, err := r.host("host.auth.get", map[string]string{"auth_index": c.Entry.AuthIndex})
	var auth struct {
		JSON map[string]any `json:"json"`
	}
	if err != nil || json.Unmarshal(raw, &auth) != nil {
		return quotaDoc{}, errors.New("credential_unavailable")
	}
	token, _ := auth.JSON["access_token"].(string)
	if token == "" {
		return quotaDoc{}, errors.New("oauth_token_missing")
	}
	proxy, _ := auth.JSON["proxy_url"].(string)
	q, err := r.quotaReader(ctx, token, proxy)
	if err != nil {
		return q, err
	}
	if err = r.store.Observe(c.Key, c.Label, *q.Weekly.Reset, *q.Weekly.Used, q.Five.Used, q.Five.Reset, time.Now()); err != nil {
		return q, err
	}
	if err = r.weekly.Observe(c.Key, *q.Weekly.Reset, *q.Weekly.Used, time.Now()); err != nil {
		return q, err
	}
	return q, nil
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
	q, err := r.readPercentage(ctx, c)
	if err != nil {
		_ = r.store.MarkError(c.Key, err.Error())
		return terminated(err.Error(), true)
	}
	if *q.Weekly.Used >= 100 || (q.Five.Used != nil && *q.Five.Used >= 100) {
		return terminated("provider_quota_exhausted", true)
	}
	a := weekly.Attempt{ID: reservationID(req.RequestID, selection, id), Account: c.Key, RequestID: req.RequestID, SelectionID: selection, AuthID: id, Before: *q.Weekly.Used}
	if err = r.weekly.Begin(a, time.Now()); err != nil {
		return terminated(err.Error(), true)
	}
	return pluginapi.RequestInterceptResponse{}
}
func (r *Runtime) scheduleSnapshot(key string) {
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
		timer := time.NewTimer(r.config().SettleWait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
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
			return
		}
		if _, err := r.readPercentage(ctx, c); err != nil {
			_ = r.store.MarkError(key, err.Error())
		}
	}()
}
