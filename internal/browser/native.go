//go:build !js

package browser

import (
	"context"
	"fmt"
)

const Enabled = false

func Current(string) (Session, bool)         { return Session{}, false }
func Load(string) []byte                     { return nil }
func Save(string, []byte)                    {}
func Clear()                                 {}
func CurrentOAuth(string) (OAuthToken, bool) { return OAuthToken{}, false }
func SaveOAuth(OAuthToken)                   {}
func ClearOAuth(string)                      {}
func StartOAuthLogin(context.Context, string) (string, error) {
	return "", fmt.Errorf("browser OAuth login is unavailable")
}
func Login(context.Context, string) (Session, error) {
	return Session{}, fmt.Errorf("browser wallet is unavailable")
}
