package search

import (
	"path"
	"strings"
	"testing"
)

func TestGlobMatcherFastPathMatchesDPExhaustive(t *testing.T) {
	patterns := []string{
		"**/*.go",
		"**/*",
		"**/main.go",
		"**/a",
		"src/**/*.go",
		"src/**/main.go",
		"src/pkg/**/*.ts",
		"src/pkg/**/index.ts",
		"src/**/src",
		"a/b/**/c",
		"a/**/b/**/c",
		"**/a/b",
		"a/**",
		"**",
		"**/*_test.go",
		"**/foo*.go",
		"**/?bar.go",
		"**/*[0-9].go",
		"src/**/*[a-z]*.txt",
		"a/**/.env",
		"**/.git*",
		"a\\*b/**/*.go",
		"src/**/[a-z].go",
		"src/**/*",
	}
	names := []string{
		"main.go",
		"foo.go",
		"foo_test.go",
		"a",
		"src",
		"src/main.go",
		"src/src",
		"src/a/b/main.go",
		"src/a/b/foo_test.go",
		"src/pkg/index.ts",
		"src/pkg/sub/index.ts",
		"src/pkg/sub/file.ts",
		"src_other/main.go",
		"a/b/c",
		"a/b/x/y/c",
		"a/x/b/y/c",
		"a/b",
		"x/a/b",
		".env",
		"a/.env",
		"a/sub/.env",
		".gitignore",
		"sub/.git",
		"sub/.gitignore",
		"xbar.go",
		"sub/1bar.go",
		"sub/foo9.go",
		"sub/fooA.go",
		"src/hello1.txt",
		"src/123.txt",
		"src/a.go",
		"src/sub/z.go",
		"src/sub/ab.go",
		"a*b/main.go",
		"a*b/sub/main.go",
		"中文/目录/main.go",
		"dir with spaces/file_test.go",
	}

	for _, rawPattern := range patterns {
		cleaned := path.Clean(rawPattern)
		parts := strings.Split(cleaned, "/")
		m := newGlobMatcher(parts)
		for _, name := range names {
			for _, isDir := range []bool{false, true} {
				got := m.match(name, isDir)
				want := m.matchDP(name, isDir)
				if got != want {
					t.Errorf("pattern=%q name=%q isDir=%v: fast match=%v, DP=%v",
						rawPattern, name, isDir, got, want)
				}
			}
		}
	}
}
