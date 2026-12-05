//go:build !unix

package socket

// acquireSeenCommandsLock is a no-op off unix: the agent only ships on
// unix hosts, so there is no flock primitive to use elsewhere. The
// claim set still works there (process-local mutex + atomic rename),
// it just has no inter-process exclusion. See
// seen_commands_lock_unix.go for the real implementation.
func acquireSeenCommandsLock(path string) (func(), error) {
	return func() {}, nil
}
