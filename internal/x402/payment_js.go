//go:build js && wasm

package x402

import (
	"fmt"
	"math/big"
	"net/http"
)

const browserPaymentsUnsupportedMsg = "wallet payments are not supported in the browser terminal"

// PaymentClient is a lightweight js/wasm stub. Browser builds never bundle
// private-key signing, the x402 SDK, go-ethereum, or OpenTelemetry.
type PaymentClient struct{}

// NewPaymentClient returns an error in the browser terminal build.
func NewPaymentClient(_ string) (*PaymentClient, error) {
	return nil, fmt.Errorf(browserPaymentsUnsupportedMsg)
}

// NewPaymentClientWithOptions returns an error in the browser terminal build.
func NewPaymentClientWithOptions(_ string, _ PaymentOptions) (*PaymentClient, error) {
	return nil, fmt.Errorf(browserPaymentsUnsupportedMsg)
}

// Address returns an empty string in the browser terminal build.
func (pc *PaymentClient) Address() string { return "" }

// MaxAmountAtomic returns nil in the browser terminal build.
func (pc *PaymentClient) MaxAmountAtomic() *big.Int { return nil }

// SessionBudgetAtomic returns nil in the browser terminal build.
func (pc *PaymentClient) SessionBudgetAtomic() *big.Int { return nil }

// SpentAtomic returns zero in the browser terminal build.
func (pc *PaymentClient) SpentAtomic() *big.Int { return big.NewInt(0) }

// SDKMaxAmountPerPayment returns an empty string in the browser terminal build.
func (pc *PaymentClient) SDKMaxAmountPerPayment() string { return "" }

// AllowedNetworks returns nil in the browser terminal build.
func (pc *PaymentClient) AllowedNetworks() []string { return nil }

// HandlePaymentRequiredForURL always refuses signing in the browser terminal build.
func (pc *PaymentClient) HandlePaymentRequiredForURL(_ *http.Response, _ []byte, _ string) (map[string]string, error) {
	return nil, &PaymentRefusedError{Reason: browserPaymentsUnsupportedMsg}
}
