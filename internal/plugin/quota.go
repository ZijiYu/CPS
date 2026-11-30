package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type window struct {
	Used  *float64   `json:"utilization"`
	Reset *time.Time `json:"resets_at"`
}
type quotaDoc struct {
	Weekly window `json:"seven_day"`
	Five   window `json:"five_hour"`
}
type credential struct {
	Entry pluginapi.HostAuthFileEntry
	Key   string
	Label string
}

// quotaError is a stable error code plus the provider's own wait hint, if any.
type quotaError struct {
	code string
	wait time.Duration
}

func (e *quotaError) Error() string { return e.code }

// retryAfter reads a Retry-After header: delay seconds or an HTTP date.
func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(min(seconds, 24*3600)) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

func accountKey(entry pluginapi.HostAuthFileEntry) (string, string, error) {
	// An email is stable across OAuth token refresh and duplicate credential files.
	email := strings.ToLower(strings.TrimSpace(entry.Email))
	if email == "" {
		return "", "", errors.New("account_identity_missing")
	}
	h := sha256.Sum256([]byte("claude:" + email))
	label := "Claude · " + hex.EncodeToString(h[:4])
	return hex.EncodeToString(h[:16]), label, nil
}
func parseQuota(raw []byte, now time.Time) (quotaDoc, error) {
	var q quotaDoc
	if json.Unmarshal(raw, &q) != nil {
		return q, errors.New("invalid_quota_json")
	}
	if q.Weekly.Used == nil || q.Weekly.Reset == nil || !validPercent(*q.Weekly.Used) || !q.Weekly.Reset.After(now) {
		return q, errors.New("weekly_quota_unconfirmed")
	}
	if q.Five.Used != nil && !validPercent(*q.Five.Used) {
		return q, errors.New("invalid_five_hour_quota")
	}
	return q, nil
}
func validPercent(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100 }

// fetchQuota has one fixed upstream origin and refuses redirects. It does not
// send inference requests, refresh OAuth tokens, or copy credentials to disk.
func fetchQuota(ctx context.Context, token, proxy string) (quotaDoc, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if err := configureQuotaTrust(transport); err != nil {
		return quotaDoc{}, errors.New("quota_tls_setup_error")
	}
	defer transport.CloseIdleConnections()
	if proxy != "" && proxy != "none" && proxy != "direct" {
		u, e := url.Parse(proxy)
		if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") {
			return quotaDoc{}, errors.New("invalid_account_proxy")
		}
		transport.Proxy = http.ProxyURL(u)
	} else if proxy == "none" || proxy == "direct" {
		transport.Proxy = nil
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.anthropic.com/api/oauth/usage", nil)
	if e != nil {
		return quotaDoc{}, errors.New("quota_request_failed")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	res, e := client.Do(req)
	if e != nil {
		return quotaDoc{}, errors.New("quota_network_error")
	}
	defer res.Body.Close()
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return quotaDoc{}, errors.New("oauth_reauthentication_required")
	}
	if res.StatusCode == 429 {
		return quotaDoc{}, &quotaError{"quota_endpoint_rate_limited", retryAfter(res.Header.Get("Retry-After"), time.Now())}
	}
	if res.StatusCode != 200 {
		return quotaDoc{}, errors.New("quota_endpoint_unavailable")
	}
	raw, e := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if e != nil {
		return quotaDoc{}, errors.New("quota_read_failed")
	}
	return parseQuota(raw, time.Now())
}
