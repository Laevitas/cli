//go:build js

package cmd

import "context"

func loginSignalContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithCancel(parent)
}
