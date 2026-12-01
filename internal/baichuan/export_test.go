package baichuan

import "time"

// SetStallTimeout shortens stallTimeout for a test of package baichuan_test,
// and returns the function that puts it back.
func SetStallTimeout(d time.Duration) (restore func()) {
	old := stallTimeout
	stallTimeout = d
	return func() { stallTimeout = old }
}

// SetStrayReset shortens strayReset for a test of package baichuan_test,
// and returns the function that puts it back.
func SetStrayReset(d time.Duration) (restore func()) {
	old := strayReset
	strayReset = d
	return func() { strayReset = old }
}

// SetStaleRejoin shortens staleRejoin for a test of package baichuan_test,
// and returns the function that puts it back.
func SetStaleRejoin(d time.Duration) (restore func()) {
	old := staleRejoin
	staleRejoin = d
	return func() { staleRejoin = old }
}
