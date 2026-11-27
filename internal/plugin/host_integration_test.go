package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ZijiYu/CPS/internal/ledger"
	"github.com/ZijiYu/CPS/internal/weekly"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// This optional integration test uses the supplied real CPA binary/library,
// synthetic credentials, pre-seeded local evidence, and a loopback fake upstream.
// The proxy rejects CONNECT and never forwards traffic to a provider.
func TestOfficialHostAccountSwitchAndMetering(t *testing.T) {
	runOfficialHost(t, LegacyAPIBudget)
}

func TestOfficialHostStrictShareRejectsWithoutAttribution(t *testing.T) {
	runOfficialHost(t, OfficialWeeklyShare)
}

func TestOfficialHostPercentageDeltaSwitchAndMetering(t *testing.T) {
	runOfficialHost(t, OfficialPercentageDelta)
}

func runOfficialHost(t *testing.T, mode string) {
	strict := mode == OfficialWeeklyShare
	percentage := mode == OfficialPercentageDelta
	binary, library := os.Getenv("CPS_TEST_HOST"), os.Getenv("CPS_TEST_LIBRARY")
	if binary == "" || library == "" {
		t.Skip("set CPS_TEST_HOST and CPS_TEST_LIBRARY for the real-host test")
	}
	binary, _ = filepath.Abs(binary)
	library, _ = filepath.Abs(library)
	root := t.TempDir()
	authDir := filepath.Join(root, "auth")
	pluginDir := filepath.Join(root, "plugins")
	dataDir := filepath.Join(root, "data")
	for _, p := range []string{authDir, pluginDir, dataDir} {
		if e := os.MkdirAll(p, 0700); e != nil {
			t.Fatal(e)
		}
	}
	lib, e := os.ReadFile(library)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(pluginDir, filepath.Base(library)), lib, 0700); e != nil {
		t.Fatal(e)
	}
	ext := filepath.Ext(library)
	fixtureLibrary := filepath.Join(pluginDir, "cps-test-auth"+ext)
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelBuild()
	build := exec.CommandContext(buildCtx, filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-buildvcs=false", "-buildmode=c-shared", "-o", fixtureLibrary, "./testdata/native-auth")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build loopback auth fixture: %v: %s", err, output)
	}
	if percentage {
		buildPlugin := exec.CommandContext(buildCtx, filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-buildvcs=false", "-tags", "cpsintegration", "-buildmode=c-shared", "-o", filepath.Join(pluginDir, filepath.Base(library)), "../../cmd/cps-plugin")
		if output, err := buildPlugin.CombinedOutput(); err != nil {
			t.Fatalf("build synthetic-CA-only integration library: %v: %s", err, output)
		}
	}
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			http.Error(w, "external CONNECT disabled", 502)
			return
		}
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/messages") {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_fixture","type":"message","role":"assistant","content":[{"type":"text","text":"fixture response"}],"model":"claude-sonnet-4-6","stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1000,"output_tokens":100}}`)
	}))
	certFile := ""
	if percentage {
		upstream.Close()
		upstream, certFile = newPercentageProxy(t, &calls, root)
	}
	defer upstream.Close()
	s, e := ledger.Open(filepath.Join(dataDir, "ledger.db"))
	if e != nil {
		t.Fatal(e)
	}
	var percentStore *weekly.Store
	if percentage {
		percentStore, e = weekly.Open(filepath.Join(dataDir, "weekly.db"))
		if e != nil {
			t.Fatal(e)
		}
	}
	for _, name := range []string{"a", "b"} {
		email := "fixture-" + name + "@example.test"
		key, _, _ := accountKey(pluginapi.HostAuthFileEntry{Email: email})
		now := time.Now()
		if e = s.Observe(key, "Account "+name, now.Add(24*time.Hour), 5, nil, nil, now); e != nil {
			t.Fatal(e)
		}
		if e = s.ConfigureAccount(key, "", 50000, false, now); e != nil {
			t.Fatal(e)
		}
		credential := map[string]any{"type": "cps-local-fixture", "email": email, "account_uuid": "11111111-2222-4333-8444-555555555555", "organization_uuid": "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "expired": "2099-01-01T00:00:00Z", "last_refresh": now.Format(time.RFC3339), "base_url": upstream.URL, "proxy_url": upstream.URL}
		if percentage {
			credential["access_token"] = "fixture-" + name
			credential["fixture_api_key"] = "fixture-" + name
		}
		if percentStore != nil {
			if e = percentStore.Observe(key, now.Add(24*time.Hour), 5, now); e != nil {
				t.Fatal(e)
			}
		}
		raw, _ := json.Marshal(credential)
		if e = os.WriteFile(filepath.Join(authDir, "claude-"+name+".json"), raw, 0600); e != nil {
			t.Fatal(e)
		}
	}
	s.Close()
	if percentStore != nil {
		percentStore.Close()
	}
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	config := fmt.Sprintf("config-version: 8\nserver:\n  host: 127.0.0.1\n  port: %d\nmanagement:\n  secret-key: local-fixture-management\n  disable-control-panel: true\naccess:\n  api-keys: [local-fixture-client]\noauth:\n  auth-dir: %s\nrequests:\n  proxy-url: %s\nplugins:\n  enabled: true\n  dir: %s\n  configs:\n    claude-weekly-share:\n      enabled: true\n      priority: 100\n      data_dir: %s\n      request_reserve_usd: 0.005\n      prices:\n        claude-sonnet-4-6:\n          input: 3\n          output: 15\n          cache_read: 0.3\n          cache_write: 6\n", port, strconv.Quote(authDir), strconv.Quote(upstream.URL), strconv.Quote(pluginDir), strconv.Quote(dataDir))
	config = strings.Replace(config, "  configs:\n", "  configs:\n    cps-test-auth:\n      enabled: true\n", 1)
	config = strings.Replace(config, "      priority: 100\n", "      priority: 100\n      metering_mode: "+mode+"\n", 1)
	configPath := filepath.Join(root, "config.yaml")
	os.WriteFile(configPath, []byte(config), 0600)
	logPath := filepath.Join(root, "host.log")
	logs, e := os.Create(logPath)
	if e != nil {
		t.Fatal(e)
	}
	defer logs.Close()
	cmd := exec.Command(binary, "-config", configPath, "--local-model")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "HTTP_PROXY="+upstream.URL, "HTTPS_PROXY="+upstream.URL, "NO_PROXY=127.0.0.1,localhost")
	if certFile != "" {
		cmd.Env = append(cmd.Env, "SSL_CERT_FILE="+certFile, "CPS_TEST_CA_FILE="+certFile)
	}
	cmd.Stdout = logs
	cmd.Stderr = logs
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() {
		cmd.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			<-done
		}
		if t.Failed() {
			raw, _ := os.ReadFile(logPath)
			if len(raw) > 12000 {
				raw = append(append(raw[:4000:4000], []byte("\n...\n")...), raw[len(raw)-4000:]...)
			}
			t.Log(string(raw))
		}
	}()
	client := &http.Client{Timeout: 10 * time.Second}
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	var rosterHandles atomic.Int64
	status := func() ([]ledger.View, error) {
		req, _ := http.NewRequest("GET", origin+"/v0/management/plugins/"+ID+"/status", nil)
		req.Header.Set("Authorization", "Bearer local-fixture-management")
		res, e := client.Do(req)
		if e != nil {
			return nil, e
		}
		defer res.Body.Close()
		var data struct {
			Accounts      []ledger.View `json:"accounts"`
			RosterHandles int64         `json:"roster_handles"`
		}
		if e = json.NewDecoder(res.Body).Decode(&data); e != nil {
			return nil, e
		}
		rosterHandles.Store(data.RosterHandles)
		return data.Accounts, nil
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		v, e := status()
		if e == nil && len(v) == 2 && rosterHandles.Load() >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("host did not load seeded accounts", e)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The HTTP listener and auth roster can precede model publication during
	// startup; wait for the pinned fixture model before sending generation.
	for {
		q, _ := http.NewRequest("GET", origin+"/v1/models", nil)
		q.Header.Set("Authorization", "Bearer local-fixture-client")
		res, err := client.Do(q)
		found := false
		if err == nil {
			var listing struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			_ = json.NewDecoder(res.Body).Decode(&listing)
			res.Body.Close()
			for _, m := range listing.Data {
				if m.ID == "claude-sonnet-4-6" {
					found = true
				}
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture model was not published")
		}
		time.Sleep(100 * time.Millisecond)
	}
	attempts := 2
	if strict {
		attempts = 1
	}
	for i := 0; i < attempts; i++ {
		req, _ := http.NewRequest("POST", origin+"/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-6","max_tokens":100,"messages":[{"role":"user","content":"fixture"}]}`))
		req.Header.Set("Authorization", "Bearer local-fixture-client")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("anthropic-version", "2023-06-01")
		res, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if strict {
			if res.StatusCode == 200 || calls.Load() != 0 {
				t.Fatalf("unattributable official share reached upstream: HTTP %d, calls %d", res.StatusCode, calls.Load())
			}
			v, err := status()
			if err != nil || len(v) != 2 {
				t.Fatal("strict status unavailable", err)
			}
			for _, a := range v {
				if a.Reason != "official_share_attribution_unavailable" || a.Budget != 0 {
					t.Fatalf("fabricated official budget: %+v", a)
				}
			}
			return
		}
		if res.StatusCode != 200 {
			t.Fatalf("attempt %d: HTTP %d: %s", i, res.StatusCode, body)
		}
		wait := time.Now().Add(5 * time.Second)
		for {
			v, e := status()
			var count int64
			for _, a := range v {
				count += a.Usage.Requests
			}
			if e == nil && count == int64(i+1) {
				break
			}
			if time.Now().After(wait) {
				t.Fatalf("usage not settled %+v %v", v, e)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	req, _ := http.NewRequest("POST", origin+"/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-6","max_tokens":100,"messages":[{"role":"user","content":"must be blocked"}]}`))
	req.Header.Set("Authorization", "Bearer local-fixture-client")
	req.Header.Set("Content-Type", "application/json")
	res, e := client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	res.Body.Close()
	if res.StatusCode == 200 {
		t.Fatal("exhausted local budgets reached upstream")
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2", calls.Load())
	}
	v, e := status()
	if e != nil {
		t.Fatal(e)
	}
	for _, a := range v {
		if percentage {
			if a.LocalUsedPercent == nil || *a.LocalUsedPercent != 11 || a.Usage.Requests != 1 || a.Usage.Input != 1000 || a.Usage.Output != 100 {
				t.Fatalf("wrong official percentage delta: %+v", a)
			}
			continue
		}
		if a.Usage.Spent != 4500 || a.Usage.Requests != 1 {
			t.Fatalf("wrong real-host usage %+v", a)
		}
	}
}
