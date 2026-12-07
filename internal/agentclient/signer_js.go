//go:build js && wasm

package agentclient

import "fmt"

func walletAddressFromPrivateKey(_ string) (string, error) {
	return "", fmt.Errorf("local wallet private keys are not supported in the browser terminal")
}

func signPersonalMessage(_, _ string) (string, error) {
	return "", fmt.Errorf("local wallet private keys are not supported in the browser terminal")
}
