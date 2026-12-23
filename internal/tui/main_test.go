package tui

// The number of loads that run at once follows the machine's cores. Tests that
// need several in flight get the same number everywhere.
func init() { MaxStartupConcurrent = 4 }
