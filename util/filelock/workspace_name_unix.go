//go:build unix && !darwin && !linux

package filelock

func workspaceName(path string) string { return path }
