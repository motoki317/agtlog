package cost

import (
	"cmp"
	"slices"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
)

type Pricing struct {
	Input      float64  `json:"input_cost_per_token"`
	Output     float64  `json:"output_cost_per_token"`
	CacheWrite *float64 `json:"cache_creation_input_token_cost"`
	CacheRead  *float64 `json:"cache_read_input_token_cost"`
	// Tiers ascend by Threshold. decodePricingTable builds them from the raw
	// keys, because LiteLLM spells each threshold into the key name.
	Tiers                 []PriceTier `json:"-"`
	ProviderSpecificEntry struct {
		Fast float64 `json:"fast"`
	} `json:"provider_specific_entry"`
}

// PriceTier is a context-length rate card. A nil rate keeps the base rate.
type PriceTier struct {
	// Threshold is exclusive: the tier applies when Usage.PromptTokens() exceeds it.
	Threshold  int64
	Input      float64
	Output     *float64
	CacheWrite *float64
	CacheRead  *float64
}

type Table map[string]Pricing

type Calculator struct {
	table Table
}

func NewCalculator(table Table) Calculator {
	return Calculator{table: table}
}

type requestPricer func(usage model.Usage, tiered bool) (model.Cost, model.CostBreakdown, bool)

func (c Calculator) ApplySession(session *model.Session) {
	applySession(session, c.priceRequest)
}

func (c Calculator) ApplySessionCodex(session *model.Session, defaultModel string) {
	applySession(session, func(usage model.Usage, tiered bool) (model.Cost, model.CostBreakdown, bool) {
		return c.priceCodexRequest(usage, defaultModel, tiered)
	})
}

// ApplySessionAgy rebuilds prices from the request ledger and keeps the logged
// model names, including their thinking levels, in the session.
func (c Calculator) ApplySessionAgy(session *model.Session) {
	applySession(session, c.priceAgyRequest)
}

// PriceRequest reports whether the table has a rate. The breakdown ignores
// CostUSD, so its rate-based total can differ from the cost.
func (c Calculator) PriceRequest(usage model.Usage) (model.Cost, model.CostBreakdown, bool) {
	return c.priceRequest(usage, true)
}

func (c Calculator) PriceCodexRequest(usage model.Usage, defaultModel string) (model.Cost, model.CostBreakdown, bool) {
	return c.priceCodexRequest(usage, defaultModel, true)
}

func (c Calculator) PriceAgyRequest(usage model.Usage) (model.Cost, model.CostBreakdown, bool) {
	return c.priceAgyRequest(usage, true)
}

func (c Calculator) priceRequest(usage model.Usage, tiered bool) (model.Cost, model.CostBreakdown, bool) {
	var calculated model.Cost
	var breakdown model.CostBreakdown
	card, priced := c.card(usage, tiered)
	if priced {
		calculated.USD, breakdown = card.cost(usage), card.breakdown(usage)
	} else {
		calculated.MissingPricingModels = []string{usage.Model}
	}
	if usage.CostUSD != nil {
		calculated = model.Cost{USD: *usage.CostUSD}
	}
	return calculated, breakdown, priced
}

func (c Calculator) priceCodexRequest(usage model.Usage, defaultModel string, tiered bool) (model.Cost, model.CostBreakdown, bool) {
	pricingModel, exact, ok := c.table.ResolveCodex(usage.Model, defaultModel)
	if !ok {
		return model.Cost{Estimated: true, MissingPricingModels: []string{usage.Model}}, model.CostBreakdown{}, false
	}
	return c.priceAs(pricingModel, exact, usage, tiered)
}

func (c Calculator) priceAgyRequest(usage model.Usage, tiered bool) (model.Cost, model.CostBreakdown, bool) {
	pricingModel, exact, ok := c.table.ResolveAgy(usage.Model)
	if !ok {
		return model.Cost{MissingPricingModels: []string{usage.Model}}, model.CostBreakdown{}, false
	}
	return c.priceAs(pricingModel, exact, usage, tiered)
}

func (c Calculator) priceAs(pricingModel string, exact bool, usage model.Usage, tiered bool) (model.Cost, model.CostBreakdown, bool) {
	loggedModel := usage.Model
	usage.Model = pricingModel
	calculated, breakdown, priced := c.priceRequest(usage, tiered)
	if !exact {
		calculated.Estimated = true
		calculated.EstimatedRates = []model.EstimatedRate{{Model: loggedModel, PricingModel: pricingModel}}
	}
	return calculated, breakdown, priced
}

func applySession(session *model.Session, price requestPricer) {
	if session == nil {
		return
	}
	for _, subagent := range session.Subagents {
		applySession(subagent, price)
	}

	session.Cost = model.Cost{}
	session.ModelCosts = nil
	session.ModelCostBreakdowns = nil
	for index := range session.Requests {
		request := &session.Requests[index]
		// A negative offset marks an aggregate ledger entry. It sums many requests,
		// so its size says nothing about the prompt size that selects a tier.
		tiered := request.Offset >= 0
		calculated, breakdown, priced := price(request.Usage, tiered)
		request.USD = calculated.USD
		if session.ModelCosts == nil {
			session.ModelCosts = make(map[string]float64)
		}
		session.ModelCosts[request.Usage.Model] += calculated.USD
		if priced {
			if session.ModelCostBreakdowns == nil {
				session.ModelCostBreakdowns = make(map[string]model.CostBreakdown)
			}
			current := session.ModelCostBreakdowns[request.Usage.Model]
			session.ModelCostBreakdowns[request.Usage.Model] = current.Add(breakdown)
		}
		session.Cost.USD += calculated.USD
		session.Cost.Estimated = session.Cost.Estimated || calculated.Estimated
		for _, rate := range calculated.EstimatedRates {
			if !slices.Contains(session.Cost.EstimatedRates, rate) {
				session.Cost.EstimatedRates = append(session.Cost.EstimatedRates, rate)
			}
		}
		for _, name := range calculated.MissingPricingModels {
			if !slices.Contains(session.Cost.MissingPricingModels, name) {
				session.Cost.MissingPricingModels = append(session.Cost.MissingPricingModels, name)
			}
		}
	}
	if session.Group {
		for _, subagent := range session.Subagents {
			for name, childCost := range subagent.ModelCosts {
				if session.ModelCosts == nil {
					session.ModelCosts = make(map[string]float64)
				}
				session.ModelCosts[name] += childCost
			}
		}
	}
}

func (c Calculator) resolvePricing(usage model.Usage) (Pricing, bool) {
	modelName := usage.Model
	if usage.Speed == "fast" && !strings.HasSuffix(modelName, "-fast") {
		modelName += "-fast"
	}
	_, pricing, ok := c.table.Resolve(modelName)
	if !ok && usage.Speed == "fast" {
		_, pricing, ok = c.table.Resolve(usage.Model)
	}
	return pricing, ok
}

type rateCard struct {
	input, output, cacheWrite5m, cacheWrite1h, cacheRead float64

	multiplier     float64
	aboveThreshold bool
}

// card is the one place that selects the rates for a usage record, so its cost
// and its breakdown read the same rates.
func (c Calculator) card(usage model.Usage, tiered bool) (rateCard, bool) {
	pricing, ok := c.resolvePricing(usage)
	if !ok {
		return rateCard{}, false
	}
	card := rateCard{
		input:        pricing.Input,
		output:       pricing.Output,
		cacheWrite5m: rateOr(pricing.CacheWrite, pricing.Input*1.25),
		cacheRead:    rateOr(pricing.CacheRead, pricing.Input*0.1),
		multiplier:   1,
	}
	// As in LiteLLM, a category that the tier leaves out keeps its base rate. The
	// 1-hour write has no rate of its own: it costs twice the selected input rate.
	if tiered {
		if tier, above := pricing.tier(usage.PromptTokens()); above {
			card.input = tier.Input
			card.output = rateOr(tier.Output, card.output)
			card.cacheWrite5m = rateOr(tier.CacheWrite, card.cacheWrite5m)
			card.cacheRead = rateOr(tier.CacheRead, card.cacheRead)
			card.aboveThreshold = true
		}
	}
	card.cacheWrite1h = card.input * 2
	if usage.Speed == "fast" && pricing.ProviderSpecificEntry.Fast != 0 {
		card.multiplier = pricing.ProviderSpecificEntry.Fast
	}
	return card, true
}

// Find the highest threshold strictly below the prompt size. Fetched tables can have
// any number of tiers, so binary search bounds the per-request lookup.
func (p Pricing) tier(promptTokens int64) (PriceTier, bool) {
	index, _ := slices.BinarySearchFunc(p.Tiers, promptTokens, func(tier PriceTier, tokens int64) int {
		return cmp.Compare(tier.Threshold, tokens)
	})
	if index == 0 {
		return PriceTier{}, false
	}
	return p.Tiers[index-1], true
}

func rateOr(rate *float64, fallback float64) float64 {
	if rate == nil {
		return fallback
	}
	return *rate
}

func (c rateCard) cost(usage model.Usage) float64 {
	// Each conversion rounds its product, which keeps arm64 from fusing it into
	// the sum. A cost then has the same bits on every platform.
	usd := float64(float64(usage.WithUncachedInput().InputTokens)*c.input) +
		float64(float64(usage.OutputTokens)*c.output) +
		float64(float64(usage.CacheCreation5mTokens)*c.cacheWrite5m) +
		float64(float64(usage.CacheReadTokens)*c.cacheRead) +
		float64(float64(usage.CacheCreation1hTokens)*c.cacheWrite1h)
	return usd * c.multiplier
}

func (c rateCard) breakdown(usage model.Usage) model.CostBreakdown {
	return model.CostBreakdown{
		Input:      c.buckets(usage.WithUncachedInput().InputTokens, c.input),
		Output:     c.buckets(usage.OutputTokens, c.output),
		CacheWrite: c.buckets(usage.CacheCreation5mTokens, c.cacheWrite5m).Add(c.buckets(usage.CacheCreation1hTokens, c.cacheWrite1h)),
		CacheRead:  c.buckets(usage.CacheReadTokens, c.cacheRead),
	}
}

func (c rateCard) buckets(tokens int64, rate float64) model.CostBuckets {
	if tokens <= 0 {
		return nil
	}
	return model.CostBuckets{{RatePerToken: rate * c.multiplier, Tokens: tokens, AboveThreshold: c.aboveThreshold}}
}
