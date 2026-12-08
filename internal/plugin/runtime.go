package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ZijiYu/CPS/internal/ledger"
	webui "github.com/ZijiYu/CPS/internal/web"
	"github.com/ZijiYu/CPS/internal/weekly"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type HostCall func(string, any) (json.RawMessage, error)
type Runtime struct {
	mu            sync.RWMutex
	cfg           Config
	store         *ledger.Store
	weekly        *weekly.Store
	creds         map[string]credential
	host          HostCall
	ctx           context.Context
	cancel        context.CancelFunc
	wake          chan struct{}
	wg            sync.WaitGroup
	pollMu        sync.Mutex
	gateMu        sync.Mutex
	gates         map[string]*quotaGate
	routeMu       sync.Mutex
	routeOrder    []string             // account keys in the order the last pick ranked them
	lastPick      string               // account key of the last pick
	pickedAt      map[string]time.Time // last pick per account key
	quotaReader   func(context.Context, string, string) (quotaDoc, error)
	lastPollError string
}

func New(host HostCall) *Runtime {
	return &Runtime{host: host, creds: map[string]credential{}, wake: make(chan struct{}, 1), gates: map[string]*quotaGate{}, pickedAt: map[string]time.Time{}, quotaReader: fetchQuota}
}
func (r *Runtime) Close() {
	r.mu.Lock()
	cancel := r.cancel
	r.cancel = nil
	r.mu.Unlock()
	if cancel != nil {
		cancel()
		r.wg.Wait()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.store != nil {
		_ = r.store.Close()
		r.store = nil
	}
	if r.weekly != nil {
		_ = r.weekly.Close()
		r.weekly = nil
	}
}
func (r *Runtime) config() Config { r.mu.RLock(); defer r.mu.RUnlock(); return r.cfg }
func (r *Runtime) configure(raw []byte) error {
	var req struct {
		ConfigYAML    []byte `json:"config_yaml"`
		SchemaVersion uint32 `json:"schema_version"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return errors.New("invalid_lifecycle_request")
	}
	if req.SchemaVersion < 6 {
		return errors.New("CPA_schema_6_or_newer_required")
	}
	c, e := ParseConfig(req.ConfigYAML)
	if e != nil {
		return e
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.store != nil && r.cfg.DataDir != c.DataDir {
		return errors.New("data_dir_change_requires_restart")
	}
	initial := r.store == nil
	if initial {
		s, e := ledger.Open(filepath.Join(c.DataDir, "ledger.db"))
		if e != nil {
			return errors.New("cannot_open_ledger_database")
		}
		r.store = s
		w, e := weekly.Open(filepath.Join(c.DataDir, "weekly.db"))
		if e != nil {
			s.Close()
			r.store = nil
			return errors.New("cannot_open_weekly_percentage_database")
		}
		r.weekly = w
		r.ctx, r.cancel = context.WithCancel(context.Background())
		r.wg.Add(1)
		go r.loop()
	}
	r.cfg = c
	if !initial {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
	return nil
}
func (r *Runtime) loop() {
	defer r.wg.Done()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	emptyRuns := 0
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.wake:
		case <-timer.C:
		}
		if r.ctx.Err() != nil {
			return
		}
		_ = r.Refresh(r.ctx)
		interval := r.config().PollEvery
		r.mu.RLock()
		empty := len(r.creds) == 0 || r.lastPollError != ""
		r.mu.RUnlock()
		if empty {
			emptyRuns++
			interval = 30 * time.Second
			if emptyRuns < 10 {
				interval = time.Second
			}
		} else {
			emptyRuns = 0
		}
		timer.Reset(interval)
	}
}

func (r *Runtime) Refresh(ctx context.Context) error {
	r.pollMu.Lock()
	defer r.pollMu.Unlock()
	// Credential discovery is local and may need to retry while CPA is starting.
	// Only the external quota reads are throttled, not this host roster lookup.
	var list struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	raw, e := r.host("host.auth.list", map[string]any{})
	if e != nil || json.Unmarshal(raw, &list) != nil {
		r.mu.Lock()
		r.lastPollError = "credential_roster_unavailable"
		r.mu.Unlock()
		return errors.New("credential_roster_unavailable")
	}
	known := map[string]credential{}
	groups := map[string]credential{}
	for _, entry := range list.Files {
		if entry.Provider != "claude" && entry.Type != "claude" {
			continue
		}
		key, label, e := accountKey(entry)
		if e != nil {
			continue
		}
		_ = r.store.Discover(key, label)
		c := credential{entry, key, label}
		if entry.ID != "" {
			known[entry.ID] = c
		}
		if entry.AuthIndex != "" {
			known[entry.AuthIndex] = c
		}
		if entry.Disabled || entry.Unavailable || entry.BaseURL != "" {
			continue
		}
		if _, ok := groups[key]; !ok {
			groups[key] = c
		}
	}
	r.mu.Lock()
	r.creds = known
	r.lastPollError = ""
	r.mu.Unlock()
	if len(groups) == 0 {
		return nil
	}
	cfg := r.config()
	credentialPending := false
	for _, c := range groups {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// quota throttles the external read per account and records failures.
		if _, _, e := r.quota(ctx, c, time.Time{}); e != nil && (e.Error() == "credential_unavailable" || e.Error() == "oauth_token_missing") {
			credentialPending = true
		}
		// A completed attempt nobody settled (restart, lost snapshot) must not
		// hold its account past settle_timeout.
		if r.weekly != nil {
			_, _ = r.weekly.SettleLocal(c.Key, cfg.SettleLimit, time.Now())
		}
	}
	r.mu.Lock()
	if credentialPending {
		r.lastPollError = "credential_data_pending"
	} else {
		r.lastPollError = ""
	}
	r.mu.Unlock()
	return nil
}

func (r *Runtime) Handle(method string, raw []byte) (any, error) {
	switch method {
	case "plugin.register", "plugin.reconfigure":
		if e := r.configure(raw); e != nil {
			return nil, e
		}
		return registration(), nil
	case "plugin.shutdown", "plugin.quiesce":
		return map[string]any{}, nil
	case "scheduler.pick":
		var req pluginapi.SchedulerPickRequest
		if e := json.Unmarshal(raw, &req); e != nil {
			return nil, e
		}
		return r.pick(req), nil
	case "request.intercept_before":
		return pluginapi.RequestInterceptResponse{}, nil
	case "request.intercept_after":
		var req pluginapi.RequestInterceptRequest
		if json.Unmarshal(raw, &req) != nil {
			return terminated("invalid_interceptor_request", false), nil
		}
		return r.guard(req), nil
	case "request.complete":
		var req pluginapi.RequestCompletion
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid_completion")
		}
		if r.store != nil {
			_ = r.store.Freeze(req.RequestID, time.Now())
		}
		if r.weekly != nil {
			now, wait := time.Now(), r.config().SettleWait
			keys, e := r.weekly.CompleteAfter(req.RequestID, wait, now)
			if e != nil {
				return nil, e
			}
			for _, key := range keys {
				r.scheduleSettle(key, now.Add(wait))
			}
		}
		return map[string]any{}, nil
	case "usage.handle":
		var req pluginapi.UsageRecord
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid_usage_record")
		}
		return map[string]any{}, r.usage(req)
	case "management.register":
		return map[string]any{"resources": []map[string]string{{"Path": "/index.html", "Menu": "Claude 周份额", "Description": "Proxy-local Claude weekly budget"}, {"Path": "/app.js"}, {"Path": "/style.css"}}, "routes": []map[string]string{{"Method": "GET", "Path": "/plugins/" + ID + "/status"}, {"Method": "POST", "Path": "/plugins/" + ID + "/account"}, {"Method": "POST", "Path": "/plugins/" + ID + "/refresh"}, {"Method": "GET", "Path": "/plugins/" + ID + "/export"}}}, nil
	case "management.handle":
		var req pluginapi.ManagementRequest
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid_management_request")
		}
		return r.manage(req), nil
	default:
		return nil, errors.New("unsupported_plugin_method")
	}
}

func registration() any {
	return map[string]any{"schema_version": 6, "metadata": pluginapi.Metadata{Name: ID, Version: Version, Author: "ZijiYu", GitHubRepository: "https://github.com/ZijiYu/CPS", ConfigFields: []pluginapi.ConfigField{{Name: "data_dir", Type: "string", Description: "Persistent ledger directory. Change only with the service stopped."}, {Name: "poll_interval", Type: "string", Description: "Background quota polling, default 5m."}, {Name: "quota_min_interval", Type: "string", Description: "Per account, at most one before/after pair of quota reads in this interval, default 1m. Failed reads back off from it."}, {Name: "max_quota_age", Type: "string", Description: "Pause routing when quota evidence is older than this."}, {Name: "fallback_headroom_percent", Type: "number", Description: "When a quota read fails, keep routing on the last snapshot only if both windows had this much room left, default 10."}, {Name: "settle_timeout", Type: "string", Description: "After a request, wait this long for a quota read before settling it from its token receipt, default 10s."}, {Name: "request_reserve_usd", Type: "number", Description: "Equivalent USD reserved before every upstream attempt. Not subscription billing."}, {Name: "max_inflight_per_account", Type: "integer", Description: "Maximum simultaneous local attempts on one account."}}}, "capabilities": map[string]bool{"scheduler": true, "request_interceptor": true, "request_lifecycle_plugin": true, "usage_plugin": true, "management_api": true}}
}
func (r *Runtime) pick(req pluginapi.SchedulerPickRequest) pluginapi.SchedulerPickResponse {
	claude := req.Provider == "claude"
	for _, p := range req.Providers {
		claude = claude || p == "claude"
	}
	if !claude {
		return pluginapi.SchedulerPickResponse{}
	}
	deny := pluginapi.SchedulerPickResponse{Handled: true, Reject: true, RejectCode: "local_weekly_share_unavailable", RejectReason: "No Claude account has a verified local weekly budget available."}
	if r.store == nil {
		return deny
	}
	cfg := r.config()
	if cfg.MeteringMode == OfficialPercentageDelta {
		return r.pickPercentage(req)
	}
	if cfg.MeteringMode == OfficialWeeklyShare {
		deny.RejectCode = "official_share_attribution_unavailable"
		deny.RejectReason = "The provider has not supplied proxy-local weekly quota attribution; an exact 10% share cannot be verified."
		return deny
	}
	views, e := r.store.Views(cfg.Reserve, cfg.MaxAge, time.Now())
	if e != nil {
		return deny
	}
	ready := map[string]bool{}
	period := map[string]string{}
	for _, v := range views {
		ready[v.ID] = v.Reason == "ready"
		period[v.ID] = v.Period
	}
	candidates := sortCandidates(req.Candidates)
	pending, _ := r.store.Pending("")
	count := map[string]int{}
	for _, p := range pending {
		if p.Period == period[p.AccountID] {
			count[p.AccountID]++
		}
	}
	if id := r.choose(candidates, func(c credential) bool { return ready[c.Key] && count[c.Key] < cfg.MaxInflightPerAccount }); id != "" {
		return pluginapi.SchedulerPickResponse{Handled: true, AuthID: id}
	}
	return deny
}

// sortCandidates ranks candidates the way accounts are used: host priority,
// then credential ID.
func sortCandidates(in []pluginapi.SchedulerAuthCandidate) []pluginapi.SchedulerAuthCandidate {
	out := append([]pluginapi.SchedulerAuthCandidate(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// choose returns the credential for a new request: the account chosen by
// hand if it can serve, otherwise the first that can in the automatic order.
// It remembers the ranking and the pick for the dashboard.
func (r *Runtime) choose(ranked []pluginapi.SchedulerAuthCandidate, serves func(credential) bool) string {
	pinned, _ := r.store.Pinned()
	r.mu.RLock()
	var order []string
	seen := map[string]bool{}
	first, preferred := "", ""
	var firstKey, preferredKey string
	for _, candidate := range ranked {
		c, ok := r.creds[candidate.ID]
		if !ok {
			continue
		}
		if !seen[c.Key] {
			seen[c.Key] = true
			order = append(order, c.Key)
		}
		if c.Entry.Disabled || c.Entry.Unavailable || !serves(c) {
			continue
		}
		if first == "" {
			first, firstKey = candidate.ID, c.Key
		}
		if preferred == "" && pinned != "" && c.Key == pinned {
			preferred, preferredKey = candidate.ID, c.Key
		}
	}
	r.mu.RUnlock()
	if preferred != "" {
		first, firstKey = preferred, preferredKey
	}
	r.routeMu.Lock()
	r.routeOrder = order
	if first != "" {
		r.lastPick = firstKey
		r.pickedAt[firstKey] = time.Now()
	}
	r.routeMu.Unlock()
	return first
}

// routing marks each view with its place in the order, the account in use,
// a running request and a hand-chosen account. The account in use is the one
// last picked while it can still serve or is serving; otherwise the one the
// next request would get.
func (r *Runtime) routing(views []ledger.View, pinned string, legacy bool) {
	r.routeMu.Lock()
	order := append([]string(nil), r.routeOrder...)
	last := r.lastPick
	picked := make(map[string]time.Time, len(r.pickedAt))
	for k, v := range r.pickedAt {
		picked[k] = v
	}
	r.routeMu.Unlock()
	// Accounts the last pick did not rank follow by their lowest credential
	// ID, the tie-break a pick would use.
	r.mu.RLock()
	firstID := map[string]string{}
	usable := map[string]bool{}
	for id, c := range r.creds {
		if prev, ok := firstID[c.Key]; !ok || id < prev {
			firstID[c.Key] = id
		}
		usable[c.Key] = usable[c.Key] || (!c.Entry.Disabled && !c.Entry.Unavailable)
	}
	r.mu.RUnlock()
	rank := map[string]int{}
	for i, key := range order {
		rank[key] = i
	}
	sort.SliceStable(views, func(i, j int) bool {
		ri, iok := rank[views[i].ID]
		rj, jok := rank[views[j].ID]
		switch {
		case iok && jok:
			return ri < rj
		case iok != jok:
			return iok
		}
		return firstID[views[i].ID] < firstID[views[j].ID]
	})
	serves := func(v ledger.View) bool { return v.Reason == "ready" && usable[v.ID] }
	held, lastAt, first := -1, -1, -1
	for i := range views {
		v := &views[i]
		v.Order = i + 1
		v.Pinned = v.ID == pinned
		if legacy {
			v.InFlight = v.Usage.Held > 0
		}
		if t, ok := picked[v.ID]; ok {
			at := t.UTC()
			v.LastUsedAt = &at
		}
		switch {
		case v.Pinned && serves(*v):
			held = i
		case v.ID == last && (serves(*v) || v.InFlight):
			lastAt = i
		}
		if first < 0 && serves(*v) {
			first = i
		}
	}
	// A hand-chosen account that can serve wins; then the account last picked
	// while it is still serving; then whichever the next request would get.
	for _, i := range []int{held, lastAt, first} {
		if i >= 0 {
			views[i].Active = true
			break
		}
	}
}
func meta(m map[string]any, k string) string { v, _ := m[k].(string); return v }
func reservationID(request, selection, auth string) string {
	h := sha256.Sum256([]byte(request + "\x00" + selection + "\x00" + auth))
	return hex.EncodeToString(h[:])
}
func terminated(code string, credentialOnly bool) pluginapi.RequestInterceptResponse {
	body, _ := json.Marshal(map[string]any{"error": map[string]string{"type": "local_weekly_share_limit", "message": code}})
	scope := "request"
	if credentialOnly {
		scope = "credential"
	}
	return pluginapi.RequestInterceptResponse{Terminate: true, TerminateScope: scope, StatusCode: 429, ResponseHeaders: http.Header{"Content-Type": {"application/json"}, "Retry-After": {"60"}}, ResponseBody: body}
}
func (r *Runtime) guard(req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	if strings.HasSuffix(meta(req.Metadata, "request_path"), "/count_tokens") {
		return pluginapi.RequestInterceptResponse{}
	}
	id := meta(req.Metadata, "selected_auth_id")
	r.mu.RLock()
	c, ok := r.creds[id]
	r.mu.RUnlock()
	if !ok {
		if req.ToFormat == "claude" || strings.Contains(req.Model, "claude") {
			return terminated("credential_identity_unconfirmed", false)
		}
		return pluginapi.RequestInterceptResponse{}
	}
	if r.config().MeteringMode == OfficialWeeklyShare {
		return terminated("official_share_attribution_unavailable", false)
	}
	if r.config().MeteringMode == OfficialPercentageDelta {
		return r.guardPercentage(req, c, id)
	}
	var payload map[string]any
	if len(req.Body) > 0 && json.Unmarshal(req.Body, &payload) != nil {
		return terminated("request_body_unreadable", false)
	}
	for _, field := range []string{"speed", "service_tier"} {
		value, _ := payload[field].(string)
		if value != "" && value != "standard" && value != "auto" {
			return terminated("nonstandard_tier_not_priced", false)
		}
	}
	cfg := r.config()
	rates, e := cfg.PriceFor(req.Model)
	if e != nil {
		return terminated("model_price_missing", false)
	}
	selection := meta(req.Metadata, "selection_id")
	if req.RequestID == "" || selection == "" {
		return terminated("request_attribution_missing", false)
	}
	if r.store == nil || c.Entry.Disabled || c.Entry.Unavailable {
		return terminated("account_unavailable", true)
	}
	entry := ledger.Reservation{ID: reservationID(req.RequestID, selection, id), RequestID: req.RequestID, SelectionID: selection, AccountID: c.Key, AuthID: id, Model: req.Model, Amount: cfg.Reserve, Rates: rates}
	if e = r.store.Reserve(entry, cfg.MaxAge, cfg.MaxInflightPerAccount, time.Now()); e != nil {
		return terminated(e.Error(), true)
	}
	return pluginapi.RequestInterceptResponse{}
}
func (r *Runtime) usage(u pluginapi.UsageRecord) error {
	if u.Provider != "claude" || r.store == nil {
		return nil
	}
	if r.config().MeteringMode == OfficialPercentageDelta {
		if r.weekly == nil {
			return nil
		}
		d := u.Detail
		read := d.CacheReadTokens
		if read == 0 && d.CacheCreationTokens == 0 {
			read = d.CachedTokens
		}
		return r.weekly.Tokens(u.SelectionID, u.AuthID, u.RequestID, d.InputTokens, d.OutputTokens, read, d.CacheCreationTokens)
	}
	// CPA v8.1.7's executor creates a separate usage RequestID. Correlate
	// its receipt to the lifecycle reservation by the per-attempt selection
	// and credential, never by proximity, token counts, or account alone.
	if u.RequestID == "" || u.SelectionID == "" || u.AuthID == "" {
		return nil // completion retains and freezes any unresolved reservation
	}
	pending, e := r.store.Pending("")
	if e != nil {
		return e
	}
	var matches []ledger.Reservation
	for _, p := range pending {
		if p.AuthID == u.AuthID && p.SelectionID == u.SelectionID {
			matches = append(matches, p)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	p := matches[0]
	for _, tier := range []string{u.ServiceTier, u.EffectiveServiceTier, u.ResponseServiceTier} {
		// The pinned host labels ordinary Claude execution as "default".
		if tier != "" && tier != "default" && tier != "standard" && tier != "auto" {
			_ = r.store.Freeze(p.RequestID, time.Now())
			return nil
		}
	}
	// Pinned CPA v8.1.7 preserves Anthropic's independent input/cache counters.
	// CachedTokens can fall back to cache creation in that host: do not treat
	// it as a read when an explicit creation counter exists. Thinking is already
	// included in OutputTokens and must not be charged twice.
	d := u.Detail
	read := d.CacheReadTokens
	if read == 0 && d.CacheCreationTokens == 0 {
		read = d.CachedTokens
	}
	write := d.CacheCreationTokens
	t := ledger.Tokens{Input: d.InputTokens, Output: d.OutputTokens, Read: read, Write: write}
	cost, e := Cost(p.Rates, t)
	if e != nil {
		_ = r.store.Freeze(p.RequestID, time.Now())
		return nil
	}
	encoded, _ := json.Marshal(u)
	h := sha256.Sum256(encoded)
	return r.store.Settle(p.ID, hex.EncodeToString(h[:]), cost, t, time.Now())
}

func response(status int, contentType string, body []byte) pluginapi.ManagementResponse {
	return pluginapi.ManagementResponse{StatusCode: status, Headers: http.Header{"Content-Type": {contentType}, "Cache-Control": {"no-store"}, "X-Content-Type-Options": {"nosniff"}, "Content-Security-Policy": {"default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'self'"}}, Body: body}
}
func jsonResponse(status int, v any) pluginapi.ManagementResponse {
	b, e := json.Marshal(v)
	if e != nil {
		return response(500, "application/json", []byte(`{"error":"encoding_failed"}`))
	}
	return response(status, "application/json; charset=utf-8", b)
}
func (r *Runtime) manage(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	resource := "/v0/resource/plugins/" + ID + "/"
	base := "/v0/management/plugins/" + ID + "/"
	if req.Method == "GET" && strings.HasPrefix(req.Path, resource) {
		name := strings.TrimPrefix(req.Path, resource)
		if name == "" {
			name = "index.html"
		}
		if name != "index.html" && name != "app.js" && name != "style.css" {
			return jsonResponse(404, map[string]string{"error": "not_found"})
		}
		raw, e := webui.Files.ReadFile(name)
		if e != nil {
			return jsonResponse(404, map[string]string{"error": "not_found"})
		}
		ct := map[string]string{"index.html": "text/html; charset=utf-8", "app.js": "application/javascript; charset=utf-8", "style.css": "text/css; charset=utf-8"}
		return response(200, ct[name], raw)
	}
	if !strings.HasPrefix(req.Path, base) {
		return jsonResponse(404, map[string]string{"error": "not_found"})
	}
	if r.store == nil {
		return jsonResponse(503, map[string]string{"error": "ledger_unavailable"})
	}
	switch strings.TrimPrefix(req.Path, base) {
	case "status", "export":
		if req.Method != "GET" {
			break
		}
		cfg := r.config()
		views, e := r.store.Views(cfg.Reserve, cfg.MaxAge, time.Now())
		if e != nil {
			return jsonResponse(503, map[string]string{"error": "ledger_read_failed"})
		}
		events, _ := r.store.Events()
		if cfg.MeteringMode == OfficialWeeklyShare {
			for i := range views {
				views[i].Reason = "official_share_attribution_unavailable"
				views[i].Budget = 0 // no fabricated subscription capacity
			}
		}
		if cfg.MeteringMode == OfficialPercentageDelta {
			r.percentageViews(views, cfg)
		}
		pinned, _ := r.store.Pinned()
		r.routing(views, pinned, cfg.MeteringMode == LegacyAPIBudget)
		r.mu.RLock()
		pollError := r.lastPollError
		rosterCount := len(r.creds)
		r.mu.RUnlock()
		share, e := r.store.DefaultShare()
		if e != nil {
			return jsonResponse(503, map[string]string{"error": "ledger_read_failed"})
		}
		return jsonResponse(200, map[string]any{"version": Version, "share_percent": float64(share) / 1e6, "pinned_id": pinned, "metering": cfg.MeteringMode, "official_share_supported": false, "local_share_used_percent": nil, "config": cfg, "accounts": views, "events": events, "roster_error": pollError, "roster_handles": rosterCount, "generated_at": time.Now().UTC()})
	case "account":
		if req.Method != "POST" {
			break
		}
		if len(req.Body) > 8192 {
			return jsonResponse(413, map[string]string{"error": "body_too_large"})
		}
		var body struct {
			ID       string   `json:"id"`
			Label    string   `json:"label"`
			Capacity *float64 `json:"weekly_capacity_usd"`
			Paused   bool     `json:"paused"`
			Share    *float64 `json:"share_percent"` // absent keeps it, 0 follows the default
		}
		if json.Unmarshal(req.Body, &body) != nil {
			return jsonResponse(400, map[string]string{"error": "invalid_json"})
		}
		var share int64
		if body.Share != nil && *body.Share != 0 {
			var e error
			if share, e = Share(*body.Share); e != nil {
				return jsonResponse(400, map[string]string{"error": e.Error()})
			}
		}
		var amount int64
		if r.config().MeteringMode != LegacyAPIBudget {
			if body.Capacity != nil {
				return jsonResponse(400, map[string]string{"error": "manual_capacity_cannot_define_official_quota"})
			}
			views, e := r.store.Views(1, time.Hour, time.Now())
			if e != nil {
				return jsonResponse(503, map[string]string{"error": "ledger_read_failed"})
			}
			for _, v := range views {
				if v.ID == body.ID {
					amount = v.Capacity
					break
				}
			}
		} else {
			if body.Capacity == nil {
				return jsonResponse(400, map[string]string{"error": "capacity_required_for_legacy_mode"})
			}
			var e error
			amount, e = Money(*body.Capacity)
			if e != nil {
				return jsonResponse(400, map[string]string{"error": "invalid_capacity"})
			}
		}
		if e := r.store.ConfigureAccount(body.ID, body.Label, amount, body.Paused, time.Now()); e != nil {
			return jsonResponse(400, map[string]string{"error": e.Error()})
		}
		if body.Share != nil {
			if e := r.store.SetShare(body.ID, share, time.Now()); e != nil {
				return jsonResponse(400, map[string]string{"error": e.Error()})
			}
		}
		return jsonResponse(200, map[string]bool{"ok": true})
	case "pin":
		if req.Method != "POST" {
			break
		}
		if len(req.Body) > 8192 {
			return jsonResponse(413, map[string]string{"error": "body_too_large"})
		}
		var body struct {
			ID *string `json:"id"`
		}
		if json.Unmarshal(req.Body, &body) != nil || body.ID == nil {
			return jsonResponse(400, map[string]string{"error": "id_required"})
		}
		if e := r.store.SetPinned(*body.ID, time.Now()); e != nil {
			if e.Error() == "account_not_found" {
				return jsonResponse(404, map[string]string{"error": e.Error()})
			}
			return jsonResponse(400, map[string]string{"error": e.Error()})
		}
		return jsonResponse(200, map[string]bool{"ok": true})
	case "share":
		if req.Method != "POST" {
			break
		}
		if len(req.Body) > 8192 {
			return jsonResponse(413, map[string]string{"error": "body_too_large"})
		}
		var body struct {
			Share *float64 `json:"share_percent"`
		}
		if json.Unmarshal(req.Body, &body) != nil {
			return jsonResponse(400, map[string]string{"error": "invalid_json"})
		}
		if body.Share == nil {
			return jsonResponse(400, map[string]string{"error": "share_percent_required"})
		}
		share, e := Share(*body.Share)
		if e == nil {
			e = r.store.SetDefaultShare(share, time.Now())
		}
		if e != nil {
			return jsonResponse(400, map[string]string{"error": e.Error()})
		}
		return jsonResponse(200, map[string]bool{"ok": true})
	case "refresh":
		if req.Method != "POST" {
			break
		}
		select {
		case r.wake <- struct{}{}:
		default:
		}
		return jsonResponse(202, map[string]string{"status": "queued", "note": "Quota refresh is rate limited to once per minute."})
	}
	return jsonResponse(405, map[string]string{"error": "method_not_allowed"})
}
