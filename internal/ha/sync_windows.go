package ha

// These CLI files do not back a primary on Windows. Files themselves are
// flushed before replacement; Windows has no portable directory fsync.
func syncDir(string) error { return nil }
