//go:build !windows

package executor

func validateLocalImagePath(string) error { return nil }
