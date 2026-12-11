package cost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/cachedir"
	"github.com/motoki317/agtlog/internal/model"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestEmbeddedTableContainsSupportedModels(t *testing.T) {
	table, err := EmbeddedTable(nil)
	if err != nil {
		t.Fatalf("EmbeddedTable(nil) error = %v", err)
	}

	models := []string{
		"claude-opus-4-8", "claude-opus-5-5", "claude-fable-5", "claude-fable-5-1", "claude-sonnet-5", "claude-sonnet-5-5",
		"claude-haiku-5-5", "gpt-5.6", "gpt-5.6-sol", "gpt-6-astra",
		"gemini/gemini-4-hydrogen",
		// The Codex parser prices a model without its own entry as gpt-5.
		"gpt-5",
	}
	for _, name := range models {
		if _, ok := table[name]; !ok {
			t.Errorf("EmbeddedTable(nil) missing %q", name)
		}
	}
}

func TestPricingTableGeminiFallback(t *testing.T) {
	table, err := pricingTable([]byte(`{}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	var metadata map[string]struct {
		Provider string `json:"litellm_provider"`
		Mode     string `json:"mode"`
	}
	if err := json.Unmarshal(embeddedFallbackPricing, &metadata); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		key     string
		pricing Pricing
		cost    float64
	}{
		{"gemini/gemini-4-carbon", Pricing{Input: 4e-6, Output: 20e-6, CacheRead: new(2e-7)}, 24.20},
		{"gemini/gemini-4-argon", Pricing{Input: 4e-6, Output: 20e-6, CacheRead: new(2e-7)}, 24.20},
		{"gemini/gemini-4-neon", Pricing{Input: 3e-6, Output: 15e-6, CacheRead: new(1.5e-7)}, 18.15},
		{"gemini/gemini-4-hydrogen", Pricing{Input: 1.5e-6, Output: 7.5e-6, CacheRead: new(7.5e-8)}, 9.075},
	} {
		t.Run(test.key, func(t *testing.T) {
			if entry := metadata[test.key]; entry.Provider != "gemini" || entry.Mode != "chat" {
				t.Fatalf("LiteLLM metadata = %+v, want provider gemini and mode chat", entry)
			}
			if got, ok := table[test.key]; !ok || !reflect.DeepEqual(got, test.pricing) {
				t.Fatalf("pricing = %+v, present = %v, want %+v", got, ok, test.pricing)
			}
			got := NewCalculator(table).Calculate(model.Usage{
				Model: test.key, InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheReadTokens: 1_000_000,
			})
			if math.Abs(got.USD-test.cost) > 1e-9 || got.Estimated || len(got.MissingPricingModels) != 0 {
				t.Fatalf("cost = %+v, want %v with exact pricing", got, test.cost)
			}
		})
	}
}

func TestPricingTablePrefersLiteLLMOverGeminiFallback(t *testing.T) {
	table, err := pricingTable([]byte(`{"gemini/gemini-4-hydrogen":{"input_cost_per_token":0}}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := table["gemini/gemini-4-hydrogen"]; !ok || !reflect.DeepEqual(got, Pricing{}) {
		t.Fatalf("LiteLLM pricing = %+v, present = %v, want zero rate with no fallback fields", got, ok)
	}
}

func TestUserPricingJoinsFallbackLayer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fallback-pricing.json")
	userFile := `{
		"gemini/gemini-4-hydrogen":{"input_cost_per_token":0.125,"output_cost_per_token":0},
		"gemini/gemini-4-carbon":{"input_cost_per_token":0.25,"output_cost_per_token":0},
		"orchard-model":{"input_cost_per_token":0.5,"output_cost_per_token":0}
	}`
	if err := os.WriteFile(path, []byte(userFile), 0o600); err != nil {
		t.Fatal(err)
	}
	userPricing, err := ReadUserPricing(path)
	if err != nil {
		t.Fatal(err)
	}
	table, err := pricingTable([]byte(`{"gemini/gemini-4-carbon":{"input_cost_per_token":0}}`), userPricing)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range (Table{
		"gemini/gemini-4-hydrogen": {Input: 0.125},
		"gemini/gemini-4-carbon":   {},
		"orchard-model":            {Input: 0.5},
	}) {
		if got, ok := table[name]; !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("pricing for %s = %+v, present = %v, want %+v", name, got, ok, want)
		}
	}
	if _, ok := table["gemini/gemini-4-neon"]; !ok {
		t.Fatal("user pricing removed an unrelated built-in fallback")
	}
}

func TestReadUserPricingRejectsInvalidOrUnreadableFiles(t *testing.T) {
	for _, test := range []struct {
		name, payload string
	}{
		{"malformed JSON", `{"orchard-model":`},
		{"invalid rate", `{"orchard-model":{"input_cost_per_token":1},"bad-rate":{"output_cost_per_token":null}}`},
		{"no token prices", `{}`},
		{"misspelled output", `{"orchard-model":{"input_cost_per_token":1,"output_cost_per_tokens":2}}`},
		{"missing input", `{"orchard-model":{"output_cost_per_token":2}}`},
		{"metadata-only entry", `{"orchard-model":{"input_cost_per_token":1,"output_cost_per_token":0},"other":{"mode":"chat"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "fallback-pricing.json")
			if err := os.WriteFile(path, []byte(test.payload), 0o600); err != nil {
				t.Fatal(err)
			}
			if table, err := ReadUserPricing(path); table != nil || err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("ReadUserPricing() = %v, %v, want error naming %s", table, err, path)
			}
		})
	}
	t.Run("directory", func(t *testing.T) {
		path := t.TempDir()
		if table, err := ReadUserPricing(path); table != nil || err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("ReadUserPricing() = %v, %v, want read error naming %s", table, err, path)
		}
	})
}

func TestEmbeddedTableDecodesHaiku100KTier(t *testing.T) {
	table, err := EmbeddedTable(nil)
	if err != nil {
		t.Fatalf("EmbeddedTable(nil) error = %v", err)
	}

	want := []PriceTier{{Threshold: 100_000, Input: 5e-7, Output: new(2.5e-6), CacheWrite: new(6.25e-7), CacheRead: new(5e-8)}}
	if got := table["claude-haiku-5-5"].Tiers; !reflect.DeepEqual(got, want) {
		t.Fatalf("claude-haiku-5-5 Tiers = %s, want %s", tiersJSON(t, got), tiersJSON(t, want))
	}
}

// The calculator ignores LiteLLM's _above_1hr keys because each equals twice
// the input rate with the same suffix, within 0.1%: some databricks/ entries
// carry rounding noise. A snapshot that breaks this needs the calculator to read
// them instead.
func TestEmbeddedOneHourCacheWriteRatesAreTwiceInput(t *testing.T) {
	var entries map[string]map[string]any
	if err := json.Unmarshal(embeddedPricing, &entries); err != nil {
		t.Fatalf("decode embedded pricing: %v", err)
	}
	for model, fields := range entries {
		for key, value := range fields {
			suffix, isOneHour := strings.CutPrefix(key, "cache_creation_input_token_cost_above_1hr")
			if !isOneHour {
				continue
			}
			inputKey := "input_cost_per_token" + suffix
			rate, isRate := value.(float64)
			input, hasInput := fields[inputKey].(float64)
			if !isRate || !hasInput || math.Abs(rate-2*input) > 1e-3*rate {
				t.Errorf("%s: %s = %v, want 2 × %s (%v)", model, key, value, inputKey, fields[inputKey])
			}
		}
	}
}

func TestRuntimePricingTableAcceptsEmbeddedSnapshot(t *testing.T) {
	table, err := runtimePricingTable(embeddedPricing)
	if err != nil {
		t.Fatalf("runtimePricingTable(embeddedPricing) error = %v", err)
	}
	if got := len(table); got < 1_000 {
		t.Fatalf("runtimePricingTable(embeddedPricing) models = %d, want at least 1000", got)
	}
}

func TestRuntimeTableOverlaysCachedModels(t *testing.T) {
	cacheDir := t.TempDir()
	cache := `{"claude-opus-4-8":{"input_cost_per_token":42},"gemini/gemini-4-hydrogen":{"input_cost_per_token":0}}`
	if err := os.WriteFile(filepath.Join(cacheDir, "pricing.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}

	table, err := RuntimeTable(cacheDir, true, Table{
		"gemini/gemini-4-hydrogen": {Input: 0.125},
		"orchard-model":            {Input: 0.25},
	})
	if err != nil {
		t.Fatalf("RuntimeTable() error = %v", err)
	}
	if got := table["claude-opus-4-8"].Input; got != 42 {
		t.Fatalf("cached input rate = %v, want 42", got)
	}
	if _, ok := table["gpt-5.6"]; !ok {
		t.Fatal("embedded-only gpt-5.6 pricing was removed by overlay")
	}
	if _, ok := table["gemini/gemini-4-neon"]; !ok {
		t.Fatal("cached overlay removed Gemini 4 Neon pricing")
	}
	if got, ok := table["gemini/gemini-4-hydrogen"]; !ok || !reflect.DeepEqual(got, Pricing{}) {
		t.Fatalf("cached pricing = %+v, present = %v, want zero rate with no fallback fields", got, ok)
	}
	if got := table["orchard-model"].Input; got != 0.25 {
		t.Fatalf("user pricing = %v, want 0.25", got)
	}
}

func TestRefreshTableOverlaysFetchedModelsAndStoresPayload(t *testing.T) {
	cacheDir := t.TempDir()
	payload := []byte(`{"runtime-model":{"input_cost_per_token":7},"gemini/gemini-4-carbon":{"input_cost_per_token":0.125}}`)

	table, err := refreshTable(runtimePricingOptions{
		ctx:      context.Background(),
		cacheDir: cacheDir,
		userPricing: Table{
			"gemini/gemini-4-carbon": {Input: 0.25},
			"orchard-model":          {Input: 0.5},
		},
		fetch: func(context.Context) ([]byte, error) {
			return payload, nil
		},
	})
	if err != nil {
		t.Fatalf("refreshTable() error = %v", err)
	}
	if got := table["runtime-model"].Input; got != 7 {
		t.Fatalf("runtime model input rate = %v, want 7", got)
	}
	if _, ok := table["gpt-5.6"]; !ok {
		t.Fatal("embedded-only gpt-5.6 pricing was removed by overlay")
	}
	if _, ok := table["gemini/gemini-4-neon"]; !ok {
		t.Fatal("fetched overlay removed Gemini 4 Neon pricing")
	}
	if got := table["gemini/gemini-4-carbon"]; !reflect.DeepEqual(got, Pricing{Input: 0.125}) {
		t.Fatalf("fetched pricing = %+v, want input rate 0.125 with no fallback fields", got)
	}
	if got := table["orchard-model"].Input; got != 0.5 {
		t.Fatalf("user pricing = %v, want 0.5", got)
	}
	cached, err := os.ReadFile(filepath.Join(cacheDir, pricingCacheName))
	if err != nil {
		t.Fatalf("read refreshed cache: %v", err)
	}
	if !bytes.Equal(cached, payload) {
		t.Fatalf("cached pricing = %q, want %q", cached, payload)
	}
}

func TestRefreshTableRejectsEmptyCacheDirectory(t *testing.T) {
	if _, err := RefreshTable(context.Background(), "", nil); err == nil {
		t.Fatal("RefreshTable() error = nil, want empty cache directory error")
	}
}

func TestRefreshTableRejectsEmptyCacheDirectoryBeforeFetch(t *testing.T) {
	fetches := 0

	_, err := refreshTable(runtimePricingOptions{
		ctx: context.Background(),
		fetch: func(context.Context) ([]byte, error) {
			fetches++
			return []byte(`{"runtime-model":{"input_cost_per_token":7}}`), nil
		},
	})
	if err == nil {
		t.Fatal("refreshTable() error = nil, want empty cache directory error")
	}
	if fetches != 0 {
		t.Fatalf("fetches = %d, want 0", fetches)
	}
}

func TestRefreshTableFetchErrorLeavesExistingCacheUntouched(t *testing.T) {
	cacheDir := t.TempDir()
	cachePath := filepath.Join(cacheDir, pricingCacheName)
	existing := []byte(`{"cached-model":{"input_cost_per_token":3}}`)
	if err := os.WriteFile(cachePath, existing, 0o600); err != nil {
		t.Fatal(err)
	}
	fetchErr := errors.New("pricing service unavailable")

	_, err := refreshTable(runtimePricingOptions{
		ctx:      context.Background(),
		cacheDir: cacheDir,
		fetch: func(context.Context) ([]byte, error) {
			return nil, fetchErr
		},
	})
	if !errors.Is(err, fetchErr) {
		t.Fatalf("refreshTable() error = %v, want %v", err, fetchErr)
	}
	cached, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cached, existing) {
		t.Fatalf("cached pricing = %q, want %q", cached, existing)
	}
}

func TestRefreshTableInvalidPayloadLeavesExistingCacheUntouched(t *testing.T) {
	tests := []struct {
		name    string
		payload []byte
	}{
		{name: "malformed", payload: []byte(`{malformed`)},
		{name: "unpriced", payload: []byte(`{"runtime-model":{"max_input_tokens":1000}}`)},
		{name: "null input rate", payload: []byte(`{"runtime-model":{"input_cost_per_token":null}}`)},
		{name: "null output rate", payload: []byte(`{"runtime-model":{"output_cost_per_token":null}}`)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cacheDir := t.TempDir()
			cachePath := filepath.Join(cacheDir, pricingCacheName)
			existing := []byte(`{"cached-model":{"input_cost_per_token":3}}`)
			if err := os.WriteFile(cachePath, existing, 0o600); err != nil {
				t.Fatal(err)
			}

			_, err := refreshTable(runtimePricingOptions{
				ctx:      context.Background(),
				cacheDir: cacheDir,
				fetch: func(context.Context) ([]byte, error) {
					return test.payload, nil
				},
			})
			if err == nil {
				t.Fatal("refreshTable() error = nil, want invalid payload error")
			}
			cached, err := os.ReadFile(cachePath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(cached, existing) {
				t.Fatalf("cached pricing = %q, want %q", cached, existing)
			}
		})
	}
}

func TestRefreshTableReturnsStoreFailure(t *testing.T) {
	cacheDir := filepath.Join(t.TempDir(), "cache-file")
	if err := os.WriteFile(cacheDir, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := refreshTable(runtimePricingOptions{
		ctx:      context.Background(),
		cacheDir: cacheDir,
		fetch: func(context.Context) ([]byte, error) {
			return []byte(`{"runtime-model":{"input_cost_per_token":7}}`), nil
		},
	})
	if err == nil {
		t.Fatal("refreshTable() error = nil, want store error")
	}
}

func TestRefreshTableReturnsCancelledFetch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cacheDir := t.TempDir()

	_, err := refreshTable(runtimePricingOptions{
		ctx:      ctx,
		cacheDir: cacheDir,
		fetch: func(ctx context.Context) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("refreshTable() error = %v, want %v", err, context.Canceled)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, pricingCacheName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pricing cache stat error = %v, want not exist", err)
	}
}

func TestRefreshTableGivesFetchThirtySecondDeadline(t *testing.T) {
	started := time.Now()
	var deadline, requested time.Time

	_, err := refreshTable(runtimePricingOptions{
		ctx:      context.Background(),
		cacheDir: t.TempDir(),
		fetch: func(ctx context.Context) ([]byte, error) {
			var ok bool
			requested = time.Now()
			deadline, ok = ctx.Deadline()
			if !ok {
				return nil, errors.New("fetch context has no deadline")
			}
			return []byte(`{"runtime-model":{"input_cost_per_token":7}}`), nil
		},
	})
	if err != nil {
		t.Fatalf("refreshTable() error = %v", err)
	}
	// started and requested bracket the moment when refreshTable creates the
	// fetch context, so the assertions need no wall-clock tolerance. A tolerance
	// would fail whenever the embedded table parse before that moment runs slowly.
	if deadline.After(requested.Add(30 * time.Second)) {
		t.Fatalf("fetch deadline %v after the fetch call, want at most 30s", deadline.Sub(requested))
	}
	if deadline.Before(started.Add(30 * time.Second)) {
		t.Fatalf("fetch deadline %v after refreshTable started, want at least 30s", deadline.Sub(started))
	}
}

func TestRuntimePricingTableIgnoresUnusedMaxInputTokens(t *testing.T) {
	table, err := runtimePricingTable([]byte(`{
		"runtime-model":{"input_cost_per_token":0.000001,"max_input_tokens":"not runtime pricing"}
	}`))
	if err != nil {
		t.Fatalf("runtimePricingTable() error = %v", err)
	}
	if _, ok := table["runtime-model"]; !ok {
		t.Fatal("runtimePricingTable() removed priced model with unused max_input_tokens metadata")
	}
}

func TestRuntimePricingTableSkipsLiteLLMSampleSpec(t *testing.T) {
	payload := []byte(`{
		"sample_spec":{"input_cost_per_token":0,"max_input_tokens":"maximum supported input"},
		"runtime-model":{"input_cost_per_token":0.000001}
	}`)

	table, err := runtimePricingTable(payload)
	if err != nil {
		t.Fatalf("runtimePricingTable() error = %v", err)
	}
	if _, ok := table["sample_spec"]; ok {
		t.Fatal("runtimePricingTable() included LiteLLM sample spec")
	}
	if _, ok := table["runtime-model"]; !ok {
		t.Fatal("runtimePricingTable() removed valid priced model")
	}
}

func TestPricingCacheRefreshDecision(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name    string
		age     time.Duration
		missing bool
		want    bool
	}{
		{name: "fresh", age: time.Hour, want: false},
		{name: "old", age: 25 * time.Hour, want: true},
		{name: "future", age: -time.Hour, want: true},
		{name: "missing", missing: true, want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), pricingCacheName)
			if !test.missing {
				if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
				modified := now.Add(-test.age)
				if err := os.Chtimes(path, modified, modified); err != nil {
					t.Fatal(err)
				}
			}
			if got := pricingCacheNeedsRefresh(path, now); got != test.want {
				t.Fatalf("pricingCacheNeedsRefresh() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestRuntimeTableRefreshScheduling(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	const cacheData = `{"cached-model":{"input_cost_per_token":1}}`
	tests := []struct {
		name      string
		cacheAge  time.Duration
		cacheFile string
		wantFetch int
	}{
		{name: "fresh", cacheAge: time.Hour, cacheFile: pricingCacheName, wantFetch: 0},
		{name: "old", cacheAge: 25 * time.Hour, cacheFile: pricingCacheName, wantFetch: 1},
		{name: "missing", wantFetch: 1},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cacheDir := t.TempDir()
			cachePath := filepath.Join(cacheDir, pricingCacheName)
			if test.cacheFile != "" {
				path := filepath.Join(cacheDir, test.cacheFile)
				if err := os.WriteFile(path, []byte(cacheData), 0o600); err != nil {
					t.Fatal(err)
				}
				modified := now.Add(-test.cacheAge)
				if err := os.Chtimes(path, modified, modified); err != nil {
					t.Fatal(err)
				}
			}
			fetches := 0
			table, err := runtimeTable(runtimePricingOptions{
				cacheDir: cacheDir,
				now:      func() time.Time { return now },
				fetch: func(context.Context) ([]byte, error) {
					fetches++
					return []byte(`{"runtime-model":{"input_cost_per_token":7}}`), nil
				},
				start: func(task func()) { task() },
			})
			if err != nil {
				t.Fatalf("runtimeTable() error = %v", err)
			}
			if fetches != test.wantFetch {
				t.Fatalf("fetches = %d, want %d", fetches, test.wantFetch)
			}
			if test.wantFetch == 0 {
				return
			}
			if _, ok := table["runtime-model"]; ok {
				t.Fatal("fresh pricing was hot-swapped into the startup table")
			}
			cached, err := os.ReadFile(cachePath)
			if err != nil {
				t.Fatalf("read refreshed cache: %v", err)
			}
			parsed, err := runtimePricingTable(cached)
			if err != nil || parsed["runtime-model"].Input != 7 {
				t.Fatalf("refreshed cache = %#v, %v", parsed, err)
			}

		})
	}
}

func TestRuntimeTableOfflineSkipsFetch(t *testing.T) {
	fetches := 0
	_, err := runtimeTable(runtimePricingOptions{
		cacheDir: t.TempDir(),
		offline:  true,
		fetch: func(context.Context) ([]byte, error) {
			fetches++
			return []byte("{}"), nil
		},
		start: func(task func()) { task() },
	})
	if err != nil {
		t.Fatalf("runtimeTable() error = %v", err)
	}
	if fetches != 0 {
		t.Fatalf("offline fetches = %d, want 0", fetches)
	}
}

func TestRuntimeTableMalformedCacheFallsBackToEmbedded(t *testing.T) {
	cacheDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cacheDir, pricingCacheName), []byte("{malformed"), 0o600); err != nil {
		t.Fatal(err)
	}

	table, err := runtimeTable(runtimePricingOptions{cacheDir: cacheDir, offline: true})
	if err != nil {
		t.Fatalf("runtimeTable() error = %v", err)
	}
	if _, ok := table["gpt-5.6"]; !ok {
		t.Fatal("malformed cache removed embedded gpt-5.6 pricing")
	}
}

func TestPricingTableDecodesContextLengthTiers(t *testing.T) {
	table, err := runtimePricingTable([]byte(`{"model-a":{
		"input_cost_per_token":1,
		"input_cost_per_token_above_100k_tokens":2,
		"output_cost_per_token_above_100k_tokens":3,
		"cache_creation_input_token_cost_above_100k_tokens":4,
		"cache_read_input_token_cost_above_100k_tokens":5,
		"input_cost_per_token_above_272k_tokens":6,
		"output_cost_per_token_above_272k_tokens":null,
		"input_cost_per_token_above_50000_tokens":7,
		"input_cost_per_token_above_64k_tokens":null,
		"input_cost_per_token_above_9223372036854776k_tokens":9,
		"output_cost_per_token_above_512k_tokens":9,
		"input_cost_per_token_above_128k_tokens_priority":9,
		"output_cost_per_token_above_100k_tokens_flex":9,
		"cache_creation_input_token_cost_above_1hr":9,
		"cache_creation_input_token_cost_above_1hr_above_100k_tokens":9,
		"input_cost_per_token_above_k_tokens":9,
		"input_cost_per_token_above_+5k_tokens":9,
		"input_cost_per_image_above_100k_tokens":9
	}}`))
	if err != nil {
		t.Fatalf("runtimePricingTable() error = %v", err)
	}

	want := []PriceTier{
		{Threshold: 50_000, Input: 7},
		{Threshold: 100_000, Input: 2, Output: new(3.0), CacheWrite: new(4.0), CacheRead: new(5.0)},
		{Threshold: 272_000, Input: 6},
	}
	if got := table["model-a"].Tiers; !reflect.DeepEqual(got, want) {
		t.Fatalf("Tiers = %s, want %s", tiersJSON(t, got), tiersJSON(t, want))
	}
}

func tiersJSON(t *testing.T, tiers []PriceTier) string {
	t.Helper()
	data, err := json.Marshal(tiers)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPricingTableRejectsInvalidTiers(t *testing.T) {
	tests := []struct{ name, payload string }{
		{"negative input", `{"model-a":{"input_cost_per_token":1,"input_cost_per_token_above_100k_tokens":-1}}`},
		{"string input", `{"model-a":{"input_cost_per_token":1,"input_cost_per_token_above_100k_tokens":"cheap"}}`},
		{"negative output", `{"model-a":{"input_cost_per_token":1,"input_cost_per_token_above_100k_tokens":2,"output_cost_per_token_above_100k_tokens":-1}}`},
		{"string output", `{"model-a":{"input_cost_per_token":1,"input_cost_per_token_above_100k_tokens":2,"output_cost_per_token_above_100k_tokens":"cheap"}}`},
		{"negative cache write", `{"model-a":{"input_cost_per_token":1,"input_cost_per_token_above_100k_tokens":2,"cache_creation_input_token_cost_above_100k_tokens":-1}}`},
		{"string cache write", `{"model-a":{"input_cost_per_token":1,"input_cost_per_token_above_100k_tokens":2,"cache_creation_input_token_cost_above_100k_tokens":"cheap"}}`},
		{"negative cache read", `{"model-a":{"input_cost_per_token":1,"input_cost_per_token_above_100k_tokens":2,"cache_read_input_token_cost_above_100k_tokens":-1}}`},
		{"string cache read", `{"model-a":{"input_cost_per_token":1,"input_cost_per_token_above_100k_tokens":2,"cache_read_input_token_cost_above_100k_tokens":"cheap"}}`},
		{"duplicate threshold", `{"model-a":{"input_cost_per_token":1,"input_cost_per_token_above_100k_tokens":2,"input_cost_per_token_above_100000_tokens":3}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload := []byte(test.payload)
			if _, err := runtimePricingTable(payload); err == nil {
				t.Fatal("runtimePricingTable() error = nil, want the invalid tier rejected")
			}
			table, err := pricingTable(payload, nil)
			if err != nil {
				t.Fatalf("pricingTable() error = %v", err)
			}
			if _, ok := table["model-a"]; ok {
				t.Fatal("pricingTable() kept a model with an invalid tier")
			}
		})
	}
}

func TestRuntimeTableRejectsUnpricedCachedEntries(t *testing.T) {
	embedded, err := EmbeddedTable(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := embedded["gpt-5.6"]
	tests := []struct {
		name    string
		payload string
	}{
		{name: "null", payload: `{"gpt-5.6":null}`},
		{name: "empty", payload: `{"gpt-5.6":{}}`},
		{name: "negative", payload: `{"gpt-5.6":{"input_cost_per_token":-1}}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cacheDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(cacheDir, pricingCacheName), []byte(test.payload), 0o600); err != nil {
				t.Fatal(err)
			}
			table, err := RuntimeTable(cacheDir, true, nil)
			if err != nil {
				t.Fatalf("RuntimeTable() error = %v", err)
			}
			if got := table["gpt-5.6"]; got.Input != want.Input || got.Output != want.Output {
				t.Fatalf("gpt-5.6 pricing = %#v, want embedded %#v", got, want)
			}
		})
	}
}

func TestReadPricingFileSupportsParseableXDGFiles(t *testing.T) {
	t.Run("regular", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), pricingCacheName)
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readPricingFile(path); err != nil {
			t.Fatalf("readPricingFile() error = %v", err)
		}
	})
	t.Run("oversized", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), pricingCacheName)
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := file.Truncate(maxPricingBytes + 1); err != nil {
			file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := readPricingFile(path); err == nil {
			t.Fatal("readPricingFile() accepted oversized cache")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target.json")
		if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, pricingCacheName)
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, err := readPricingFile(path); err != nil {
			t.Fatalf("readPricingFile() error = %v", err)
		}
	})
	t.Run("directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), pricingCacheName)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := readPricingFile(path); err == nil {
			t.Fatal("readPricingFile() accepted directory")
		}
	})
	t.Run("world writable", func(t *testing.T) {
		cacheDir := t.TempDir()
		if err := os.Chmod(cacheDir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(cacheDir, pricingCacheName)
		if err := os.WriteFile(path, []byte(`{"gpt-5.6":{"input_cost_per_token":42}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o666); err != nil {
			t.Fatal(err)
		}
		table, err := RuntimeTable(cacheDir, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := table["gpt-5.6"].Input; got != 42 {
			t.Fatalf("cached input rate = %v, want 42", got)
		}
	})
}

func writePricingFixture(t *testing.T, dir string, data []byte) error {
	t.Helper()
	root, err := cachedir.OpenOrCreate(dir, nil)
	if err != nil {
		return err
	}
	defer root.Close()
	return storePricingCache(t.Context(), root, data)
}

func TestStorePricingCacheSupportsXDGDirectoryLayouts(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		parent := t.TempDir()
		target := t.TempDir()
		cacheDir := filepath.Join(parent, "agtlog")
		if err := os.Symlink(target, cacheDir); err != nil {
			t.Fatal(err)
		}
		if err := writePricingFixture(t, cacheDir, []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(target, pricingCacheName)); err != nil {
			t.Fatalf("symlink target pricing file error = %v", err)
		}
	})
	t.Run("group writable", func(t *testing.T) {
		cacheDir := t.TempDir()
		if err := os.Chmod(cacheDir, 0o770); err != nil {
			t.Fatal(err)
		}
		if err := writePricingFixture(t, cacheDir, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("symlink ancestor", func(t *testing.T) {
		parent := t.TempDir()
		target := t.TempDir()
		linkedParent := filepath.Join(parent, "cache")
		if err := os.Symlink(target, linkedParent); err != nil {
			t.Fatal(err)
		}
		cacheDir := filepath.Join(linkedParent, "agtlog")
		if err := writePricingFixture(t, cacheDir, []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(target, "agtlog", pricingCacheName)); err != nil {
			t.Fatalf("symlink ancestor target error = %v", err)
		}
	})
}

func TestReadPricingResponseEnforcesLimit(t *testing.T) {
	if got, err := readPricingResponse(bytes.NewBufferString("1234"), 4); err != nil || string(got) != "1234" {
		t.Fatalf("exact-limit response = %q, %v", got, err)
	}
	if _, err := readPricingResponse(bytes.NewBufferString("12345"), 4); err == nil {
		t.Fatal("readPricingResponse() accepted response over limit")
	}
}

func TestFetchPricingRejectsNonSuccessStatus(t *testing.T) {
	client := &http.Client{
		Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Status:     "503 Service Unavailable",
				Body:       http.NoBody,
				Request:    request,
			}, nil
		}),
	}

	if _, err := fetchPricing(context.Background(), client); err == nil || !strings.Contains(err.Error(), "503 Service Unavailable") {
		t.Fatalf("fetchPricing() error = %v, want non-success status", err)
	}
}

func TestTableResolveUsesProviderQualifiedModel(t *testing.T) {
	table := Table{
		"anthropic.model-a":        {Input: 1},
		"gemini/gemini-4-hydrogen": {Input: 2},
	}
	for _, test := range []struct {
		model, key string
		input      float64
	}{
		{"model-a", "anthropic.model-a", 1},
		{"gemini-4-hydrogen", "gemini/gemini-4-hydrogen", 2},
	} {
		t.Run(test.model, func(t *testing.T) {
			key, pricing, ok := table.Resolve(test.model)
			if !ok || key != test.key || pricing.Input != test.input {
				t.Fatalf("Resolve(%q) = %q, %#v, %v, want %q with input rate %v", test.model, key, pricing, ok, test.key, test.input)
			}
		})
	}
}

func TestCodexResolutionReportsExactness(t *testing.T) {
	table := Table{
		"gpt-5":          {Input: 1},
		"gpt-5.7":        {Input: 2},
		"gpt-5.6":        {Input: 8},
		"gpt-5.6-sol":    {Input: 3},
		"openai/gpt-5.5": {Input: 4},
		"gpt-5.3-codex":  {Input: 5},
		"gpt-5.6-luna":   {Input: 6},
		"openai/gpt-5.8": {Input: 7},
	}
	tests := []struct {
		name      string
		model     string
		wantKey   string
		wantExact bool
	}{
		{name: "public entry", model: "gpt-5.6", wantKey: "gpt-5.6", wantExact: true},
		{name: "provider-prefixed log name", model: "openai/gpt-5.6", wantKey: "gpt-5.6", wantExact: true},
		{name: "own sol entry over base", model: "gpt-5.6-sol", wantKey: "gpt-5.6-sol", wantExact: true},
		{name: "provider-prefixed entry", model: "gpt-5.5", wantKey: "openai/gpt-5.5", wantExact: true},
		{name: "codex entry", model: "gpt-5.3-codex", wantKey: "gpt-5.3-codex", wantExact: true},
		{name: "luna entry", model: "gpt-5.6-luna", wantKey: "gpt-5.6-luna", wantExact: true},
		{name: "suffix fallback", model: "gpt-5.7-sol", wantKey: "gpt-5.7", wantExact: false},
		{name: "provider suffix fallback", model: "openai/gpt-5.8-sol", wantKey: "openai/gpt-5.8", wantExact: false},
		{name: "default fallback", model: "future-model", wantKey: "gpt-5", wantExact: false},
		{name: "empty model", wantKey: "gpt-5", wantExact: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			key, exact, ok := table.ResolveCodex(test.model, "gpt-5")
			if !ok || key != test.wantKey || exact != test.wantExact {
				t.Fatalf("ResolveCodex(%q) = %q, exact %t, ok %t; want %q, exact %t, ok true",
					test.model, key, exact, ok, test.wantKey, test.wantExact)
			}
		})
	}
}

func TestResolveAgyReportsExactness(t *testing.T) {
	const hydrogenKey = "gemini/gemini-4-hydrogen"
	table := Table{
		hydrogenKey:               {Input: 1},
		"gemini/gemini-4-neon":    {Input: 2},
		"openai/gemini-4-neon-xl": {Input: 3},
		"gemini/gemini-4":         {Input: 4},
		"gemini/gemini-9":         {Input: 5},
	}
	for _, test := range []struct {
		model, key string
		exact      bool
	}{
		{"gemini-4-hydrogen", hydrogenKey, true},
		{"gemini-4-hydrogen-minimal", hydrogenKey, true},
		{"gemini-4-hydrogen-low", hydrogenKey, true},
		{"gemini-4-hydrogen-medium", hydrogenKey, true},
		{"gemini-4-hydrogen-high", hydrogenKey, true},
		{"gemini-4-hydrogen-tiered-high", hydrogenKey, false},
		{"gemini/gemini-4-hydrogen-tiered-high", hydrogenKey, false},
		{"gemini-4-hydrogen-ultra", hydrogenKey, false},
		{"gemini-4-neon-xl-preview-region-high", "openai/gemini-4-neon-xl", false},
		{"gemini-4-hydro", "", false},
		{"gemini-4-hydrogenic-high", "", false},
		{"gemini-4-unknown", "", false},
		{"gemini-9-unknown", "", false},
		{"", "", false},
	} {
		t.Run(test.model, func(t *testing.T) {
			key, exact, ok := table.ResolveAgy(test.model)
			if key != test.key || exact != test.exact || ok != (test.key != "") {
				t.Fatalf("ResolveAgy(%q) = %q, exact %t, ok %t, want %q, exact %t, ok %t",
					test.model, key, exact, ok, test.key, test.exact, test.key != "")
			}
		})
	}
}

func TestLiteLLMPricingWinsAcrossProviderSpellings(t *testing.T) {
	const modelName = "gemini-4-hydrogen"
	const qualified = "gemini/" + modelName
	bareUser := Table{modelName: {Input: 9}}
	qualifiedUser := Table{qualified: {Input: 9}}
	qualifiedLiteLLM := []byte(`{"gemini/gemini-4-hydrogen":{"input_cost_per_token":1}}`)
	bareLiteLLM := []byte(`{"gemini-4-hydrogen":{"input_cost_per_token":1}}`)
	cached := func(t *testing.T) (Table, error) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, pricingCacheName), qualifiedLiteLLM, 0o600); err != nil {
			t.Fatal(err)
		}
		return RuntimeTable(dir, true, bareUser)
	}
	refreshed := func(t *testing.T) (Table, error) {
		return refreshTable(runtimePricingOptions{
			ctx: t.Context(), cacheDir: t.TempDir(), userPricing: bareUser,
			fetch: func(context.Context) ([]byte, error) { return qualifiedLiteLLM, nil },
		})
	}
	for _, test := range []struct {
		name string
		load func(*testing.T) (Table, error)
	}{
		{"embedded qualified", func(*testing.T) (Table, error) { return pricingTable(qualifiedLiteLLM, bareUser) }},
		{"embedded bare", func(*testing.T) (Table, error) { return pricingTable(bareLiteLLM, qualifiedUser) }},
		{"cached qualified", cached},
		{"refreshed qualified", refreshed},
	} {
		t.Run(test.name, func(t *testing.T) {
			table, err := test.load(t)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{modelName, qualified} {
				if _, price, ok := table.Resolve(name); !ok || price.Input != 1 {
					t.Errorf("Resolve(%q) = %+v, present %t, want LiteLLM input 1", name, price, ok)
				}
			}
		})
	}
}

func TestResolveAgyPrefersUserPricingOverStandIn(t *testing.T) {
	const full = "gemini-4-hydrogen-tiered-high"
	const stripped = "gemini-4-hydrogen-tiered"
	path := filepath.Join(t.TempDir(), "pricing.json")
	for _, test := range []struct {
		payload, key string
	}{
		{`{"gemini-4-hydrogen-tiered-high":{"input_cost_per_token":0.25,"output_cost_per_token":0},"gemini-4-hydrogen-tiered":{"input_cost_per_token":0.125,"output_cost_per_token":0}}`, full},
		{`{"gemini-4-hydrogen-tiered":{"input_cost_per_token":0.125,"output_cost_per_token":0}}`, stripped},
	} {
		t.Run(test.key, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(test.payload), 0o600); err != nil {
				t.Fatal(err)
			}
			user, err := ReadUserPricing(path)
			if err != nil {
				t.Fatal(err)
			}
			table, err := pricingTable([]byte(`{}`), user)
			if err != nil {
				t.Fatal(err)
			}
			if key, exact, ok := table.ResolveAgy(full); key != test.key || !exact || !ok {
				t.Fatalf("ResolveAgy(%q) = %q, exact %t, ok %t, want exact %q", full, key, exact, ok, test.key)
			}
		})
	}
}

func TestPricingRefreshPreparesDestinationBeforeFetch(t *testing.T) {
	for _, mode := range []string{"explicit", "background"} {
		t.Run(mode, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "cache", "agtlog")
			var destination *os.Root
			observe := func() {
				t.Helper()
				root, err := os.OpenRoot(dir)
				if err != nil {
					t.Fatalf("refresh destination not ready: %v", err)
				}
				destination = root
				t.Cleanup(func() { _ = root.Close() })
				if err := os.Rename(dir, dir+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			const payload = `{"fixture":{"input_cost_per_token":1}}`
			opts := runtimePricingOptions{ctx: t.Context(), cacheDir: dir, fetch: func(context.Context) ([]byte, error) {
				if mode == "explicit" {
					observe()
				}
				return []byte(payload), nil
			}, start: func(task func()) { observe(); task() }}
			var err error
			if mode == "explicit" {
				_, err = refreshTable(opts)
			} else {
				_, err = runtimeTable(opts)
			}
			if err != nil {
				t.Fatal(err)
			}
			if destination == nil {
				t.Fatal("refresh did not run")
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("replacement entries = %v, err = %v", entries, err)
			}
			if data, err := destination.ReadFile(pricingCacheName); err != nil || string(data) != payload {
				t.Fatalf("cached payload = %q, err = %v", data, err)
			}
		})
	}
}

func TestRefreshSkipsProtectedDestinationBeforeFetch(t *testing.T) {
	protected := t.TempDir()
	dir := filepath.Join(protected, "cache")
	options := runtimePricingOptions{
		ctx: t.Context(), cacheDir: dir, protectedRoots: []string{protected},
		fetch: func(context.Context) ([]byte, error) { t.Fatal("fetched for a protected destination"); return nil, nil },
		start: func(func()) { t.Fatal("scheduled refresh for a protected destination") },
	}
	if _, err := refreshTable(options); err == nil {
		t.Fatal("explicit refresh accepted protected destination")
	}
	if _, err := runtimeTable(options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("protected destination stat = %v, want not exist", err)
	}
}
