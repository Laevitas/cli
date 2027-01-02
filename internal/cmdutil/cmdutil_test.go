package cmdutil

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/laevitas/cli/internal/api"
	"github.com/laevitas/cli/internal/output"
	"github.com/spf13/cobra"
)

func TestNamedArgs(t *testing.T) {
	newCmd := func(example string) *cobra.Command {
		return &cobra.Command{
			Use:     "book <market> <symbol-or-currency>",
			Example: example,
		}
	}

	tests := []struct {
		name    string
		args    []string
		example string
		wantErr string
	}{
		{
			name:    "zero args names first missing arg",
			args:    nil,
			example: "\n  laevitas dash book perpetuals BTC --margin linear\n",
			wantErr: "book: missing argument <market>\n\n  Usage:    book <market> <symbol-or-currency>\n  Example:  laevitas dash book perpetuals BTC --margin linear",
		},
		{
			name:    "one arg names second missing arg",
			args:    []string{"perpetuals"},
			example: "  laevitas dash book perpetuals BTC --margin linear",
			wantErr: "book: missing argument <symbol-or-currency>\n\n  Usage:    book <market> <symbol-or-currency>\n  Example:  laevitas dash book perpetuals BTC --margin linear",
		},
		{
			name: "exact args pass",
			args: []string{"perpetuals", "BTC"},
		},
		{
			name:    "too many args lists expected placeholders",
			args:    []string{"perpetuals", "BTC", "extra"},
			example: "  laevitas dash book perpetuals BTC --margin linear",
			wantErr: "book: too many arguments (got 3, expected 2: <market> <symbol-or-currency>)",
		},
		{
			name:    "empty example omitted",
			args:    nil,
			example: "",
			wantErr: "book: missing argument <market>\n\n  Usage:    book <market> <symbol-or-currency>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := NamedArgs("market", "symbol-or-currency")(newCmd(tt.example), tt.args)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("NamedArgs returned error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("NamedArgs returned nil error")
			}
			if got := err.Error(); got != tt.wantErr {
				t.Fatalf("error = %q, want %q", got, tt.wantErr)
			}
		})
	}
}

func TestNormalizeRequestInstrument(t *testing.T) {
	params := &api.RequestParams{InstrumentName: "btcusdt"}
	normalizeRequestInstrument(api.PerpsOHLCVT, params)
	if params.InstrumentName != "BTCUSDT" {
		t.Fatalf("perps instrument = %q, want BTCUSDT", params.InstrumentName)
	}

	params = &api.RequestParams{InstrumentName: "some-CaseSensitive-Slug"}
	normalizeRequestInstrument(api.PredictionsOHLCVT, params)
	if params.InstrumentName != "some-CaseSensitive-Slug" {
		t.Fatalf("prediction instrument = %q, want case preserved", params.InstrumentName)
	}
}

func TestAgentModeDefaultsAndRequireTTY(t *testing.T) {
	t.Setenv("LAEVITAS_AGENT", "1")
	origOutput := OutputFormat
	origOutputExplicit := OutputExplicit
	origVerified := VerifiedOnly
	origVerifiedExplicit := VerifiedOnlyExplicit
	defer func() {
		OutputFormat = origOutput
		OutputExplicit = origOutputExplicit
		VerifiedOnly = origVerified
		VerifiedOnlyExplicit = origVerifiedExplicit
	}()

	OutputFormat = "auto"
	OutputExplicit = false
	VerifiedOnly = false
	VerifiedOnlyExplicit = false

	if !AgentMode() {
		t.Fatal("expected AgentMode() == true when LAEVITAS_AGENT=1")
	}
	if !EffectiveVerifiedOnly() {
		t.Fatal("expected EffectiveVerifiedOnly() == true in agent mode")
	}
	if got := EffectiveOutputFormat(); got != "json" {
		t.Fatalf("EffectiveOutputFormat() = %q, want json", got)
	}

	err := RequireTTY("laevitas config init", "laevitas config set api_key <key>")
	var cliErr *CLIError
	if !errors.As(err, &cliErr) {
		t.Fatalf("expected *CLIError, got %T: %v", err, err)
	}
	if cliErr.Code() != ErrCodeInteractiveRequired {
		t.Fatalf("code = %q, want %q", cliErr.Code(), ErrCodeInteractiveRequired)
	}
	if cliErr.Suggestion == "" {
		t.Fatal("expected non-empty suggestion on INTERACTIVE_REQUIRED")
	}
}

func TestPrintErrorEnvelopeEmitsSuggestionAndWrapVerificationMeta(t *testing.T) {
	var buf bytes.Buffer
	p := &output.Printer{Format: output.FormatJSON, Writer: &buf}
	PrintErrorEnvelope(p, &CLIError{
		CodeStr:    ErrCodeInvalidArgs,
		Message:    "options snapshot requires either --currency or --instrument",
		Suggestion: "laevitas options snapshot --currency BTC",
	})

	var env struct {
		Success bool `json:"success"`
		Error   struct {
			Code       string `json:"code"`
			Message    string `json:"message"`
			Suggestion string `json:"suggestion"`
		} `json:"error"`
	}
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal error envelope: %v", err)
	}
	if env.Success || env.Error.Code != ErrCodeInvalidArgs || env.Error.Suggestion != "laevitas options snapshot --currency BTC" {
		t.Fatalf("unexpected error envelope: %+v", env)
	}

	raw := []byte(`{"data":[{"funding_rate":0.0001,"draft_val":5}],"meta":{"verification":{"funding_rate":true,"draft_val":false}}}`)
	ver := output.ApplyVerification(raw, true)
	wrapped, ok := wrapSuccessEnvelope(ver.Data, &api.RequestMeta{PaymentMethod: api.PaymentMethodInternal}, &ver)
	if !ok {
		t.Fatal("wrapSuccessEnvelope returned ok=false")
	}
	var okEnv struct {
		Success bool `json:"success"`
		Meta    struct {
			Auth           string          `json:"auth"`
			Verification   map[string]bool `json:"verification"`
			WithheldFields []string        `json:"withheld_fields"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(wrapped, &okEnv); err != nil {
		t.Fatalf("unmarshal success envelope: %v", err)
	}
	if !okEnv.Success || okEnv.Meta.Auth != api.PaymentMethodInternal {
		t.Fatalf("unexpected success envelope meta: %+v", okEnv.Meta)
	}
	if len(okEnv.Meta.WithheldFields) != 1 || okEnv.Meta.WithheldFields[0] != "draft_val" {
		t.Fatalf("unexpected withheld_fields: %+v", okEnv.Meta.WithheldFields)
	}

	// Unwrapped object (like options flow) should hoist meta/metadata without duplicating inside .data.
	flowRaw := []byte(`{"summary":{"total_premium_usd":100,"bad_col":5},"metadata":{"verification":{"total_premium_usd":true,"bad_col":false}}}`)
	flowVer := output.ApplyVerification(flowRaw, true)
	flowWrapped, ok := wrapSuccessEnvelope(flowVer.Data, nil, &flowVer)
	if !ok {
		t.Fatal("wrapSuccessEnvelope failed on unwrapped flow payload")
	}
	var flowEnv struct {
		Success bool                       `json:"success"`
		Data    map[string]json.RawMessage `json:"data"`
		Meta    struct {
			Verification   map[string]bool `json:"verification"`
			WithheldFields []string        `json:"withheld_fields"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(flowWrapped, &flowEnv); err != nil {
		t.Fatalf("unmarshal flow envelope: %v", err)
	}
	if _, dup := flowEnv.Data["meta"]; dup {
		t.Fatalf("meta duplicated inside .data: %s", string(flowWrapped))
	}
	if _, dup := flowEnv.Data["metadata"]; dup {
		t.Fatalf("metadata duplicated inside .data: %s", string(flowWrapped))
	}
	if len(flowEnv.Meta.WithheldFields) != 1 || flowEnv.Meta.WithheldFields[0] != "bad_col" {
		t.Fatalf("unexpected flow withheld_fields: %+v", flowEnv.Meta.WithheldFields)
	}
}

func TestOpenPaymentDoesNotSuggestBuyingCredits(t *testing.T) {
	for _, tc := range []struct {
		err     *api.PaymentError
		suggest bool
	}{
		{&api.PaymentError{StatusCode: 409, CodeStr: api.ErrCodePaymentUnconfirmed}, false},
		{&api.PaymentError{StatusCode: 503, CodeStr: api.ErrCodePaymentRejected}, false},
		{&api.PaymentError{StatusCode: 402, CodeStr: api.ErrCodePaymentRejected}, true},
	} {
		var buf bytes.Buffer
		PrintErrorEnvelope(&output.Printer{Format: output.FormatJSON, Writer: &buf}, tc.err)
		if got := strings.Contains(buf.String(), "agent quote"); got != tc.suggest {
			t.Errorf("HTTP %d: suggests buying = %v, want %v", tc.err.StatusCode, got, tc.suggest)
		}
	}
}
