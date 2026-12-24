# Fix a cost with `!` or `~`

- `!`: at least one model has no price, so the total is too low.
- `~`: at least one model has no price of its own, so agtlog used the rate of a similar model.

To set a price yourself:

1. Find the model name. In the Cost tab, check `model` and nothing else in the `group by` line.
2. Save this as `~/.config/agtlog/fallback-pricing.json` (or under `$XDG_CONFIG_HOME/agtlog/` if `XDG_CONFIG_HOME` is an absolute path), replacing `example-model` with the model name and setting its prices in USD per token:

   ```json
   {
     "example-model": {
       "input_cost_per_token": 0.0000015,
       "output_cost_per_token": 0.0000075,
       "cache_read_input_token_cost": 0.00000015
     }
   }
   ```

3. Start `agtlog` again.

[Pricing fields](reference/settings.md#fallback-pricing-fields) lists which rates you can omit and how to price long prompts.

Your file cannot change a price that LiteLLM publishes. agtlog checks LiteLLM first, then your file, and then its built-in rates for Gemini 4 models.

## Costs that agtlog cannot know

agy does not log the model calls that its tools make, so its cost is a lower bound. For FreeHand, agtlog prices each logged request and ignores the cost that FreeHand recorded.
