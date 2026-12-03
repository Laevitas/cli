package output

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestApplyVerificationWithholdsUnverifiedRecursivelyAndScrubsPrivateIDs(t *testing.T) {
	raw := []byte(`{
		"data": {
			"currency": "BTC",
			"total_premium_usd": 1250000,
			"experimental_gamma": 999.5,
			"notable_trades": [
				{"instrument_name": "BTC-26JUN26-100000-C", "premium_usd": 50000, "experimental_gamma": 12.3},
				{"instrument_name": "BTC-26JUN26-90000-P", "premium_usd": 40000, "experimental_gamma": 8.1}
			]
		},
		"meta": {
			"ontology_version": "v1.2.3",
			"verification": {
				"total_premium_usd": {"verified": true, "metric_id": "metric:options.premium_usd"},
				"experimental_gamma": {"verified": false, "conflict_id": "conflict:gex_draft"},
				"metric:internal_only": false
			}
		}
	}`)

	res := ApplyVerification(raw, true)

	if len(res.WithheldFields) != 1 || res.WithheldFields[0] != "experimental_gamma" {
		t.Fatalf("WithheldFields = %v, want [experimental_gamma]", res.WithheldFields)
	}
	if !res.Verification["total_premium_usd"] || res.Verification["experimental_gamma"] {
		t.Fatalf("Verification map mismatch: %v", res.Verification)
	}
	if _, leaked := res.Verification["metric:internal_only"]; leaked {
		t.Fatalf("private metric: key leaked into Verification map: %v", res.Verification)
	}

	outStr := string(res.Data)
	for _, forbidden := range []string{"metric:", "conflict:", "ontology", "999.5", "12.3", "8.1"} {
		if strings.Contains(strings.ToLower(outStr), strings.ToLower(forbidden)) {
			t.Fatalf("sanitized payload still contains %q:\n%s", forbidden, outStr)
		}
	}

	var parsed struct {
		Data struct {
			Currency          string                   `json:"currency"`
			TotalPremiumUSD   float64                  `json:"total_premium_usd"`
			ExperimentalGamma *float64                 `json:"experimental_gamma"`
			NotableTrades     []map[string]interface{} `json:"notable_trades"`
		} `json:"data"`
		Meta struct {
			Verification   map[string]bool `json:"verification"`
			WithheldFields []string        `json:"withheld_fields"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(res.Data, &parsed); err != nil {
		t.Fatalf("unmarshal sanitized payload: %v", err)
	}
	if parsed.Data.ExperimentalGamma != nil {
		t.Fatal("experimental_gamma should have been stripped from top-level data")
	}
	for i, tr := range parsed.Data.NotableTrades {
		if _, exists := tr["experimental_gamma"]; exists {
			t.Fatalf("experimental_gamma leaked in notable_trades[%d]", i)
		}
	}
	if len(parsed.Meta.WithheldFields) != 1 || parsed.Meta.WithheldFields[0] != "experimental_gamma" {
		t.Fatalf("meta.withheld_fields = %v, want [experimental_gamma]", parsed.Meta.WithheldFields)
	}
}

func TestApplyVerificationMetadataFallbackAndHumanTableMarkers(t *testing.T) {
	raw := []byte(`{
		"data": [
			{"instrument_name": "BTC-PERPETUAL", "funding_rate": 0.0001, "draft_score": 42.5}
		],
		"metadata": {
			"verification": {
				"funding_rate": true,
				"draft_score": false
			}
		}
	}`)

	res := ApplyVerification(raw, false)
	if len(res.WithheldFields) != 0 {
		t.Fatalf("expected no withheld fields when verifiedOnly=false, got %v", res.WithheldFields)
	}
	if len(res.UnverifiedFields) != 1 || res.UnverifiedFields[0] != "draft_score" {
		t.Fatalf("UnverifiedFields = %v, want [draft_score]", res.UnverifiedFields)
	}

	var buf bytes.Buffer
	p := &Printer{
		Format: FormatTable,
		Writer: &buf,
		UnverifiedFields: map[string]bool{
			"draft_score": true,
		},
	}
	if err := p.Print(res.Data); err != nil {
		t.Fatalf("Print table failed: %v", err)
	}
	tableOut := buf.String()
	if !strings.Contains(tableOut, "DRAFT_SCORE*") {
		t.Fatalf("table header missing unverified marker '*':\n%s", tableOut)
	}
	if !strings.Contains(tableOut, "Unverified fields: draft_score") {
		t.Fatalf("table footer missing unverified field note:\n%s", tableOut)
	}
	if strings.Contains(strings.ToLower(tableOut), "ontology") {
		t.Fatalf("table output leaked private terminology:\n%s", tableOut)
	}
}

func TestApplyVerificationUnwrappedFlowNestedDataMetaAndPrivateScrubbing(t *testing.T) {
	// 1. Unwrapped options-flow shape with metadata.verification and issue: ID.
	unwrapped := []byte(`{
		"summary": {"total_premium_usd": 500000, "draft_skew": 9.1},
		"notable_trades": [{"instrument_name": "BTC-26JUN26-100000-C", "draft_skew": 3.4}],
		"metadata": {
			"issue:internal_flag": "hidden",
			"verification": {
				"total_premium_usd": true,
				"draft_skew": false,
				"issue:leak": false
			}
		}
	}`)
	res := ApplyVerification(unwrapped, true)
	if len(res.WithheldFields) != 1 || res.WithheldFields[0] != "draft_skew" {
		t.Fatalf("unwrapped WithheldFields = %v, want [draft_skew]", res.WithheldFields)
	}
	outStr := string(res.Data)
	for _, forbidden := range []string{"9.1", "3.4", "issue:"} {
		if strings.Contains(outStr, forbidden) {
			t.Fatalf("unwrapped sanitized output leaked %q:\n%s", forbidden, outStr)
		}
	}
	var unwrappedParsed map[string]json.RawMessage
	if err := json.Unmarshal(res.Data, &unwrappedParsed); err != nil {
		t.Fatalf("unmarshal unwrapped: %v", err)
	}
	if strings.Contains(string(unwrappedParsed["summary"]), "draft_skew") ||
		strings.Contains(string(unwrappedParsed["notable_trades"]), "draft_skew") {
		t.Fatalf("draft_skew was not stripped from unwrapped data payload:\n%s", outStr)
	}
	if _, hasTopMeta := unwrappedParsed["meta"]; !hasTopMeta {
		t.Fatalf("expected metadata.verification hoisted to top-level meta:\n%s", outStr)
	}

	// 2. Nested data.meta.verification hoisted into top-level meta.
	nested := []byte(`{
		"data": {
			"summary": {"ok_metric": 10, "bad_metric": 99},
			"meta": {"verification": {"ok_metric": true, "bad_metric": false}}
		}
	}`)
	nres := ApplyVerification(nested, true)
	if len(nres.WithheldFields) != 1 || nres.WithheldFields[0] != "bad_metric" {
		t.Fatalf("nested WithheldFields = %v, want [bad_metric]", nres.WithheldFields)
	}
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(nres.Data, &parsed); err != nil {
		t.Fatalf("unmarshal nested: %v", err)
	}
	if _, hasTopMeta := parsed["meta"]; !hasTopMeta {
		t.Fatalf("expected hoisted top-level meta in %s", string(nres.Data))
	}
	if strings.Contains(string(parsed["data"]), "bad_metric") || strings.Contains(string(parsed["data"]), "verification") {
		t.Fatalf("nested data still contains bad_metric or duplicate verification: %s", string(parsed["data"]))
	}

	// 3. Private meta keys scrubbed even when verification is empty.
	emptyVer := []byte(`{"data":[{"a":1}],"meta":{"ontology_version":"v9","verification":{}}}`)
	eres := ApplyVerification(emptyVer, true)
	if strings.Contains(strings.ToLower(string(eres.Data)), "ontology") || strings.Contains(string(eres.Data), "verification") {
		t.Fatalf("private key or empty verification not scrubbed: %s", string(eres.Data))
	}
}
