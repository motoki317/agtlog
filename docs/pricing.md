# Price a model with no published rate in LiteLLM

Save this JSON as `fallback-pricing.json` in the [agtlog config directory](reference/settings.md#xdg_config_home). Replace `example-model` with the logged model name and enter its rates in USD per token:

```json
{
  "example-model": {
    "input_cost_per_token": 0.0000015,
    "output_cost_per_token": 0.0000075,
    "cache_read_input_token_cost": 0.00000015
  }
}
```

Run `agtlog` again. Your entries override built-in fallback rates, not LiteLLM rates. agtlog includes fallback rates from Google’s pricing page for the Gemini 4 models agy uses. See [pricing fields](reference/settings.md#fallback-pricing-fields) for required and optional keys.

## Read the estimate

A `~` means agtlog used another model’s rate. This happens for some Codex models and for agy variants such as `gemini-4-hydrogen-tiered`, priced as `gemini-4-hydrogen`. A `!` means at least one model has no price, so the total is partial. These estimates are API prices, not subscription charges.

agy does not log calls that its tools make on their own, so its cost is a lower bound. For FreeHand, agtlog prices each logged request and ignores FreeHand’s recorded cost.
