//go:build windows

package agyscanner

// isProcessAlive conservatively returns true on Windows so liveness relies on
// the cached dead-port table and short loopback TCP dial.
func isProcessAlive(int) bool {
	return true
}
