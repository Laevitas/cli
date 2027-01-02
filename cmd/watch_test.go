package cmd

import (
	"fmt"
	"testing"

	"github.com/laevitas/cli/internal/api"
)

func TestWatchStopsOnlyForAPaymentError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{fmt.Errorf("offline"), false},
		{&api.APIError{StatusCode: 503}, false},
		{&api.NetworkError{Err: fmt.Errorf("offline")}, false},
		{&api.PaymentError{StatusCode: 402, CodeStr: api.ErrCodePaymentRejected}, true},
		{&api.PaymentError{StatusCode: 404, CodeStr: api.ErrCodePaymentRejected}, true},
		{&api.PaymentError{StatusCode: 409, CodeStr: api.ErrCodePaymentUnconfirmed}, true},
	} {
		if got := isPaymentError(tc.err); got != tc.want {
			t.Errorf("isPaymentError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
