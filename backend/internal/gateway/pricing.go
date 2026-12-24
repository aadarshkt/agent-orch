package gateway

// Cost of a model call. BUILD_GUIDE step 7.

import (
	_ "embed"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shopspring/decimal"
	"gopkg.in/yaml.v3"

	"github.com/aadarshkt/agent-orch/backend/internal/offpeak"
)

// Price is one model's price in USD per million tokens.
type Price struct {
	Input      float64  `yaml:"input"`
	Output     float64  `yaml:"output"`
	CacheRead  *float64 `yaml:"cache_read"`
	CacheWrite *float64 `yaml:"cache_write"`
	// Peak, when set, is the price during Command Code's DeepSeek peak
	// hours (package offpeak).
	Peak *Price `yaml:"peak"`
}

// PriceTable maps provider -> model -> price.
type PriceTable map[string]map[string]Price

//go:embed pricing.yaml
var defaultPricing []byte

var prices atomic.Pointer[PriceTable]

func init() {
	table, err := ParsePrices(defaultPricing)
	if err != nil {
		panic("embedded pricing.yaml: " + err.Error())
	}
	prices.Store(&table)
}

// ParsePrices reads a price table in the pricing.yaml format.
func ParsePrices(data []byte) (PriceTable, error) {
	var table PriceTable
	if err := yaml.Unmarshal(data, &table); err != nil {
		return nil, err
	}
	for provider, models := range table {
		for model, p := range models {
			if p.Input < 0 || p.Output < 0 {
				return nil, fmt.Errorf("%s/%s: negative price", provider, model)
			}
			if p.Peak != nil && (p.Peak.Input < 0 || p.Peak.Output < 0 || p.Peak.Peak != nil) {
				return nil, fmt.Errorf("%s/%s: bad peak price", provider, model)
			}
		}
	}
	return table, nil
}

// LoadPricesFromEnv replaces the embedded table with PRICING_FILE when set.
func LoadPricesFromEnv() error {
	path := os.Getenv("PRICING_FILE")
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("PRICING_FILE: %w", err)
	}
	table, err := ParsePrices(data)
	if err != nil {
		return fmt.Errorf("PRICING_FILE %s: %w", path, err)
	}
	SetPrices(table)
	return nil
}

// SetPrices replaces the price table (safe while calls are being costed).
func SetPrices(table PriceTable) { prices.Store(&table) }

// LookupPrice finds a model's price. A provider's own entry wins; a free
// tier's model is priced at 0; an OpenRouter "vendor/model" id falls back to
// the vendor's first-party price.
func LookupPrice(provider, model string) (Price, bool) {
	table := *prices.Load()
	if p, ok := table[provider][model]; ok {
		return p, true
	}
	// Self-hosted models cost nothing per token (the hardware is yours),
	// unless pricing.yaml lists one under local: to track an internal rate.
	if provider == LocalProvider {
		return Price{}, true
	}
	// Free tiers mark their model ids: OpenRouter and Command Code with
	// ":free", OpenCode Zen with "-free". They cost nothing.
	if strings.HasSuffix(model, ":free") || (provider == "opencode" && strings.HasSuffix(model, "-free")) {
		return Price{}, true
	}
	if vendor, name, ok := strings.Cut(model, "/"); ok && provider == "openrouter" {
		if p, ok := table[vendor][name]; ok {
			return p, true
		}
		// OpenRouter spells Claude versions with dots: claude-opus-4.8.
		if p, ok := table[vendor][strings.ReplaceAll(name, ".", "-")]; ok {
			return p, true
		}
	}
	return Price{}, false
}

// CostUSD is the USD cost of one call, from a per-model price table (USD per
// million tokens). inputTokens are uncached input tokens and
// cachedInputTokens are input tokens read from the cache.
//
// Unknown model: zero, and the caller flags the record (Priced); an unpriced
// model must not break a running trial.
func CostUSD(provider, model string, inputTokens, outputTokens, cachedInputTokens int) decimal.Decimal {
	return Cost(provider, model, Usage{Input: inputTokens, Output: outputTokens, CacheRead: cachedInputTokens})
}

// Usage is one call's token counts, split the way prices are.
type Usage struct {
	Input      int // uncached input
	Output     int
	CacheRead  int
	CacheWrite int
}

// Total input tokens, cached or not.
func (u Usage) TotalInput() int { return u.Input + u.CacheRead + u.CacheWrite }

// Cost prices a call's usage made now; zero for an unknown model.
func Cost(provider, model string, u Usage) decimal.Decimal {
	return CostAt(provider, model, u, time.Now())
}

// CostAt prices a call's usage made at t: a model with peak prices costs
// those during peak hours.
func CostAt(provider, model string, u Usage, t time.Time) decimal.Decimal {
	p, ok := LookupPrice(provider, model)
	if !ok {
		return decimal.Zero
	}
	if p.Peak != nil && offpeak.InPeak(t) {
		p = *p.Peak
	}
	cacheRead := p.Input * 0.1
	if p.CacheRead != nil {
		cacheRead = *p.CacheRead
	}
	cacheWrite := p.Input * 1.25
	if p.CacheWrite != nil {
		cacheWrite = *p.CacheWrite
	}
	perMillion := decimal.NewFromInt(1_000_000)
	term := func(tokens int, price float64) decimal.Decimal {
		return decimal.NewFromInt(int64(tokens)).Mul(decimal.NewFromFloat(price)).Div(perMillion)
	}
	return term(u.Input, p.Input).
		Add(term(u.Output, p.Output)).
		Add(term(u.CacheRead, cacheRead)).
		Add(term(u.CacheWrite, cacheWrite)).
		Round(6)
}
