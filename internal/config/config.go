package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/laevitas/cli/internal/browser"
)

const (
	DefaultBaseURL  = "https://apiv2.laevitas.ch"
	DefaultExchange = "deribit"
	DefaultOutput   = "auto" // auto = table if TTY, json if piped
	DefaultLimit    = 100

	configDirName  = "laevitas"
	configFileName = "config.json"
)

// Auth type constants for choosing default authentication method.
const (
	AuthTypeAuto     = "auto"     // API key, then OAuth session, otherwise x402 wallet
	AuthTypeAPIKey   = "api-key"  // Always use API key
	AuthTypeOAuth    = "oauth"    // Always use OAuth Bearer session (from `laevitas login`)
	AuthTypeCredits  = "credits"  // Spend prepaid credits without authorizing on-chain payments
	AuthTypeX402     = "x402"     // Always use x402 wallet payment
	AuthTypeInternal = "internal" // In-cluster service token via X-Internal-Service
)

// Config holds all CLI configuration.
type Config struct {
	APIKey             string `json:"api_key,omitempty"`
	BaseURL            string `json:"base_url,omitempty"`
	Exchange           string `json:"exchange,omitempty"`
	Output             string `json:"output,omitempty"`
	WalletKey          string `json:"wallet_key,omitempty"`            // EVM private key for x402 payments
	X402MaxUSDC        string `json:"x402_max_usdc,omitempty"`         // Max USDC per automatic x402 payment (default "1.00", hard max "100.00")
	X402MaxSessionUSDC string `json:"x402_max_session_usdc,omitempty"` // Max cumulative USDC per CLI process for automatic x402 payments (default 5x cap, hard max "500.00")
	Auth               string `json:"auth,omitempty"`                  // "auto", "api-key", "oauth", "credits", or "x402"
	InternalToken      string `json:"-"`                               // In-cluster token (env-only, never serialized)
	APIKeyFromEnv      bool   `json:"-"`                               // True when APIKey came from LAEVITAS_API_KEY
	AuthFromEnv        bool   `json:"-"`                               // True when Auth came from LAEVITAS_AUTH
	BaseURLFromEnv     bool   `json:"-"`                               // True when BaseURL came from LAEVITAS_BASE_URL / LAEVITAS_API_BASE_URL
	BrowserWallet      string `json:"-"`
	BrowserCreditToken string `json:"-"`
}

// configDir returns ~/.config/laevitas/
func configDir() (string, error) {
	if path := os.Getenv("LAEVITAS_CONFIG_DIR"); path != "" {
		return filepath.Abs(path)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, ".config", configDirName), nil
}

// configPath returns the full path to config.json.
func configPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, configFileName), nil
}

// Path returns the full path to the config.json file (or empty + error
// if the user's home dir can't be resolved). Public wrapper around the
// internal configPath so doctor and other introspection callers can
// surface the path in their reports.
func Path() (string, error) {
	return configPath()
}

// Dir returns the full path to the laevitas config directory (~/.config/laevitas
// or LAEVITAS_CONFIG_DIR).
func Dir() (string, error) {
	return configDir()
}

// Load reads config from disk, falling back to defaults.
// Environment variables override file values:
//
//	LAEVITAS_API_KEY, LAEVITAS_BASE_URL, LAEVITAS_API_BASE_URL,
//	LAEVITAS_INTERNAL_TOKEN, LAEVITAS_EXCHANGE, LAEVITAS_OUTPUT
func Load() (*Config, error) {
	cfg := &Config{
		BaseURL: DefaultBaseURL,
		Output:  DefaultOutput,
	}

	// Read file if it exists
	path, err := configPath()
	if err == nil {
		// #nosec G304 -- path is derived from os.UserHomeDir plus constant
		// ".config/laevitas/config.json"; no user-controlled path segment.
		data, readErr := os.ReadFile(path)
		if readErr == nil {
			_ = json.Unmarshal(data, cfg)
		}
	}

	// Env overrides
	if v := os.Getenv("LAEVITAS_API_KEY"); v != "" {
		cfg.APIKey = v
		cfg.APIKeyFromEnv = true
	}
	if v := os.Getenv("LAEVITAS_BASE_URL"); v != "" {
		cfg.BaseURL = v
		cfg.BaseURLFromEnv = true
	}
	if v := os.Getenv("LAEVITAS_API_BASE_URL"); v != "" {
		cfg.BaseURL = v
		cfg.BaseURLFromEnv = true
	}
	if v := os.Getenv("LAEVITAS_EXCHANGE"); v != "" {
		cfg.Exchange = v
	}
	if v := os.Getenv("LAEVITAS_OUTPUT"); v != "" {
		cfg.Output = v
	}
	if v := os.Getenv("LAEVITAS_WALLET_KEY"); v != "" {
		cfg.WalletKey = v
	}
	if v := os.Getenv("LAEVITAS_X402_MAX_USDC"); v != "" {
		cfg.X402MaxUSDC = v
	}
	if v := os.Getenv("LAEVITAS_X402_MAX_SESSION_USDC"); v != "" {
		cfg.X402MaxSessionUSDC = v
	}
	if v := os.Getenv("LAEVITAS_AUTH"); v != "" {
		cfg.Auth = v
		cfg.AuthFromEnv = true
	}
	if !browser.Enabled {
		if v := os.Getenv("LAEVITAS_INTERNAL_TOKEN"); v != "" {
			cfg.InternalToken = v
		}
	}

	if browser.Enabled {
		// These credentials exist only in the browser tab and are never serialized.
		cfg.APIKey, cfg.WalletKey, cfg.InternalToken = "", "", ""
		cfg.Auth = AuthTypeAuto
		if session, ok := browser.Current(cfg.BaseURL); ok {
			cfg.BrowserWallet, cfg.BrowserCreditToken = session.Wallet, session.CreditToken
		}
	}
	return cfg, nil
}

// ─── Credit token storage (x402) ────────────────────────────────────────────

const creditTokenFile = "x402-token"

// LoadCreditToken reads the cached x402 credit token from disk.
func LoadCreditToken() string {
	dir, err := configDir()
	if err != nil {
		return ""
	}
	// #nosec G304 -- creditTokenFile is a constant under the fixed config dir.
	data, err := os.ReadFile(filepath.Join(dir, creditTokenFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// SaveCreditToken writes the x402 credit token to disk.
func SaveCreditToken(token string) error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, creditTokenFile), []byte(token), 0600)
}

// ClearCreditToken removes the cached x402 credit token.
func ClearCreditToken() {
	dir, err := configDir()
	if err != nil {
		return
	}
	os.Remove(filepath.Join(dir, creditTokenFile))
}

// Save writes config to disk.
func Save(cfg *Config) error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("cannot create config directory: %w", err)
	}

	// #nosec G117 -- config intentionally persists API/wallet keys locally;
	// Save writes the file with 0600 permissions below.
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}

	path := filepath.Join(dir, configFileName)
	return os.WriteFile(path, data, 0600)
}

// MaskKey returns a masked version of the API key for display.
func MaskKey(key string) string {
	if len(key) <= 8 {
		return "****"
	}
	return key[:4] + "..." + key[len(key)-4:]
}
