package x402

import (
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strings"
	"sync"
)

const (
	// NetworkBaseMainnet is the CAIP-2 identifier for Base mainnet.
	NetworkBaseMainnet = "eip155:8453"
	// NetworkBaseSepolia is the CAIP-2 identifier for Base Sepolia testnet.
	NetworkBaseSepolia = "eip155:84532"

	// USDCBaseMainnet is the canonical USDC ERC-20 contract on Base mainnet.
	USDCBaseMainnet = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"
	// USDCBaseSepolia is the canonical USDC ERC-20 contract on Base Sepolia.
	USDCBaseSepolia = "0x036cbd53842c5426634e7929541ec2318f3dcf7e"

	// DefaultMaxUSDC is the default per-payment USDC cap for automatic 402 flows.
	DefaultMaxUSDC = "1.00"
	// DefaultSessionBudgetMultiplier is the default ratio of per-process budget to per-payment cap (5x).
	DefaultSessionBudgetMultiplier = 5
	// MaxPaymentTimeoutSeconds is the maximum allowed EIP-3009 authorization timeout (10 minutes).
	MaxPaymentTimeoutSeconds = 600
)

var (
	// DefaultMaxAmountAtomic is DefaultMaxUSDC in 6-decimal atomic USDC units ($1.00).
	DefaultMaxAmountAtomic = big.NewInt(1_000_000)
	// WarnMaxAmountAtomic is the threshold above which an automatic cap warning is emitted ($10.00).
	WarnMaxAmountAtomic = big.NewInt(10_000_000)
	// HardMaxAmountAtomic is the hard ceiling for automatic per-payment caps ($100.00).
	HardMaxAmountAtomic = big.NewInt(100_000_000)
	// HardMaxSessionBudgetAtomic is the hard ceiling for per-process automatic spend budgets ($500.00).
	HardMaxSessionBudgetAtomic = big.NewInt(500_000_000)

	usdcDecimalPattern  = regexp.MustCompile(`^(0|[1-9][0-9]{0,7})(\.[0-9]{1,6})?$`)
	atomicAmountPattern = regexp.MustCompile(`^\d+$`)
	evmAddressPattern   = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

	canonicalUSDCByNetwork = map[string]string{
		NetworkBaseMainnet: USDCBaseMainnet,
		NetworkBaseSepolia: USDCBaseSepolia,
	}

	processSpendMu     sync.Mutex
	processSpentAtomic = big.NewInt(0)

	capWarnMu   sync.Mutex
	capWarnDone bool
)

// ResetProcessSpendTracker resets the process-wide automatic 402 spend tracker
// and one-time cap warning state. Intended for tests.
func ResetProcessSpendTracker() {
	processSpendMu.Lock()
	processSpentAtomic = big.NewInt(0)
	processSpendMu.Unlock()

	capWarnMu.Lock()
	capWarnDone = false
	capWarnMu.Unlock()
}

// ProcessSpentAtomic returns a copy of the cumulative automatic 402 spend recorded
// in the current process.
func ProcessSpentAtomic() *big.Int {
	processSpendMu.Lock()
	defer processSpendMu.Unlock()
	return new(big.Int).Set(processSpentAtomic)
}

// PaymentRefusedError is returned when a 402 payment challenge fails pre-signing
// or post-signing security validation (amount cap, per-process budget, timeout,
// permit2 extra, asset, chain, scheme, version, or resource URL).
// No payment signature is ever returned when this error is returned.
type PaymentRefusedError struct {
	Reason string
}

func (e *PaymentRefusedError) Error() string {
	return e.Reason
}

// PaymentOptions configures x402 signing constraints.
type PaymentOptions struct {
	// MaxAmountAtomic caps any single payment in 6-decimal atomic USDC units.
	// Nil defaults to DefaultMaxAmountAtomic ($1.00 = 1_000_000).
	// A non-nil value <= 0 is rejected. Unless AllowExceedHardCap is true, values
	// above HardMaxAmountAtomic ($100.00) are rejected.
	MaxAmountAtomic *big.Int

	// AllowExceedHardCap permits MaxAmountAtomic above HardMaxAmountAtomic ($100.00).
	// Intended strictly for explicit interactive checkouts (`agent pay --max-usdc`),
	// never for automatic 402 flows.
	AllowExceedHardCap bool

	// SessionBudgetAtomic caps cumulative automatic 402 spend in 6-decimal atomic
	// USDC units. Nil defaults to DefaultSessionBudget(MaxAmountAtomic) (5x cap).
	// Ignored when DisableSessionBudget is true.
	SessionBudgetAtomic *big.Int

	// DisableSessionBudget disables cumulative budget tracking (used for explicit
	// `agent pay` checkouts that enforce their own quote + --max-usdc confirmation).
	DisableSessionBudget bool

	// UseProcessBudget tracks cumulative spend against the process-wide tracker so
	// creating multiple API clients in one process cannot bypass the budget.
	UseProcessBudget bool

	// AllowTestnet enables Base Sepolia (eip155:84532) alongside Base mainnet.
	// Must remain false for production origins.
	AllowTestnet bool

	// AllowedNetworks optionally pins the exact Base CAIP-2 networks allowed for
	// signing (must be a subset of eip155:8453 and, when AllowTestnet is true,
	// eip155:84532). Wildcards and foreign networks are rejected.
	AllowedNetworks []string
}

// ParseUSDCAtomic parses a strict positive decimal USDC string (up to 6 fractional
// digits, e.g. "1", "1.00", "0.25", "0.000001") into 6-decimal atomic units.
func ParseUSDCAtomic(value string) (*big.Int, error) {
	if !usdcDecimalPattern.MatchString(value) {
		return nil, fmt.Errorf("must be a positive decimal with at most six fractional digits")
	}
	parts := strings.Split(value, ".")
	fraction := ""
	if len(parts) == 2 {
		fraction = parts[1]
	}
	n, ok := new(big.Int).SetString(parts[0]+fraction+strings.Repeat("0", 6-len(fraction)), 10)
	if !ok || n.Sign() <= 0 {
		return nil, fmt.Errorf("must be greater than zero")
	}
	return n, nil
}

// ParseAutomaticCapUSDC parses an automatic 402 per-payment cap string and enforces
// the hard ceiling HardMaxAmountAtomic ($100.00 USDC).
func ParseAutomaticCapUSDC(value string) (*big.Int, error) {
	n, err := ParseUSDCAtomic(value)
	if err != nil {
		return nil, err
	}
	if n.Cmp(HardMaxAmountAtomic) > 0 {
		return nil, fmt.Errorf(
			"exceeds hard maximum automatic cap of %s USDC (%s); use `laevitas agent quote` and `laevitas agent pay --max-usdc` for larger purchases",
			FormatAtomicUSDC(HardMaxAmountAtomic),
			HardMaxAmountAtomic.String(),
		)
	}
	return n, nil
}

// ParseSessionBudgetUSDC parses a per-process automatic 402 spend budget string
// and enforces HardMaxSessionBudgetAtomic ($500.00 USDC).
func ParseSessionBudgetUSDC(value string) (*big.Int, error) {
	n, err := ParseUSDCAtomic(value)
	if err != nil {
		return nil, err
	}
	if n.Cmp(HardMaxSessionBudgetAtomic) > 0 {
		return nil, fmt.Errorf(
			"exceeds hard maximum per-process budget of %s USDC (%s)",
			FormatAtomicUSDC(HardMaxSessionBudgetAtomic),
			HardMaxSessionBudgetAtomic.String(),
		)
	}
	return n, nil
}

// DefaultSessionBudget returns the default per-process spend budget (5x cap,
// bounded by HardMaxSessionBudgetAtomic).
func DefaultSessionBudget(maxAmountAtomic *big.Int) *big.Int {
	base := DefaultMaxAmountAtomic
	if maxAmountAtomic != nil && maxAmountAtomic.Sign() > 0 {
		base = maxAmountAtomic
	}
	budget := new(big.Int).Mul(base, big.NewInt(DefaultSessionBudgetMultiplier))
	if budget.Cmp(HardMaxSessionBudgetAtomic) > 0 {
		return new(big.Int).Set(HardMaxSessionBudgetAtomic)
	}
	return budget
}

// AutomaticCapWarning returns a warning string when an automatic per-payment cap
// exceeds WarnMaxAmountAtomic ($10.00), or an empty string otherwise.
func AutomaticCapWarning(capAtomic *big.Int) string {
	if capAtomic == nil || capAtomic.Cmp(WarnMaxAmountAtomic) <= 0 {
		return ""
	}
	return fmt.Sprintf(
		"Warning: automatic x402 per-payment cap is set to %s USDC (above %s recommended limit).",
		FormatAtomicUSDC(capAtomic),
		FormatAtomicUSDC(WarnMaxAmountAtomic),
	)
}

// WarnAutomaticCapOnce writes AutomaticCapWarning(capAtomic) to w (expected to be
// os.Stderr, never stdout) at most once per process invocation.
func WarnAutomaticCapOnce(w io.Writer, capAtomic *big.Int) {
	msg := AutomaticCapWarning(capAtomic)
	if msg == "" || w == nil {
		return
	}
	capWarnMu.Lock()
	if capWarnDone {
		capWarnMu.Unlock()
		return
	}
	capWarnDone = true
	capWarnMu.Unlock()
	fmt.Fprintln(w, msg)
}

// FormatAtomicUSDC formats 6-decimal atomic USDC units into a human-readable
// USD string (e.g. 1000000 -> "$1.00", 50000000 -> "$50.00", 1 -> "$0.000001")
// that also round-trips losslessly through x402 SDK SpendControls.MaxAmountPerPayment.
func FormatAtomicUSDC(atomic *big.Int) string {
	if atomic == nil {
		return "$0.00"
	}
	neg := atomic.Sign() < 0
	abs := new(big.Int).Abs(atomic)
	scale := big.NewInt(1_000_000)
	whole, rem := new(big.Int).QuoRem(abs, scale, new(big.Int))
	frac := fmt.Sprintf("%06d", rem.Int64())
	frac = strings.TrimRight(frac, "0")
	if len(frac) < 2 {
		frac += strings.Repeat("0", 2-len(frac))
	}
	prefix := "$"
	if neg {
		prefix = "-$"
	}
	return prefix + whole.String() + "." + frac
}
