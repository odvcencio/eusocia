//go:build !unix

package journal

// ProcessAlive returns false on non-Unix platforms because os.FindProcess alone
// does not establish whether the process is still running.
func ProcessAlive(int) bool {
	return false
}
