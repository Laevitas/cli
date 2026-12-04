//go:build windows

package oauth

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

const (
	lockPollInterval        = 25 * time.Millisecond
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
	errLockViolation        = syscall.Errno(33) // ERROR_LOCK_VIOLATION
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modKernel32.NewProc("LockFileEx")
	procUnlockFileEx = modKernel32.NewProc("UnlockFileEx")
)

// acquireRefreshFileLock acquires an exclusive cross-process Windows file lock
// on lockPath via LockFileEx, polling non-blockingly so context cancellation
// can abort waiting cleanly.
func acquireRefreshFileLock(ctx context.Context, lockPath string) (func(), error) {
	dir := filepath.Dir(lockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating OAuth lock directory: %w", err)
	}

	// #nosec G304 -- lockPath is derived from config.Dir() plus a deterministic sha256 prefix.
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening OAuth refresh lock file: %w", err)
	}

	handle := syscall.Handle(f.Fd())
	for {
		var ol syscall.Overlapped
		r1, _, callErr := procLockFileEx.Call(
			uintptr(handle),
			uintptr(lockfileExclusiveLock|lockfileFailImmediately),
			0,
			1,
			0,
			uintptr(unsafe.Pointer(&ol)),
		)
		if r1 != 0 {
			return func() {
				var unlockOL syscall.Overlapped
				_, _, _ = procUnlockFileEx.Call(
					uintptr(handle),
					0,
					1,
					0,
					uintptr(unsafe.Pointer(&unlockOL)),
				)
				_ = f.Close()
			}, nil
		}
		if callErr != errLockViolation {
			_ = f.Close()
			return nil, fmt.Errorf("acquiring OAuth refresh lock: %w", callErr)
		}

		timer := time.NewTimer(lockPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = f.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
