package cmd

import (
	"fmt"
	"testing"

	"github.com/laevitas/cli/internal/api"
)

func TestWatchStopsOnlyForAPaymentThatIsNotConfirmed(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{fmt.Errorf("offline"), false},
		{&api.PaymentError{StatusCode: 402, CodeStr: api.ErrCodePaymentRejected}, false},
		{&api.PaymentError{StatusCode: 409, CodeStr: api.ErrCodePaymentUnconfirmed}, true},
	} {
		if got := isUnconfirmedPayment(tc.err); got != tc.want {
			t.Errorf("isUnconfirmedPayment(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
