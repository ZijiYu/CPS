package plugin

import (
	"errors"
	"math"
	"math/big"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/ZijiYu/CPS/internal/ledger"
	"gopkg.in/yaml.v3"
)

const ID = "claude-weekly-share"

var Version = "0.1.0"

type Price struct {
	Input      float64 `yaml:"input" json:"input"`
	Output     float64 `yaml:"output" json:"output"`
	CacheRead  float64 `yaml:"cache_read" json:"cache_read"`
	CacheWrite float64 `yaml:"cache_write" json:"cache_write"`
}
type Config struct {
	DataDir               string           `yaml:"data_dir" json:"-"`
	PollInterval          string           `yaml:"poll_interval" json:"poll_interval"`
	MaxQuotaAge           string           `yaml:"max_quota_age" json:"max_quota_age"`
	RequestReserveUSD     float64          `yaml:"request_reserve_usd" json:"request_reserve_usd"`
	MaxInflightPerAccount int              `yaml:"max_inflight_per_account" json:"max_inflight_per_account"`
	Prices                map[string]Price `yaml:"prices" json:"prices"`
	PollEvery             time.Duration    `yaml:"-" json:"-"`
	MaxAge                time.Duration    `yaml:"-" json:"-"`
	Reserve               int64            `yaml:"-" json:"-"`
}

func ParseConfig(raw []byte) (Config, error) {
	c := Config{DataDir: "plugins/data/claude-weekly-share", PollInterval: "5m", MaxQuotaAge: "15m", RequestReserveUSD: 0.5, MaxInflightPerAccount: 1, Prices: map[string]Price{}}
	if e := yaml.Unmarshal(raw, &c); e != nil {
		return c, errors.New("invalid_plugin_config")
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return c, errors.New("data_dir_required")
	}
	var e error
	c.PollEvery, e = time.ParseDuration(c.PollInterval)
	if e != nil || c.PollEvery < time.Minute || c.PollEvery > time.Hour {
		return c, errors.New("poll_interval_must_be_1m_to_1h")
	}
	c.MaxAge, e = time.ParseDuration(c.MaxQuotaAge)
	if e != nil || c.MaxAge < c.PollEvery || c.MaxAge > 24*time.Hour {
		return c, errors.New("invalid_max_quota_age")
	}
	c.Reserve, e = Money(c.RequestReserveUSD)
	if e != nil || c.Reserve == 0 {
		return c, errors.New("request_reserve_usd_required")
	}
	if c.MaxInflightPerAccount < 1 || c.MaxInflightPerAccount > 32 {
		return c, errors.New("invalid_max_inflight_per_account")
	}
	for pattern, p := range c.Prices {
		if _, e = path.Match(pattern, "test"); e != nil {
			return c, errors.New("invalid_price_pattern")
		}
		if _, e = p.Rates(); e != nil {
			return c, e
		}
	}
	return c, nil
}
func Money(v float64) (int64, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1_000_000 {
		return 0, errors.New("invalid_money")
	}
	return int64(math.Round(v * 1_000_000)), nil
}
func (p Price) Rates() ([4]int64, error) {
	var rates [4]int64
	for i, n := range []float64{p.Input, p.Output, p.CacheRead, p.CacheWrite} {
		v, e := Money(n)
		if e != nil || v <= 0 {
			return rates, errors.New("all_four_model_prices_must_be_positive")
		}
		rates[i] = v
	}
	return rates, nil
}
func (c Config) PriceFor(model string) ([4]int64, error) {
	keys := make([]string, 0, len(c.Prices))
	for k := range c.Prices {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) == len(keys[j]) {
			return keys[i] < keys[j]
		}
		return len(keys[i]) > len(keys[j])
	})
	if p, ok := c.Prices[model]; ok {
		return p.Rates()
	}
	for _, k := range keys {
		if ok, _ := path.Match(k, model); ok {
			return c.Prices[k].Rates()
		}
	}
	return [4]int64{}, errors.New("model_price_missing")
}
func Cost(rates [4]int64, t ledger.Tokens) (int64, error) {
	var total big.Int
	for i, n := range []int64{t.Input, t.Output, t.Read, t.Write} {
		if n < 0 || n > 1_000_000_000 || rates[i] <= 0 {
			return 0, errors.New("invalid_token_usage")
		}
		var part big.Int
		part.Mul(big.NewInt(n), big.NewInt(rates[i]))
		total.Add(&total, &part)
	}
	total.Add(&total, big.NewInt(999_999))
	total.Quo(&total, big.NewInt(1_000_000))
	if !total.IsInt64() {
		return 0, errors.New("usage_overflow")
	}
	return total.Int64(), nil
}
