package cost

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/motoki317/agtlog/internal/cachedir"
	"github.com/motoki317/agtlog/internal/logfile"
)

//go:embed data/litellm-pricing.json
var embeddedPricing []byte

//go:embed data/fallback-pricing.json
var embeddedFallbackPricing []byte

const (
	pricingCacheName = "pricing.json"
	pricingURL       = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"
	maxPricingBytes  = 64 << 20
	geminiProvider   = "gemini/"
)

var pricingProviderPrefixes = [...]string{"anthropic.", "anthropic/", "openai/", geminiProvider}

type runtimePricingOptions struct {
	ctx            context.Context
	cacheDir       string
	protectedRoots []string
	userPricing    Table
	offline        bool
	now            func() time.Time
	fetch          func(context.Context) ([]byte, error)
	start          func(func())
}

func EmbeddedTable(userPricing Table) (Table, error) {
	return pricingTable(embeddedPricing, userPricing)
}

func ReadUserPricing(path string) (Table, error) {
	data, err := readPricingFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("user pricing file %q: %w", path, err)
	}
	table, err := decodePricingTable(data, decodeUserPricing)
	if err != nil {
		return nil, fmt.Errorf("user pricing file %q: %w", path, err)
	}
	return table, nil
}

type PricingCache struct {
	Dir            string
	ProtectedRoots []string
}

// RuntimeTable can start a background fetch that replaces the cache file after
// RuntimeTable returns. The returned table does not change.
func RuntimeTable(cacheDir string, offline bool, userPricing Table) (Table, error) {
	return (PricingCache{Dir: cacheDir}).RuntimeTable(offline, userPricing)
}

func (cache PricingCache) RuntimeTable(offline bool, userPricing Table) (Table, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	return runtimeTable(runtimePricingOptions{
		cacheDir:       cache.Dir,
		protectedRoots: cache.ProtectedRoots,
		userPricing:    userPricing,
		offline:        offline,
		now:            time.Now,
		fetch:          func(ctx context.Context) ([]byte, error) { return fetchPricing(ctx, client) },
		start:          func(task func()) { go task() },
	})
}

func RefreshTable(ctx context.Context, cacheDir string, userPricing Table) (Table, error) {
	return (PricingCache{Dir: cacheDir}).RefreshTable(ctx, userPricing)
}

func (cache PricingCache) RefreshTable(ctx context.Context, userPricing Table) (Table, error) {
	client := &http.Client{}
	return refreshTable(runtimePricingOptions{
		ctx:            ctx,
		cacheDir:       cache.Dir,
		protectedRoots: cache.ProtectedRoots,
		userPricing:    userPricing,
		now:            time.Now,
		fetch:          func(ctx context.Context) ([]byte, error) { return fetchPricing(ctx, client) },
	})
}

func runtimeTable(options runtimePricingOptions) (Table, error) {
	cachePath := filepath.Join(options.cacheDir, pricingCacheName)
	var cached Table
	var group sync.WaitGroup
	if options.cacheDir != "" {
		group.Go(func() {
			if data, err := readPricingFile(cachePath); err == nil {
				cached, _ = runtimePricingTable(data)
			}
		})
	}
	table, err := decodePricingTable(embeddedPricing, decodeEmbeddedPricing)
	group.Wait()
	if err != nil {
		return nil, err
	}
	if options.cacheDir == "" {
		return addFallbackPricing(table, options.userPricing)
	}
	cacheValid := cached != nil
	maps.Copy(table, cached)
	if !options.offline && (!cacheValid || pricingCacheNeedsRefresh(cachePath, options.now())) {
		root, err := cachedir.OpenOrCreate(options.cacheDir, options.protectedRoots)
		if err != nil {
			return addFallbackPricing(table, options.userPricing)
		}
		options.start(func() {
			defer root.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			data, fetchErr := options.fetch(ctx)
			if fetchErr != nil {
				return
			}
			if _, parseErr := runtimePricingTable(data); parseErr != nil {
				return
			}
			_ = storePricingCache(ctx, root, data)
		})
	}
	return addFallbackPricing(table, options.userPricing)
}

func refreshTable(options runtimePricingOptions) (Table, error) {
	if options.cacheDir == "" {
		return nil, fmt.Errorf("pricing cache directory is empty")
	}
	table, err := decodePricingTable(embeddedPricing, decodeEmbeddedPricing)
	if err != nil {
		return nil, err
	}
	if err := options.ctx.Err(); err != nil {
		return nil, err
	}
	root, err := cachedir.OpenOrCreate(options.cacheDir, options.protectedRoots)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fetchCtx, cancel := context.WithTimeout(options.ctx, 30*time.Second)
	defer cancel()
	data, err := options.fetch(fetchCtx)
	if err != nil {
		return nil, err
	}
	fetched, err := runtimePricingTable(data)
	if err != nil {
		return nil, err
	}
	maps.Copy(table, fetched)
	table, err = addFallbackPricing(table, options.userPricing)
	if err != nil {
		return nil, err
	}
	if err := storePricingCache(fetchCtx, root, data); err != nil {
		return nil, err
	}
	return table, nil
}

func fetchPricing(ctx context.Context, client *http.Client) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, pricingURL, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("pricing response status %s", response.Status)
	}
	return readPricingResponse(response.Body, maxPricingBytes)
}

func readPricingResponse(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("pricing response exceeds %d bytes", limit)
	}
	return data, nil
}

func readPricingFile(path string) ([]byte, error) {
	file, opened, err := logfile.OpenRegularPath(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if opened.Size() > maxPricingBytes {
		return nil, fmt.Errorf("pricing file is not a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPricingBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPricingBytes {
		return nil, fmt.Errorf("pricing file exceeds %d bytes", maxPricingBytes)
	}
	return data, nil
}

func storePricingCache(ctx context.Context, root *os.Root, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	temporaryPath := ".pricing-" + rand.Text() + ".tmp"
	temporary, err := root.OpenFile(temporaryPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return root.Rename(temporaryPath, pricingCacheName)
}

func pricingTable(data []byte, userPricing Table) (Table, error) {
	table, err := decodePricingTable(data, decodeEmbeddedPricing)
	if err != nil {
		return nil, err
	}
	return addFallbackPricing(table, userPricing)
}

func addFallbackPricing(liteLLM, userPricing Table) (Table, error) {
	fallback, err := runtimePricingTable(embeddedFallbackPricing)
	if err != nil {
		return nil, fmt.Errorf("decode built-in fallback pricing: %w", err)
	}
	maps.DeleteFunc(fallback, func(name string, _ Pricing) bool {
		_, _, found := userPricing.Resolve(name)
		return found
	})
	maps.Copy(fallback, userPricing)
	maps.DeleteFunc(fallback, func(name string, _ Pricing) bool {
		_, _, found := liteLLM.Resolve(name)
		return found
	})
	maps.Copy(liteLLM, fallback)
	return liteLLM, nil
}

func runtimePricingTable(data []byte) (Table, error) {
	return decodePricingTable(data, decodeRuntimePricing)
}

type pricingDecodeMode int

const (
	decodeEmbeddedPricing pricingDecodeMode = iota
	decodeRuntimePricing
	decodeUserPricing
)

func decodePricingTable(data []byte, mode pricingDecodeMode) (Table, error) {
	strict := mode != decodeEmbeddedPricing
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	// The tables hold thousands of models, and every start waits for them.
	type decoded struct {
		name    string
		entry   json.RawMessage
		pricing Pricing
		priced  bool
		err     error
	}
	models := make([]decoded, 0, len(raw))
	for name, entry := range raw {
		// LiteLLM's sample_spec is a documentation template with
		// pricing-shaped keys, not a model.
		if name != "sample_spec" {
			models = append(models, decoded{name: name, entry: entry})
		}
	}
	var group sync.WaitGroup
	for part := range slices.Chunk(models, max(1, len(models)/runtime.GOMAXPROCS(0)+1)) {
		group.Go(func() {
			for i := range part {
				part[i].pricing, part[i].priced, part[i].err = decodePricing(part[i].name, part[i].entry, mode)
			}
		})
	}
	group.Wait()
	table := make(Table, len(models))
	for _, model := range models {
		if model.err != nil {
			return nil, model.err
		}
		if model.priced {
			table[model.name] = model.pricing
		}
	}
	if strict && len(table) == 0 {
		return nil, fmt.Errorf("pricing table has no token-priced models")
	}
	return table, nil
}

// decodePricing reports priced as false for an entry that the table leaves out.
func decodePricing(name string, entry json.RawMessage, mode pricingDecodeMode) (pricing Pricing, priced bool, err error) {
	strict := mode != decodeEmbeddedPricing
	invalid := func(what string) (Pricing, bool, error) {
		if strict {
			return Pricing{}, false, fmt.Errorf("invalid pricing %s %q", what, name)
		}
		return Pricing{}, false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(entry, &fields); err != nil || fields == nil {
		return invalid("entry")
	}
	inputRate, hasInput := fields["input_cost_per_token"]
	outputRate, hasOutput := fields["output_cost_per_token"]
	if mode == decodeUserPricing && (!hasInput || !hasOutput) {
		return Pricing{}, false, fmt.Errorf("pricing entry %q requires input_cost_per_token and output_cost_per_token", name)
	}
	if !hasInput && !hasOutput {
		return Pricing{}, false, nil
	}
	if hasInput && bytes.Equal(bytes.TrimSpace(inputRate), []byte("null")) ||
		hasOutput && bytes.Equal(bytes.TrimSpace(outputRate), []byte("null")) {
		return invalid("rates for")
	}
	if err := json.Unmarshal(entry, &pricing); err != nil {
		return invalid("rates for")
	}
	if pricing.Tiers, err = decodeTiers(fields); err != nil || !validPricing(pricing) {
		return invalid("rates for")
	}
	return pricing, true, nil
}

// decodeTiers reads LiteLLM's input_cost_per_token_above_<N>_tokens family.
// The input key defines a tier, and the other rates must spell the same <N>.
// Exact keys leave out variants with a further suffix, such as _priority,
// which price another service tier.
func decodeTiers(fields map[string]json.RawMessage) ([]PriceTier, error) {
	var tiers []PriceTier
	for key, raw := range fields {
		n, isInput := strings.CutPrefix(key, "input_cost_per_token_above_")
		n, isTokens := strings.CutSuffix(n, "_tokens")
		if !isInput || !isTokens {
			continue
		}
		threshold, valid := tierThreshold(n)
		if !valid {
			continue
		}
		var input *float64
		if err := json.Unmarshal(raw, &input); err != nil {
			return nil, err
		}
		if input == nil {
			continue
		}
		tier := PriceTier{Threshold: threshold, Input: *input}
		for prefix, rate := range map[string]**float64{
			"output_cost_per_token_above_":           &tier.Output,
			"cache_creation_input_token_cost_above_": &tier.CacheWrite,
			"cache_read_input_token_cost_above_":     &tier.CacheRead,
		} {
			if value, ok := fields[prefix+n+"_tokens"]; ok {
				if err := json.Unmarshal(value, rate); err != nil {
					return nil, err
				}
			}
		}
		tiers = append(tiers, tier)
	}
	slices.SortFunc(tiers, func(a, b PriceTier) int { return cmp.Compare(a.Threshold, b.Threshold) })
	// Two spellings of one threshold, such as 100k and 100000, would leave the
	// choice between their rates to map order.
	for index := 1; index < len(tiers); index++ {
		if tiers[index].Threshold == tiers[index-1].Threshold {
			return nil, fmt.Errorf("duplicate tier threshold %d", tiers[index].Threshold)
		}
	}
	return tiers, nil
}

// tierThreshold parses digits with an optional k for thousands. The 32-bit
// limit keeps N × 1000 inside int64.
func tierThreshold(n string) (int64, bool) {
	scale := uint64(1)
	if digits, ok := strings.CutSuffix(n, "k"); ok {
		n, scale = digits, 1000
	}
	value, err := strconv.ParseUint(n, 10, 32)
	return int64(value * scale), err == nil
}

func validPricing(pricing Pricing) bool {
	if !validRate(pricing.Input) || !validRate(pricing.Output) || !validRate(pricing.ProviderSpecificEntry.Fast) {
		return false
	}
	rates := []*float64{pricing.CacheWrite, pricing.CacheRead}
	for _, tier := range pricing.Tiers {
		rates = append(rates, &tier.Input, tier.Output, tier.CacheWrite, tier.CacheRead)
	}
	for _, rate := range rates {
		if rate != nil && !validRate(*rate) {
			return false
		}
	}
	return true
}

func validRate(rate float64) bool {
	return rate >= 0 && !math.IsInf(rate, 0) && !math.IsNaN(rate)
}

func pricingCacheNeedsRefresh(path string, now time.Time) bool {
	info, err := os.Stat(path)
	if err != nil {
		return true
	}
	age := now.Sub(info.ModTime())
	return age < 0 || age > 24*time.Hour
}

func (t Table) Resolve(modelName string) (string, Pricing, bool) {
	if pricing, ok := t[modelName]; ok {
		return modelName, pricing, true
	}
	for _, prefix := range pricingProviderPrefixes {
		if bare, found := strings.CutPrefix(modelName, prefix); found {
			modelName = bare
			if pricing, ok := t[modelName]; ok {
				return modelName, pricing, true
			}
			break
		}
	}
	for _, prefix := range pricingProviderPrefixes {
		candidate := prefix + modelName
		if pricing, ok := t[candidate]; ok {
			return candidate, pricing, true
		}
	}
	return "", Pricing{}, false
}

// ResolveCodex reports exact only for the logged model's own published rate. A
// rate from a base model or from defaultModel is an estimate.
func (t Table) ResolveCodex(modelName, defaultModel string) (key string, exact, ok bool) {
	if key, _, ok := t.Resolve(modelName); ok {
		return key, true, true
	}
	codexModelName := strings.TrimPrefix(modelName, "openai/")
	if strings.HasPrefix(codexModelName, "gpt-5") {
		for _, suffix := range []string{"-sol", "-terra", "-luna"} {
			if base, found := strings.CutSuffix(modelName, suffix); found {
				if key, _, ok := t.Resolve(base); ok {
					return key, false, true
				}
			}
		}
	}
	key, _, ok = t.Resolve(defaultModel)
	return key, false, ok
}

// ResolveAgy treats thinking levels as exact because they change token counts
// at the same rates. A shorter Gemini 4 model name supplies an estimate.
func (t Table) ResolveAgy(modelName string) (key string, exact, ok bool) {
	if key, _, ok := t.Resolve(modelName); ok {
		return key, true, true
	}
	for _, suffix := range []string{"-minimal", "-low", "-medium", "-high"} {
		if base, found := strings.CutSuffix(modelName, suffix); found {
			modelName = base
			if key, _, ok := t.Resolve(base); ok {
				return key, true, true
			}
			break
		}
	}

	modelName = strings.TrimPrefix(modelName, geminiProvider)
	const familyPrefix = "gemini-4-"
	if !strings.HasPrefix(modelName, familyPrefix) {
		return "", false, false
	}
	for {
		boundary := strings.LastIndexByte(modelName, '-')
		if boundary <= len(familyPrefix) {
			break
		}
		modelName = modelName[:boundary]
		if key, _, ok := t.Resolve(modelName); ok {
			return key, false, true
		}
	}
	return "", false, false
}
