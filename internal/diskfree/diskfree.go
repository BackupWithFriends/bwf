// Package diskfree tells how much space is free on the disk that holds a
// path (contracts §28.7.2). It is used by bwf doctor.
package diskfree

// Free returns the bytes free for an ordinary user and the disk's total
// size, for the disk holding path. The path must exist.
func Free(path string) (free, total uint64, err error) {
	return freeSpace(path)
}
