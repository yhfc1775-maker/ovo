//go:build unix

package socket

import (
	"os"
	"syscall"
)

// acquireSeenCommandsLock takes an advisory flock on the lock file next
// to the claim-set path (D-NEW-04). The lock is always exclusive: the
// claim set's read-modify-write must be atomic across processes, not
// just across goroutines in this process — two agent processes sharing
// one binary directory (a second copy started by hand, an old process
// not yet dead) each hold their own in-memory claim map, so a
// process-local mutex alone lets the later writer overwrite the
// earlier writer's claims with its own stale snapshot and reopen the
// replay window for the lost requestIds.
//
// The returned func releases the lock and closes the lock file; call
// it with defer. A non-nil error means the lock could not be taken at
// all — callers that persist must fail closed on it, never write
// unlocked.
func acquireSeenCommandsLock(path string) (func(), error) {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
