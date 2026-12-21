package worktree

import (
	"context"
	"crypto/sha1" // Git's default blob format.
	"crypto/sha256"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
)

// The private commit describes final file content, not the staged/unstaged
// split. Compare logical index entries so a Git stat-cache refresh is harmless.
func stagedDigest(ctx context.Context, path string, env []string) (string, error) {
	entries, err := git(ctx, path, nil, env, "ls-files", "--stage", "-v", "-z", "--", ":/")
	if err != nil {
		return "", err
	}
	if reason := snapshotIndexReason(entries); reason != "" {
		return "", fmt.Errorf("unsafe index: %s", reason)
	}
	// ls-files represents both intent-to-add and a staged empty file with
	// the empty blob ID. Only the latter appears in this cached diff.
	staged, err := git(ctx, path, nil, env, "diff", "--cached", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", "--ita-invisible-in-index", "HEAD", "--")
	if err != nil {
		return "", err
	}
	return PatchID(entries) + ":" + PatchID(staged), nil
}

func (l *Lease) checkBaseline(ctx context.Context) error {
	i := l.Info
	// A previous application cannot prove the parent still holds the result.
	if i.AppliedPatchID != "" {
		return fmt.Errorf("previously applied checkout requires explicit removal")
	}
	digest, err := stagedDigest(ctx, i.Path, nil)
	if err != nil {
		return err
	}
	if i.Snapshot {
		if digest != i.IndexDigest {
			return fmt.Errorf("staging area changed or original index cannot be confirmed")
		}
	} else {
		// A plain checkout always starts with its index at HEAD.
		if _, err := git(ctx, i.Path, nil, nil, "diff", "--cached", "--quiet", "--no-ext-diff", "--no-textconv", "--ita-visible-in-index", i.initialHEAD(), "--"); err != nil {
			return fmt.Errorf("cannot confirm original staging area: %w", err)
		}
	}
	return l.checkCheckoutBytes(ctx)
}

func (l *Lease) checkCheckoutBytes(ctx context.Context) error {
	if l.Info.CheckoutDigest == "" {
		return fmt.Errorf("initial checkout bytes not recorded; review before remove <id> --discard")
	}
	current, err := checkoutDigest(ctx, l.Info.Path)
	if err != nil {
		return err
	}
	if current != l.Info.CheckoutDigest {
		return fmt.Errorf("checkout files changed since creation; review before remove <id> --discard")
	}
	return nil
}

// A Git tree contains normalized blobs. Fingerprint the actual checkout,
// including ignored files, in WalkDir's stable path order. NUL separates
// names from entries even when a path contains tabs or newlines.
func checkoutDigest(ctx context.Context, root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == ".git" {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry, err := blobEntry(ctx, path, info, sha256.Size*2)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%s\x00", filepath.ToSlash(rel), entry)
		return nil
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func blobHash(size int64, oidLength int) hash.Hash {
	var h hash.Hash = sha1.New()
	if oidLength == 64 {
		h = sha256.New()
	}
	fmt.Fprintf(h, "blob %d\x00", size)
	return h
}

func blobEntry(ctx context.Context, path string, info os.FileInfo, oidLength int) (string, error) {
	mode := "100644"
	var r io.Reader
	size := info.Size()
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		mode, r, size = "120000", strings.NewReader(target), int64(len(target))
	case info.Mode().IsRegular():
		f, err := fs.OpenRegularFile(path)
		if err != nil {
			return "", err
		}
		defer cleanup.Close(f)
		stop := context.AfterFunc(ctx, func() { _ = f.Close() })
		defer stop()
		r = f
		if info.Mode()&0100 != 0 {
			mode = "100755"
		}
	default:
		return "", fmt.Errorf("unexpected file type at %q", path)
	}
	h := blobHash(size, oidLength)
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s blob %x", mode, h.Sum(nil)), nil
}
