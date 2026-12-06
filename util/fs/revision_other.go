//go:build !unix && !windows

package fs

import "os"

// FileRevision returns empty tokens on platforms without a file change identifier.
func FileRevision(*os.File) (string, string) { return "", "" }
