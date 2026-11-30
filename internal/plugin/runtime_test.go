package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/ZijiYu/CPS/internal/ledger"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestLocalRosterDiscoveryRetriesBeforeQuotaCooldown(t *testing.T) {
	r := testRuntime(t)
	calls := 0
	r.host = func(method string, _ any) (json.RawMessage, error) {
		calls++
		if calls == 1 {
			return json.RawMessage(`{"files":[]}`), nil
		}
		return json.RawMessage(`{"files":[{"id":"fixture.json","auth_index":"fixture-index","provider":"claude","email":"fixture@example.test","base_url":"http://127.0.0.1:9"}]}`), nil
	}
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(r.creds) != 2 {
		t.Fatal("startup discovery was incorrectly throttled by the external quota timer")
	}
}

func TestCredentialDataWarmupRetriesBeforeExternalQuotaCooldown(t *testing.T) {
	r := testRuntime(t)
	gets, queries := 0, 0
	r.host = func(method string, _ any) (json.RawMessage, error) {
		if method == "host.auth.list" {
			return json.RawMessage(`{"files":[{"id":"fixture","auth_index":"index","provider":"claude","email":"fixture@example.test"}]}`), nil
		}
		gets++
		if gets == 1 {
			return nil, errors.New("host credential storage still loading")
		}
		return json.RawMessage(`{"json":{"access_token":"synthetic"}}`), nil
	}
	r.quotaReader = func(context.Context, string, string) (quotaDoc, error) {
		queries++
		used := 20.0
		reset := time.Now().Add(time.Hour)
		return quotaDoc{Weekly: window{Used: &used, Reset: &reset}}, nil
	}
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, g := range r.gates {
		if !g.reads[quotaBurst-1].IsZero() {
			t.Fatal("local warmup consumed external quota cooldown")
		}
	}
	if r.lastPollError != "credential_data_pending" {
		t.Fatal("credential warmup not reported", r.lastPollError)
	}
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gets != 2 || queries != 1 || r.lastPollError != "" {
		t.Fatal("credential warmup did not recover immediately", gets, queries, r.lastPollError)
	}
}

func testRuntime(t *testing.T) *Runtime {
	t.Helper()
	s, e := ledger.Open(filepath.Join(t.TempDir(), "ledger.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	cfg, e := ParseConfig(nil)
	if e != nil {
		t.Fatal(e)
	}
	cfg.Prices = map[string]Price{"claude-test": {Input: 3, Output: 15, CacheRead: .3, CacheWrite: 6}}
	cfg.MeteringMode = LegacyAPIBudget // legacy ledger tests must opt in explicitly
	r := New(nil)
	r.cfg = cfg
	r.store = s
	for _, id := range []string{"a", "b"} {
		s.Observe(id, "Account "+id, time.Now().Add(time.Hour), 2, nil, nil, time.Now())
		s.ConfigureAccount(id, "", 100_000_000, false, time.Now())
		r.creds["auth-"+id] = credential{Key: id}
	}
	return r
}
func pickRequest() pluginapi.SchedulerPickRequest {
	return pluginapi.SchedulerPickRequest{Provider: "claude", Model: "claude-test", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "auth-a", Provider: "claude"}, {ID: "auth-b", Provider: "claude"}}}
}
func guardRequest() pluginapi.RequestInterceptRequest {
	return pluginapi.RequestInterceptRequest{RequestID: "request", Model: "claude-test", ToFormat: "claude", Metadata: map[string]any{"selected_auth_id": "auth-a", "selection_id": "selection"}}
}
func TestBudgetLocksSelectAnotherAccountAndRejectsWithoutFallback(t *testing.T) {
	r := testRuntime(t)
	if r.pick(pickRequest()).AuthID != "auth-a" {
		t.Fatal("not fill-first")
	}
	r.store.ConfigureAccount("a", "", 0, false, time.Now())
	if r.pick(pickRequest()).AuthID != "auth-b" {
		t.Fatal("did not switch to b")
	}
	r.store.ConfigureAccount("b", "", 0, false, time.Now())
	p := r.pick(pickRequest())
	if !p.Handled || !p.Reject || p.DelegateBuiltin != "" {
		t.Fatalf("unsafe fallback: %+v", p)
	}
}
func TestGuardRechecksBudgetAndRequiresAttribution(t *testing.T) {
	r := testRuntime(t)
	q := guardRequest()
	q.Metadata["selection_id"] = ""
	if !r.guard(q).Terminate {
		t.Fatal("missing correlation admitted")
	}
	q = guardRequest()
	r.store.ConfigureAccount("a", "", 0, false, time.Now())
	v := r.guard(q)
	if !v.Terminate || v.TerminateScope != "credential" {
		t.Fatalf("stale pick bypassed guard %+v", v)
	}
}
func TestClaudeUsageIndependentCacheAndThinking(t *testing.T) {
	r := testRuntime(t)
	if r.guard(guardRequest()).Terminate {
		t.Fatal("valid guard rejected")
	}
	u := pluginapi.UsageRecord{RequestID: "executor-usage-request", SelectionID: "selection", AuthID: "auth-a", Provider: "claude", Model: "claude-test", ServiceTier: "default", EffectiveServiceTier: "default", Generate: true, Detail: pluginapi.UsageDetail{InputTokens: 1000, OutputTokens: 200, ReasoningTokens: 100, CacheReadTokens: 4000, CacheCreationTokens: 500}}
	if e := r.usage(u); e != nil {
		t.Fatal(e)
	}
	r.usage(u)
	v, _ := r.store.Views(100, time.Hour, time.Now())
	if v[0].Usage.Spent != 10200 || v[0].Usage.Requests != 1 {
		t.Fatalf("wrong cache/thinking charge %+v", v[0].Usage)
	}
}
func TestOAuthIdentityDeduplicatesCopies(t *testing.T) {
	a, _, e := accountKey(pluginapi.HostAuthFileEntry{ID: "file-1", Email: "User@Example.com"})
	if e != nil {
		t.Fatal(e)
	}
	b, _, _ := accountKey(pluginapi.HostAuthFileEntry{ID: "file-2", Email: " user@example.com "})
	if a != b {
		t.Fatal("duplicate OAuth files gained another budget")
	}
}

func TestUsageRequiresExactAttemptAndLateReceiptResolvesCompletion(t *testing.T) {
	r := testRuntime(t)
	if r.guard(guardRequest()).Terminate {
		t.Fatal("valid guard rejected")
	}
	u := pluginapi.UsageRecord{RequestID: "execution-id", SelectionID: "selection", AuthID: "auth-a", Provider: "claude", Detail: pluginapi.UsageDetail{InputTokens: 1000, OutputTokens: 100}}
	for _, wrong := range []pluginapi.UsageRecord{
		{RequestID: u.RequestID, AuthID: u.AuthID, Provider: u.Provider, Detail: u.Detail},
		{RequestID: u.RequestID, SelectionID: u.SelectionID, AuthID: "auth-b", Provider: u.Provider, Detail: u.Detail},
		{RequestID: u.RequestID, SelectionID: "other-selection", AuthID: u.AuthID, Provider: u.Provider, Detail: u.Detail},
	} {
		if e := r.usage(wrong); e != nil {
			t.Fatal(e)
		}
	}
	if pending, _ := r.store.Pending("request"); len(pending) != 1 {
		t.Fatal("uncorrelated usage released the reservation")
	}
	completion, _ := json.Marshal(pluginapi.RequestCompletion{RequestID: "request"})
	if _, e := r.Handle("request.complete", completion); e != nil {
		t.Fatal(e)
	}
	if e := r.usage(u); e != nil {
		t.Fatal(e)
	}
	v, _ := r.store.Views(100, time.Hour, time.Now())
	if v[0].Usage.Spent != 4500 || v[0].Usage.Requests != 1 || v[0].Usage.Uncertain || v[0].Usage.Held != 0 {
		t.Fatalf("late execution receipt did not resolve lifecycle reservation: %+v", v[0].Usage)
	}
}
func TestAssetsCannotDispatchManagementActions(t *testing.T) {
	r := testRuntime(t)
	reply := r.manage(pluginapi.ManagementRequest{Method: "GET", Path: "/v0/resource/plugins/" + ID + "/account"})
	if reply.StatusCode != 404 {
		t.Fatal("resource page exposed management action")
	}
	reply = r.manage(pluginapi.ManagementRequest{Method: "GET", Path: "/v0/resource/plugins/" + ID + "/index.html"})
	if reply.StatusCode != 200 {
		t.Fatal("missing UI")
	}
	if string(reply.Body) == "" {
		t.Fatal("empty UI")
	}
}
func TestStatusContainsNoCredentialsOrClientKeys(t *testing.T) {
	r := testRuntime(t)
	reply := r.manage(pluginapi.ManagementRequest{Method: "GET", Path: "/v0/management/plugins/" + ID + "/status"})
	var data map[string]any
	if e := json.Unmarshal(reply.Body, &data); e != nil {
		t.Fatal(e)
	}
	if data["metering"] != "calibrated_api_equivalent_estimate" {
		t.Fatal("estimate not marked")
	}
	if _, ok := data["access_token"]; ok {
		t.Fatal("credential leaked")
	}
}
func TestQuotaParserAndConfigValidation(t *testing.T) {
	now := time.Now()
	date := now.Add(time.Hour).UTC().Format(time.RFC3339)
	good := []byte(`{"seven_day":{"utilization":42.5,"resets_at":"` + date + `"}}`)
	if _, e := parseQuota(good, now); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{`{}`, `{"seven_day":{"utilization":-1}}`, `{"seven_day":{"utilization":1,"resets_at":null}}`} {
		if _, e := parseQuota([]byte(bad), now); e == nil {
			t.Fatal("bad quota accepted")
		}
	}
	if _, e := ParseConfig([]byte("poll_interval: 1s")); e == nil {
		t.Fatal("rapid polling accepted")
	}
}

func TestOfficialShareDoesNotSubstituteMoneyOrGlobalPercentage(t *testing.T) {
	r := testRuntime(t)
	r.cfg.MeteringMode = OfficialWeeklyShare
	p := r.pick(pickRequest())
	if !p.Handled || !p.Reject || p.RejectCode != "official_share_attribution_unavailable" {
		t.Fatalf("unattributable subscription usage admitted: %+v", p)
	}
	if !r.guard(guardRequest()).Terminate {
		t.Fatal("another scheduler bypassed the official-share guard")
	}
	status := r.manage(pluginapi.ManagementRequest{Method: "GET", Path: "/v0/management/plugins/" + ID + "/status"})
	var d map[string]any
	if err := json.Unmarshal(status.Body, &d); err != nil {
		t.Fatal(err)
	}
	if d["metering"] != OfficialWeeklyShare || d["official_share_supported"] != false || d["local_share_used_percent"] != nil {
		t.Fatalf("invented a local quota percentage: %s", status.Body)
	}
	body := []byte(`{"id":"a","weekly_capacity_usd":100,"label":"fixture"}`)
	resp := r.manage(pluginapi.ManagementRequest{Method: "POST", Path: "/v0/management/plugins/" + ID + "/account", Body: body})
	if resp.StatusCode != 400 {
		t.Fatal("manual dollars accepted as official capacity")
	}
	defaults, err := ParseConfig(nil)
	if err != nil || defaults.MeteringMode != OfficialPercentageDelta {
		t.Fatal("official quota is not the default mode")
	}
}
