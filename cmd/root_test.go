package cmd

import (
	"fmt"
	"strings"
	"testing"

	"github.com/laevitas/cli/internal/cmdutil"
)

func TestAugmentUnknownCommandSkipsExistingSuggestion(t *testing.T) {
	err := fmt.Errorf("unknown command %q for %q\n\nDid you mean this?\n\tcommands", "comands", "laevitas")
	got := augmentUnknownCommandError(err, []string{"comands"})
	if got.Error() != err.Error() {
		t.Fatalf("augmentUnknownCommandError duplicated existing suggestion:\n%s", got)
	}
}

func TestAugmentUnknownFlagAfterCommandTypo(t *testing.T) {
	got := augmentUnknownCommandError(
		fmt.Errorf("unknown flag: --currency"),
		[]string{"perps", "snapshto", "--currency", "BTC"},
	)
	if !strings.Contains(got.Error(), "Did you mean this?\n\tsnapshot") {
		t.Fatalf("missing snapshot suggestion:\n%s", got)
	}
}

func TestAugmentUnknownFlagDoesNotRewriteRealFlagError(t *testing.T) {
	err := fmt.Errorf("unknown flag: --bogus")
	got := augmentUnknownCommandError(err, []string{"perps", "snapshot", "--bogus"})
	if got.Error() != err.Error() {
		t.Fatalf("augmentUnknownCommandError rewrote a real flag error:\n%s", got)
	}
}

func TestScanOutputFlagAndJSONErrorPrecedence(t *testing.T) {
	cases := []struct {
		args    []string
		wantSet bool
		wantVal string
	}{
		{[]string{"-ojson", "perps"}, true, "json"},
		{[]string{"-o", "table", "perps"}, true, "table"},
		{[]string{"--output=csv"}, true, "csv"},
		{[]string{"perps", "snapshot"}, false, ""},
	}
	for _, tc := range cases {
		gotSet, gotVal := scanOutputFlag(tc.args)
		if gotSet != tc.wantSet || gotVal != tc.wantVal {
			t.Fatalf("scanOutputFlag(%v) = (%v, %q), want (%v, %q)", tc.args, gotSet, gotVal, tc.wantSet, tc.wantVal)
		}
	}

	t.Setenv("LAEVITAS_AGENT", "1")
	t.Setenv("LAEVITAS_OUTPUT", "table")
	if shouldEmitJSONError([]string{"perps", "snapshot"}) {
		t.Fatal("LAEVITAS_OUTPUT=table should take precedence over LAEVITAS_AGENT=1")
	}
	if !shouldEmitJSONError([]string{"-ojson", "perps", "snapshot"}) {
		t.Fatal("-ojson flag should take precedence over LAEVITAS_OUTPUT=table")
	}
	if shouldEmitJSONError([]string{"-otable", "perps", "snapshot"}) {
		t.Fatal("-otable flag should disable JSON error output")
	}
}

func TestX402MaxUSDCFlagValidation(t *testing.T) {
	fCap := rootCmd.PersistentFlags().Lookup("x402-max-usdc")
	if fCap == nil {
		t.Fatal("missing global --x402-max-usdc flag")
	}
	fBudget := rootCmd.PersistentFlags().Lookup("x402-max-session-usdc")
	if fBudget == nil {
		t.Fatal("missing global --x402-max-session-usdc flag")
	}
	t.Cleanup(func() {
		_ = rootCmd.PersistentFlags().Set("x402-max-usdc", "")
		_ = rootCmd.PersistentFlags().Set("x402-max-session-usdc", "")
		fCap.Changed = false
		fBudget.Changed = false
		x402MaxUSDC = ""
		x402MaxSessionUSDC = ""
		cmdutil.X402MaxUSDC = ""
		cmdutil.X402MaxSessionUSDC = ""
	})

	if err := rootCmd.PersistentFlags().Set("x402-max-usdc", "2.50"); err != nil {
		t.Fatalf("set valid flag: %v", err)
	}
	if err := rootCmd.PersistentFlags().Set("x402-max-session-usdc", "25.00"); err != nil {
		t.Fatalf("set valid session budget flag: %v", err)
	}
	if err := rootCmd.PersistentPreRunE(rootCmd, nil); err != nil {
		t.Fatalf("valid flags failed PersistentPreRunE: %v", err)
	}
	if cmdutil.X402MaxUSDC != "2.50" || cmdutil.X402MaxSessionUSDC != "25.00" {
		t.Fatalf("got cap=%q budget=%q, want 2.50 / 25.00", cmdutil.X402MaxUSDC, cmdutil.X402MaxSessionUSDC)
	}

	if err := rootCmd.PersistentFlags().Set("x402-max-usdc", "100.01"); err != nil {
		t.Fatalf("set over-ceiling flag: %v", err)
	}
	if err := rootCmd.PersistentPreRunE(rootCmd, nil); err == nil || !strings.Contains(err.Error(), "$100.00") {
		t.Fatalf("expected $100 hard-ceiling error, got: %v", err)
	}

	if err := rootCmd.PersistentFlags().Set("x402-max-usdc", "-1"); err != nil {
		t.Fatalf("set invalid flag: %v", err)
	}
	if err := rootCmd.PersistentPreRunE(rootCmd, nil); err == nil || !strings.Contains(err.Error(), "--x402-max-usdc") {
		t.Fatalf("expected invalid --x402-max-usdc error, got: %v", err)
	}

	_ = rootCmd.PersistentFlags().Set("x402-max-usdc", "1.00")
	if err := rootCmd.PersistentFlags().Set("x402-max-session-usdc", "500.01"); err != nil {
		t.Fatalf("set over-ceiling session budget: %v", err)
	}
	if err := rootCmd.PersistentPreRunE(rootCmd, nil); err == nil || !strings.Contains(err.Error(), "$500.00") {
		t.Fatalf("expected $500 session budget ceiling error, got: %v", err)
	}
}
