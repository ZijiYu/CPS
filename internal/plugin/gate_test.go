package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ZijiYu/CPS/internal/ledger"
	"github.com/ZijiYu/CPS/internal/weekly"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// fakeQuota stands in for the provider's quota endpoint. The synthetic access
// token of each account is its auth index.
type fakeQuota struct {
	mu    sync.Mutex
	used  map[string]float64
	err   error
	reads int
}

func (f *fakeQuota) set(token string, used float64) { f.mu.Lock(); f.used[token] = used; f.mu.Unlock() }
func (f *fakeQuota) fail(err error)                 { f.mu.Lock(); f.err = err; f.mu.Unlock() }
func (f *fakeQuota) count() int                     { f.mu.Lock(); defer f.mu.Unlock(); return f.reads }
func (f *fakeQuota) read(_ context.Context, token, _ string) (quotaDoc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.err != nil {
		return quotaDoc{}, f.err
	}
	used, five, reset := f.used[token], 0.0, time.Now().Add(24*time.Hour)
	return quotaDoc{Weekly: window{&used, &reset}, Five: window{Used: &five}}, nil
}

// percentageRuntime is a default-mode runtime with two accounts, a and b, and
// no settle delay; an attempt without a snapshot settles locally after 50ms.
func percentageRuntime(t *testing.T) (*Runtime, *fakeQuota, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := ParseConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SettleWait, cfg.SettleLimit = 0, 50*time.Millisecond
	quota := &fakeQuota{used: map[string]float64{"index-a": 7, "index-b": 7}}
	var entries []pluginapi.HostAuthFileEntry
	r := New(func(method string, params any) (json.RawMessage, error) {
		if method == "host.auth.list" {
			return json.Marshal(map[string]any{"files": entries})
		}
		return json.Marshal(map[string]any{"json": map[string]string{"access_token": params.(map[string]string)["auth_index"]}})
	})
	r.cfg, r.quotaReader = cfg, quota.read
	if r.store, err = ledger.Open(filepath.Join(dir, "ledger.db")); err != nil {
		t.Fatal(err)
	}
	if r.weekly, err = weekly.Open(filepath.Join(dir, "weekly.db")); err != nil {
		t.Fatal(err)
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	t.Cleanup(r.Close)
	keys := map[string]string{}
	for _, name := range []string{"a", "b"} {
		entry := pluginapi.HostAuthFileEntry{ID: "auth-" + name, AuthIndex: "index-" + name, Provider: "claude", Email: name + "@example.test"}
		key, label, _ := accountKey(entry)
		if err = r.store.Discover(key, label); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
		r.creds[entry.ID] = credential{entry, key, label}
		keys[name] = key
	}
	return r, quota, keys
}

// age moves an account's provider evidence and gate history into the past.
func age(t *testing.T, r *Runtime, key string, d time.Duration) {
	t.Helper()
	g := r.gate(key)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.at = g.at.Add(-d)
	for i := range g.reads {
		g.reads[i] = g.reads[i].Add(-d)
	}
	a, err := r.store.Account(key)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.store.Observe(key, a.Label, a.ResetAt, a.ProviderUsed, a.FiveHourUsed, a.FiveHourReset, a.ObservedAt.Add(-d)); err != nil {
		t.Fatal(err)
	}
}

func guardFor(r *Runtime, account, request string) pluginapi.RequestInterceptResponse {
	return r.guard(pluginapi.RequestInterceptRequest{RequestID: request, Model: "claude-test", ToFormat: "claude", Metadata: map[string]any{"selected_auth_id": "auth-" + account, "selection_id": "selection-" + request}})
}

func usageFor(t *testing.T, r *Runtime, account, request string, input int64) {
	t.Helper()
	if err := r.usage(pluginapi.UsageRecord{RequestID: "usage-" + request, SelectionID: "selection-" + request, AuthID: "auth-" + account, Provider: "claude", Detail: pluginapi.UsageDetail{InputTokens: input}}); err != nil {
		t.Fatal(err)
	}
}

// finish completes a request and waits until its attempt no longer holds the account.
func finish(t *testing.T, r *Runtime, key, request string) weekly.Period {
	t.Helper()
	raw, _ := json.Marshal(pluginapi.RequestCompletion{RequestID: request})
	if _, err := r.Handle("request.complete", raw); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		p, reason, err := r.weekly.Read(key, ledger.DefaultShare, time.Now())
		if err == nil && reason != "usage_unconfirmed" {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatalf("request %s never settled: %+v %s %v", request, p, reason, err)
		}
	}
}

func rateLimited(wait time.Duration) error {
	return &quotaError{"quota_endpoint_rate_limited", wait}
}

func TestGateSamplesOneRequestWindowPerIntervalAndReusesTheSnapshot(t *testing.T) {
	r, quota, keys := percentageRuntime(t)
	a := keys["a"]
	// First request: sampled before and after, charged the observed delta.
	if guardFor(r, "a", "one").Terminate {
		t.Fatal("first request rejected")
	}
	usageFor(t, r, "a", "one", 300_000)
	quota.set("index-a", 8)
	if p := finish(t, r, a, "one"); p.Used != 1_000_000 || p.Local != 0 || quota.count() != 2 {
		t.Fatalf("first window not settled from the provider: %+v, %d reads", p, quota.count())
	}
	// Second request inside the interval: no read before, none after. It is
	// charged its token weight at the rate the first window observed.
	if guardFor(r, "a", "two").Terminate {
		t.Fatal("request inside the interval rejected")
	}
	usageFor(t, r, "a", "two", 150_000)
	quota.set("index-a", 10)
	p := finish(t, r, a, "two")
	if quota.count() != 2 {
		t.Fatalf("gate let %d reads through in one interval", quota.count())
	}
	if p.Used != 1_500_000 || p.Provisional != 500_000 || p.Local != 1 || p.Requests != 2 {
		t.Fatalf("wrong provisional settlement: %+v", p)
	}
	// Once the interval has passed, the next read replaces the estimate with
	// the provider delta since the snapshot the second request started from.
	age(t, r, a, 2*time.Minute)
	if guardFor(r, "a", "three").Terminate {
		t.Fatal("request after the interval rejected")
	}
	p, _, _ = r.weekly.Read(a, ledger.DefaultShare, time.Now())
	if quota.count() != 3 || p.Used != 3_000_000 || p.Provisional != 0 || p.SpanOpen {
		t.Fatalf("estimate not replaced by the observed delta: %+v, %d reads", p, quota.count())
	}
}

func TestRateLimitedReadKeepsServingFromFreshSnapshotWithHeadroom(t *testing.T) {
	r, quota, keys := percentageRuntime(t)
	quota.set("index-b", 95)
	for _, name := range []string{"a", "b"} {
		if _, _, err := r.quota(context.Background(), r.creds["auth-"+name], time.Time{}); err != nil {
			t.Fatal(err)
		}
		age(t, r, keys[name], 2*time.Minute)
	}
	quota.fail(rateLimited(0))
	before := quota.count()
	// a: 7% used two minutes ago. The failed read must not stop it.
	if v := guardFor(r, "a", "one"); v.Terminate {
		t.Fatalf("fresh snapshot with headroom did not stand in: %s", v.ResponseBody)
	}
	if account, _ := r.store.Account(keys["a"]); account.LastError != "quota_endpoint_rate_limited" {
		t.Fatal("failed read not recorded", account.LastError)
	}
	finish(t, r, keys["a"], "one")
	if picked := r.pick(pickRequest()); picked.AuthID != "auth-a" {
		t.Fatalf("rate limited read locked the account: %+v", picked)
	}
	if guardFor(r, "a", "two").Terminate {
		t.Fatal("second request during backoff rejected")
	}
	if quota.count() != before+1 {
		t.Fatalf("backoff ignored: %d extra reads", quota.count()-before)
	}
	// b: 95% used leaves less than the 10 points of headroom.
	v := guardFor(r, "b", "three")
	if !v.Terminate || v.TerminateScope != "credential" {
		t.Fatalf("snapshot without headroom stood in: %+v", v)
	}
	// a again, but now the snapshot is older than max_quota_age.
	finish(t, r, keys["a"], "two")
	age(t, r, keys["a"], r.cfg.MaxAge)
	if !guardFor(r, "a", "four").Terminate {
		t.Fatal("stale snapshot stood in")
	}
	if picked := r.pick(pickRequest()); !picked.Reject {
		t.Fatalf("no account should be routable: %+v", picked)
	}
}

func TestFailedReadsBackOffAndHonorTheProviderHint(t *testing.T) {
	r, quota, keys := percentageRuntime(t)
	c, g := r.creds["auth-a"], r.gate(keys["a"])
	reopen := func() {
		g.mu.Lock()
		g.until, g.reads = time.Time{}, [quotaBurst]time.Time{}
		g.mu.Unlock()
	}
	wait := func() time.Duration {
		g.mu.Lock()
		defer g.mu.Unlock()
		return time.Until(g.until).Round(time.Minute)
	}
	quota.fail(rateLimited(0))
	for i, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		reopen()
		if _, _, err := r.quota(context.Background(), c, time.Time{}); err == nil || !transientQuota(err.Error()) {
			t.Fatal("rate limit not reported", err)
		}
		if got := wait(); got != want {
			t.Fatalf("failure %d: backoff %v, want %v", i+1, got, want)
		}
	}
	// While backing off, callers get the recorded code without another read.
	reads := quota.count()
	if _, _, err := r.quota(context.Background(), c, time.Time{}); err == nil || err.Error() != "quota_endpoint_rate_limited" || quota.count() != reads {
		t.Fatal("backoff did not hold", err, quota.count()-reads)
	}
	reopen()
	quota.fail(rateLimited(20 * time.Minute))
	r.quota(context.Background(), c, time.Time{})
	if got := wait(); got != 20*time.Minute {
		t.Fatalf("Retry-After ignored: %v", got)
	}
	// A reauthentication error is evidence, not a reason to back off.
	reopen()
	quota.fail(errors.New("oauth_reauthentication_required"))
	if _, _, err := r.quota(context.Background(), c, time.Time{}); err == nil || transientQuota(err.Error()) {
		t.Fatal(err)
	}
	g.mu.Lock()
	held := time.Now().Before(g.until)
	g.mu.Unlock()
	if held {
		t.Fatal("non-transient failure extended the backoff")
	}
	reopen()
	quota.fail(nil)
	if _, _, err := r.quota(context.Background(), c, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if g.failures != 0 || g.code != "" {
		t.Fatal("success did not clear the backoff")
	}
}

func TestBackgroundPollSettlesAnAttemptNobodyClosed(t *testing.T) {
	r, quota, keys := percentageRuntime(t)
	a := keys["a"]
	if guardFor(r, "a", "one").Terminate {
		t.Fatal("request rejected")
	}
	// As after a restart: the request completed a minute ago, no settle task
	// is running, and the provider cannot be read.
	if _, err := r.weekly.CompleteAfter("one", 0, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	quota.fail(rateLimited(0))
	age(t, r, a, 2*time.Minute)
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	p, reason, _ := r.weekly.Read(a, ledger.DefaultShare, time.Now())
	if reason != "ready" || p.Local != 1 || p.Requests != 1 {
		t.Fatalf("abandoned attempt still holds the account: %+v %s", p, reason)
	}
}

func TestRetryAfterAndGateConfigValidation(t *testing.T) {
	now := time.Now()
	if retryAfter("90", now) != 90*time.Second || retryAfter("", now) != 0 || retryAfter("-5", now) != 0 {
		t.Fatal("delay seconds misread")
	}
	if got := retryAfter(now.Add(2*time.Minute).UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT"), now); got < time.Minute || got > 2*time.Minute {
		t.Fatal("HTTP date misread", got)
	}
	for _, bad := range []string{"quota_min_interval: 1s", "quota_min_interval: 10m", "settle_timeout: 1h", "fallback_headroom_percent: 101"} {
		if _, err := ParseConfig([]byte(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	c, err := ParseConfig([]byte("quota_min_interval: 30s\nsettle_timeout: 0s\nfallback_headroom_percent: 0"))
	if err != nil || c.QuotaEvery != 30*time.Second || c.SettleLimit != 0 || c.FallbackHeadroom != 0 {
		t.Fatal(c, err)
	}
}

func TestSnapshotYoungerThanTheIntervalIsReused(t *testing.T) {
	r, quota, _ := percentageRuntime(t)
	c := r.creds["auth-a"]
	for i := 0; i < 3; i++ {
		if _, _, err := r.quota(context.Background(), c, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if quota.count() != 1 {
		t.Fatalf("%d reads for one fresh snapshot", quota.count())
	}
	// A caller that needs evidence newer than the cache gets the second read
	// of the interval; after that the gate defers and hands back the cache.
	if _, at, err := r.quota(context.Background(), c, time.Now()); err != nil || quota.count() != 2 || time.Since(at) > time.Second {
		t.Fatal("after-sample refused", err, quota.count())
	}
	doc, _, err := r.quota(context.Background(), c, time.Now())
	if err == nil || err.Error() != "quota_query_deferred" || doc.Weekly.Used == nil || quota.count() != 2 {
		t.Fatal("third read of the interval was not deferred", err, quota.count())
	}
	if account, _ := r.store.Account(c.Key); account.LastError != "" {
		t.Fatal("a deferred read was recorded as an account error", account.LastError)
	}
}

func TestStoredEvidenceAfterRestartOnlyStandsInForAFailedRead(t *testing.T) {
	r, quota, keys := percentageRuntime(t)
	if _, _, err := r.quota(context.Background(), r.creds["auth-a"], time.Time{}); err != nil {
		t.Fatal(err)
	}
	restart := func() { r.gateMu.Lock(); r.gates = map[string]*quotaGate{}; r.gateMu.Unlock() }
	// The ledger holds a seconds-old snapshot, but a new process reads again.
	restart()
	quota.set("index-a", 9)
	if doc, _, err := r.quota(context.Background(), r.creds["auth-a"], time.Time{}); err != nil || *doc.Weekly.Used != 9 || quota.count() != 2 {
		t.Fatal("restored evidence was served as a current snapshot", err, quota.count())
	}
	// If that first read is rate limited, the stored snapshot keeps it serving.
	restart()
	quota.fail(rateLimited(0))
	if v := guardFor(r, "a", "one"); v.Terminate {
		t.Fatalf("restart during a rate limit locked the account: %s", v.ResponseBody)
	}
	if p, _, _ := r.weekly.Read(keys["a"], ledger.DefaultShare, time.Now()); p.Pending == "" {
		t.Fatal("attempt not opened")
	}
}

func manage(t *testing.T, r *Runtime, path string, body any) (int, map[string]any) {
	t.Helper()
	req := pluginapi.ManagementRequest{Method: "GET", Path: "/v0/management/plugins/" + ID + "/" + path}
	if body != nil {
		req.Method = "POST"
		req.Body, _ = json.Marshal(body)
	}
	reply := r.manage(req)
	var decoded map[string]any
	if err := json.Unmarshal(reply.Body, &decoded); err != nil {
		t.Fatal(err, string(reply.Body))
	}
	return reply.StatusCode, decoded
}

func TestDefaultAndPerAccountShareAreEditableAndEnforced(t *testing.T) {
	r, quota, keys := percentageRuntime(t)
	account := func(name string) map[string]any {
		t.Helper()
		_, status := manage(t, r, "status", nil)
		for _, raw := range status["accounts"].([]any) {
			if a := raw.(map[string]any); a["id"] == keys[name] {
				return a
			}
		}
		t.Fatal("no account", name)
		return nil
	}
	for _, name := range []string{"a", "b"} {
		if _, _, err := r.quota(context.Background(), r.creds["auth-"+name], time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, status := manage(t, r, "status", nil); status["share_percent"] != 10.0 || account("a")["local_limit_percent"] != 10.0 || account("a")["share_percent"] != nil {
		t.Fatalf("wrong initial share: %v %v", status["share_percent"], account("a"))
	}
	// The default is editable, and one account can have its own value.
	if code, reply := manage(t, r, "share", map[string]any{"share_percent": 20}); code != 200 {
		t.Fatal(code, reply)
	}
	if code, reply := manage(t, r, "account", map[string]any{"id": keys["a"], "label": "A", "paused": false, "share_percent": 1}); code != 200 {
		t.Fatal(code, reply)
	}
	if _, status := manage(t, r, "status", nil); status["share_percent"] != 20.0 || account("a")["local_limit_percent"] != 1.0 || account("a")["share_percent"] != 1.0 || account("b")["local_limit_percent"] != 20.0 || account("b")["share_percent"] != nil {
		t.Fatalf("shares not applied: %v %v %v", status["share_percent"], account("a"), account("b"))
	}
	// a stops at its own one point while b follows the default.
	if picked := r.pick(pickRequest()); picked.AuthID != "auth-a" {
		t.Fatalf("%+v", picked)
	}
	if guardFor(r, "a", "one").Terminate {
		t.Fatal("request under the share rejected")
	}
	quota.set("index-a", 8)
	if p := finish(t, r, keys["a"], "one"); p.Used != 1_000_000 {
		t.Fatalf("%+v", p)
	}
	if account("a")["reason"] != "local_budget_exhausted" {
		t.Fatal("account kept serving past its own share", account("a")["reason"])
	}
	if v := guardFor(r, "a", "two"); !v.Terminate || v.TerminateScope != "credential" {
		t.Fatalf("guard ignored the account's share: %+v", v)
	}
	if picked := r.pick(pickRequest()); picked.AuthID != "auth-b" {
		t.Fatalf("did not move to the next account: %+v", picked)
	}
	// A settings save without share_percent keeps the share; 0 returns the
	// account to the default, which reopens it with its usage intact.
	manage(t, r, "account", map[string]any{"id": keys["a"], "label": "Renamed", "paused": false})
	if account("a")["share_percent"] != 1.0 || account("a")["label"] != "Renamed" {
		t.Fatal("saving other settings changed the share", account("a"))
	}
	manage(t, r, "account", map[string]any{"id": keys["a"], "label": "Renamed", "paused": false, "share_percent": 0})
	if a := account("a"); a["share_percent"] != nil || a["local_limit_percent"] != 20.0 || a["reason"] != "ready" || a["local_used_percent"] != 1.0 {
		t.Fatalf("account did not return to the default: %v", a)
	}
	for _, bad := range []any{0, 0.05, 100.5, -3, "ten", nil} {
		if code, _ := manage(t, r, "share", map[string]any{"share_percent": bad}); code != 400 {
			t.Fatal("default accepted", bad, code)
		}
	}
	for _, bad := range []any{0.05, 101, -1} {
		if code, _ := manage(t, r, "account", map[string]any{"id": keys["a"], "label": "A", "share_percent": bad}); code != 400 {
			t.Fatal("account accepted", bad, code)
		}
	}
	if _, status := manage(t, r, "status", nil); status["share_percent"] != 20.0 || account("a")["label"] != "Renamed" {
		t.Fatal("a rejected request changed settings")
	}
}

func TestHandChosenAccountRoutesNewRequestsAndFallsBack(t *testing.T) {
	r, _, keys := percentageRuntime(t)
	for _, name := range []string{"a", "b"} {
		if _, _, err := r.quota(context.Background(), r.creds["auth-"+name], time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	accounts := func() (map[string]map[string]any, string) {
		t.Helper()
		_, status := manage(t, r, "status", nil)
		out := map[string]map[string]any{}
		for i, raw := range status["accounts"].([]any) {
			a := raw.(map[string]any)
			if a["order"] != float64(i+1) {
				t.Fatal("accounts not listed in order", a["order"], i)
			}
			out[a["id"].(string)] = a
		}
		pinned, _ := status["pinned_id"].(string)
		return out, pinned
	}
	id := func(name string) string { return keys[name] }
	// Automatic: a comes first and is the account in use, before any request.
	got, pinned := accounts()
	if pinned != "" || got[id("a")]["active"] != true || got[id("b")]["active"] != false || got[id("a")]["order"] != 1.0 {
		t.Fatalf("wrong automatic state: %v %q", got, pinned)
	}
	if r.pick(pickRequest()).AuthID != "auth-a" {
		t.Fatal("automatic order changed")
	}
	if got, _ = accounts(); got[id("a")]["last_used_at"] == nil || got[id("b")]["last_used_at"] != nil {
		t.Fatal("last pick not reported", got)
	}
	// Chosen by hand: new requests go to b, which becomes the account in use.
	if code, reply := manage(t, r, "pin", map[string]any{"id": keys["b"]}); code != 200 {
		t.Fatal(code, reply)
	}
	got, pinned = accounts()
	if pinned != keys["b"] || got[id("b")]["active"] != true || got[id("b")]["pinned"] != true || got[id("a")]["active"] != false {
		t.Fatalf("pin not shown: %v", got)
	}
	if r.pick(pickRequest()).AuthID != "auth-b" {
		t.Fatal("pin ignored by routing")
	}
	// A running request is shown on its account.
	if guardFor(r, "b", "one").Terminate {
		t.Fatal("request on the chosen account rejected")
	}
	if got, _ = accounts(); got[id("b")]["in_flight"] != true || got[id("a")]["in_flight"] != false {
		t.Fatal("running request not shown", got)
	}
	finish(t, r, keys["b"], "one")
	// When the chosen account cannot serve, routing falls back without losing the choice.
	manage(t, r, "account", map[string]any{"id": keys["b"], "label": "B", "paused": true})
	if r.pick(pickRequest()).AuthID != "auth-a" {
		t.Fatal("no fallback from a paused chosen account")
	}
	got, pinned = accounts()
	if pinned != keys["b"] || got[id("a")]["active"] != true || got[id("b")]["active"] != false {
		t.Fatalf("fallback not shown: %v", got)
	}
	// Back to automatic.
	manage(t, r, "account", map[string]any{"id": keys["b"], "label": "B", "paused": false})
	if code, _ := manage(t, r, "pin", map[string]any{"id": ""}); code != 200 {
		t.Fatal(code)
	}
	if _, pinned = accounts(); pinned != "" || r.pick(pickRequest()).AuthID != "auth-a" {
		t.Fatal("automatic order not restored", pinned)
	}
	if code, _ := manage(t, r, "pin", map[string]any{"id": "nobody"}); code != 404 {
		t.Fatal("unknown account accepted", code)
	}
	if code, _ := manage(t, r, "pin", map[string]any{}); code != 400 {
		t.Fatal("missing id accepted", code)
	}
}
