package agentclient

import "context"

// OfflineSample returns a deterministic embedded synthetic market snapshot so
// agents and tests can validate CLI JSON parsing and workflows offline without
// making a network request.
func OfflineSample() map[string]any {
	return map[string]any{
		"synthetic": true,
		"source":    "offline-sample",
		"timestamp": "2026-01-15T12:00:00Z",
		"note":      "Deterministic offline synthetic sample; no live API request was made.",
		"markets": map[string]any{
			"perps": []map[string]any{
				{
					"exchange":           "deribit",
					"instrument_name":    "BTC-PERPETUAL",
					"mark_price":         96500.0,
					"index_price":        96485.0,
					"funding_rate_close": 0.00012,
					"annualized_carry":   13.14,
					"open_interest_usd":  1245000000.0,
				},
				{
					"exchange":           "binance",
					"instrument_name":    "ETHUSDT",
					"mark_price":         3320.5,
					"index_price":        3319.8,
					"funding_rate_close": 0.00009,
					"annualized_carry":   9.86,
					"open_interest_usd":  2890000000.0,
				},
			},
			"options": map[string]any{
				"currency":        "BTC",
				"exchange":        "deribit",
				"atm_iv_30d":      54.2,
				"skew_25d_30d":    3.8,
				"net_gex_usd":     42500000.0,
				"gamma_flip":      94000.0,
				"top_call_wall":   100000.0,
				"top_put_wall":    90000.0,
				"sample_contract": "BTC-27MAR26-100000-C",
			},
		},
	}
}

// SampleWithFallback returns the offline synthetic sample when offline is true,
// or attempts the live sandbox endpoint and falls back to OfflineSample() when
// no network connection is available.
func (c *Client) SampleWithFallback(ctx context.Context, offline bool) (map[string]any, error) {
	if offline {
		return OfflineSample(), nil
	}
	data, res, err := c.request(ctx, "GET", prefix+"sandbox/market-snapshot", nil, map[string]string{})
	if err != nil && res == nil {
		return OfflineSample(), nil
	}
	if err != nil {
		return nil, err
	}
	return decode(data, res)
}
