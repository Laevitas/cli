package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/laevitas/cli/internal/oauth"
)

func TestWriteDevicePromptSingleStepInstructions(t *testing.T) {
	prompt := oauth.DeviceCodePrompt{
		Origin:          "https://apiv2.laevitas.ch",
		VerificationURI: "https://app.laevitas.ch/oauth/device",
		UserCode:        "ABCD-EFGH",
		ExpiresIn:       600,
		Interval:        5,
	}

	t.Run("human output prints single-step instructions and API key fallback without prefilled URL", func(t *testing.T) {
		var buf bytes.Buffer
		writeDevicePrompt(&buf, prompt, false)
		got := buf.String()

		if !strings.Contains(got, "Open https://app.laevitas.ch/oauth/device in your browser and enter code:") {
			t.Fatalf("human prompt missing open instruction: %q", got)
		}
		if !strings.Contains(got, "ABCD-EFGH") {
			t.Fatalf("human prompt missing user code: %q", got)
		}
		if !strings.Contains(got, "https://apiv2.laevitas.ch/oauth/device") {
			t.Fatalf("human prompt missing API key fallback URI: %q", got)
		}
		if strings.Contains(got, "user_code=") || strings.Contains(got, "Direct link") {
			t.Fatalf("human prompt must never print prefilled verification_uri_complete: %q", got)
		}
	})

	t.Run("json output omits verification_uri_complete and includes api_key_verification_uri", func(t *testing.T) {
		var buf bytes.Buffer
		writeDevicePrompt(&buf, prompt, true)
		raw := buf.String()

		if strings.Contains(raw, "verification_uri_complete") || strings.Contains(raw, "user_code=") {
			t.Fatalf("json prompt must not include verification_uri_complete or query user_code: %s", raw)
		}
		var decoded map[string]any
		if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
			t.Fatalf("invalid json prompt: %v (%s)", err, raw)
		}
		if decoded["event"] != "device_authorization" {
			t.Fatalf("event = %v", decoded["event"])
		}
		if decoded["verification_uri"] != "https://app.laevitas.ch/oauth/device" {
			t.Fatalf("verification_uri = %v", decoded["verification_uri"])
		}
		if decoded["api_key_verification_uri"] != "https://apiv2.laevitas.ch/oauth/device" {
			t.Fatalf("api_key_verification_uri = %v", decoded["api_key_verification_uri"])
		}
		if decoded["user_code"] != "ABCD-EFGH" {
			t.Fatalf("user_code = %v", decoded["user_code"])
		}
	})
}
