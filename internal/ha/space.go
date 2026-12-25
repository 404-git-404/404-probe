package ha

import "404-probe/internal/storage"

// defaultFreeSpace keeps diskFloor free beyond what is about to be written.
func defaultFreeSpace(path string, needed int64) error {
	return storage.CheckHAWorkingSpace(path, diskFloor, needed)
}
