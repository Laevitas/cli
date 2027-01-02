package cmd

import (
	"strings"
	"testing"
)

func TestCommandManifestSkipsHiddenCommands(t *testing.T) {
	manifest := buildCommandManifest(rootCmd, "")
	for _, entry := range manifest.Commands {
		if entry.Path == "dash demo" {
			t.Fatalf("hidden command %q leaked into manifest", entry.Path)
		}
	}
}

func TestCommandManifestReadOnlyExcludesMutatingAndInteractive(t *testing.T) {
	manifest := buildCommandManifestWithOptions(rootCmd, "", true)
	seen := make(map[string]commandManifestE, len(manifest.Commands))
	for _, entry := range manifest.Commands {
		seen[entry.Path] = entry
		if !entry.ReadOnly {
			t.Fatalf("non-read-only command %q appeared in --read-only manifest", entry.Path)
		}
	}

	mustExclude := []string{
		"wallet",
		"wallet init",
		"wallet set-key",
		"wallet unset",
		"config",
		"config show",
		"config path",
		"config init",
		"config set",
		"config unset",
		"agent",
		"agent account",
		"agent balance",
		"agent usage",
		"agent status",
		"agent partner",
		"agent partner inspect",
		"agent pay",
		"agent quote",
		"agent login",
		"agent logout",
		"agent claim",
		"agent keys",
		"agent keys create",
		"agent keys revoke",
		"agent mcp",
		"agent partner ask",
		"doctor",
		"completion",
		"ws",
		"dash",
		"watch",
		"update",
		"login",
		"logout",
		"whoami",
		"ask",
		"chat",
		"chat agents",
		"chat approvals",
		"chat list",
		"credits",
		// Non-leaf parent group commands must also be excluded from --read-only.
		"options",
		"options gex",
		"options vol-surface",
		"futures",
		"perps",
		"spot",
		"analytics",
		"instruments",
		"predictions",
	}
	for _, path := range mustExclude {
		if _, found := seen[path]; found {
			t.Fatalf("command %q must be excluded from --read-only manifest", path)
		}
	}

	mustInclude := []string{
		"agent catalog",
		"agent sample",
		"options trades",
		"options trades-summary",
		"options snapshot",
		"options gex latest",
		"options gex strikes",
		"options gex profile",
		"futures snapshot",
		"perps carry",
		"spot snapshot",
		"analytics realized-volatility",
	}
	for _, path := range mustInclude {
		entry, found := seen[path]
		if !found {
			t.Fatalf("expected read-only command %q in --read-only manifest", path)
		}
		if entry.Summary == "" {
			t.Fatalf("expected non-empty Summary on manifest entry %q", path)
		}
	}
}

func TestCommandManifestIncludesIntentAndAnswersWithoutPrivateTerms(t *testing.T) {
	manifest := buildCommandManifest(rootCmd, "")
	byPath := make(map[string]commandManifestE, len(manifest.Commands))
	for _, e := range manifest.Commands {
		byPath[e.Path] = e
		combined := strings.ToLower(e.Short + " " + e.Long + " " + e.Intent + " " + strings.Join(e.Answers, " "))
		if strings.Contains(combined, "ontology") || strings.Contains(combined, "metric:") || strings.Contains(combined, "conflict:") {
			t.Fatalf("command %q manifest text leaked private term", e.Path)
		}
	}

	for _, path := range []string{
		"options trades",
		"options trades-summary",
		"options snapshot",
		"options gex strikes",
		"options gex profile",
		"options gex latest",
		"futures snapshot",
		"perps carry",
		"spot snapshot",
		"analytics realized-volatility",
		"login",
		"logout",
		"whoami",
	} {
		entry, ok := byPath[path]
		if !ok {
			t.Fatalf("missing command %q in manifest", path)
		}
		if entry.Intent == "" {
			t.Fatalf("command %q missing Intent in manifest", path)
		}
		if len(entry.Answers) == 0 {
			t.Fatalf("command %q missing Answers in manifest", path)
		}
	}
}
