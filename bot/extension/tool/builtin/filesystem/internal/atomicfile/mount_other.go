//go:build !linux

package atomicfile

func isFileMount(string) bool { return false }
