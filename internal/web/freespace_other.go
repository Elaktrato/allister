//go:build !unix

package web

// freeSpace cannot read the free space here: the disk guard lets every
// upload through.
var freeSpace = func(string) (uint64, bool) { return 0, false }
