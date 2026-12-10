//go:build !linux

package daemon

// The daemon runs only on Linux; these keep the binary building elsewhere.

func memoryBytes() uint64 { return 0 }

func diskBytes(string) (total, free uint64) { return 0, 0 }
