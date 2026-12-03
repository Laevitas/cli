package cmd

import (
	"fmt"
	"strings"
	"testing"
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
