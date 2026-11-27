package main

import (
	"bytes"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMergePreservesExistingCredentialsPluginsAndBudget(t *testing.T) {
	raw := []byte("# keep this comment\nremote-management:\n  secret-key: fixture-only\nplugins:\n  enabled: true\n  dir: /fixture/plugins\n  configs:\n    other-plugin:\n      enabled: true\n    claude-weekly-share:\n      enabled: true\n      data_dir: /existing-ledger\n      request_reserve_usd: 1\n      prices:\n        claude-test:\n          input: 3\n")
	updated, enabled, err := mergeConfig(raw, "/fixture/plugins", "/new-ledger", false)
	if err != nil || !enabled {
		t.Fatal(enabled, err)
	}
	if !bytes.Contains(updated, []byte("# keep this comment")) {
		t.Fatal("comment lost")
	}
	var d map[string]any
	if err := yaml.Unmarshal(updated, &d); err != nil {
		t.Fatal(err)
	}
	if d["remote-management"].(map[string]any)["secret-key"] != "fixture-only" {
		t.Fatal("management key changed")
	}
	c := d["plugins"].(map[string]any)["configs"].(map[string]any)
	if c["other-plugin"].(map[string]any)["enabled"] != true {
		t.Fatal("other plugin changed")
	}
	p := c[pluginID].(map[string]any)
	if p["data_dir"] != "/existing-ledger" || p["request_reserve_usd"] != 1 || len(p["prices"].(map[string]any)) != 1 {
		t.Fatal("existing ledger or prices changed")
	}
	again, _, err := mergeConfig(updated, "/fixture/plugins", "/new-ledger", false)
	if err != nil || !bytes.Equal(updated, again) {
		t.Fatal("installation is not repeatable", err)
	}
}

func TestNewInstallationDoesNotActivateUnconfiguredBudgets(t *testing.T) {
	for _, enable := range []bool{false, true} {
		_, got, err := mergeConfig(nil, "/fixture/plugins", "/fixture/data", enable)
		if err != nil || got != enable {
			t.Fatal(got, err)
		}
	}
	for _, raw := range []string{"plugins: []", "a: 1\na: 2", "plugins:\n  dir: /different"} {
		if _, _, err := mergeConfig([]byte(raw), "/fixture/plugins", "/fixture/data", false); err == nil {
			t.Fatal("ambiguous or conflicting config accepted")
		}
	}
}
