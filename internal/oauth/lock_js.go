//go:build js

package oauth

import "context"

func acquireRefreshFileLock(_ context.Context, _ string) (func(), error) {
	return func() {}, nil
}
