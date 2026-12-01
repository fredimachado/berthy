package state

// OpenForTest opens a disposable state store without durable SQLite flushes.
// It is for tests only.
func OpenForTest(stateDir, keyFile, environment string) (*Store, error) {
	return open(stateDir, keyFile, environment, "OFF")
}
