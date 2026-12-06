package connect

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/util/attachment"
	sharedhttp "nekocode/util/http"
)

// maxOutboundImages caps how many referenced images one outbound message
// carries, mirroring the runtime's inbound attachment limit.
const maxOutboundImages = 8

const imagePathStart = `(?:/|[A-Za-z]:[\\/])`

// Backticks and Markdown angle brackets delimit paths containing spaces.
// A bare path must start at a token boundary, so a relative path or URL
// cannot be mistaken for a file on the connector's host.
var imageTokenRe = regexp.MustCompile(
	`\x60(` + imagePathStart + `[^\x60\r\n]+)\x60` +
		`|<(` + imagePathStart + `[^<>\r\n]+)>` +
		`|(?:^|[\s("'\[，。；：、])(` + imagePathStart + `[^\s\x60'"<>()[\]，。；、]+)`,
)

// LocalImagePaths extracts local image file paths mentioned in text: every
// candidate path that exists as a regular file is kept (up to
// MaxImageAttachments). It powers outbound image delivery — a run result
// that references a generated image file sends the picture itself to
// channels that can render images; the path stays in the text for the rest.
func LocalImagePaths(text string) []string {
	if !strings.ContainsAny(text, `/\`) {
		return nil
	}
	var paths []string
	seen := make(map[string]bool)
	for _, match := range imageTokenRe.FindAllStringSubmatch(text, -1) {
		path := cmp.Or(match[1], match[2], strings.TrimRight(match[3], ".,;:!?"))
		if !filepath.IsAbs(path) || strings.HasPrefix(path, "//") {
			continue
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".tif", ".tiff":
		default:
			continue
		}
		if seen[path] {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		seen[path] = true
		paths = append(paths, path)
		if len(paths) >= maxOutboundImages {
			break
		}
	}
	return paths
}

// DownloadImage fetches a remote image URL (IM-platform CDN links) to dst.
// A browser-like User-Agent is set because some CDN hosts reject the default
// Go client signature. The timeout keeps a hanging CDN from stalling the
// inbound message loop that calls this synchronously.
func DownloadImage(ctx context.Context, rawURL, dst string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; NekoCode/1.0)")
	client := &http.Client{Transport: sharedhttp.SharedTransport, Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return sharedhttp.NewHTTPError(resp.StatusCode, string(data))
	}
	return WriteDownloadedImage(dst, resp.Body)
}

// WriteDownloadedImage stores incoming data up to the runtime attachment limit.
// DownloadToTemp removes the partial file if the download fails.
func WriteDownloadedImage(dst string, src io.Reader) error {
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(src, attachment.MaxImageBytes+1))
	if n > attachment.MaxImageBytes {
		err = fmt.Errorf("image exceeds the %d-byte attachment limit", attachment.MaxImageBytes)
	}
	return errors.Join(err, out.Close())
}

// DownloadToTemp saves the result of a download into a uniquely named
// temp file and returns its path. The file outlives the run — the model may
// re-read it later via the image_understand tool — so callers must not
// delete it before adoption. Attach TemporaryImageRelease to the runtime image
// so successful adoption can release this connector-owned copy.
func DownloadToTemp(pattern string, download func(dst string) error) (string, error) {
	tmp, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	path := tmp.Name()
	_ = tmp.Close()
	if err := download(path); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// DownloadImageToTemp downloads a remote image URL to a temp file.
func DownloadImageToTemp(ctx context.Context, rawURL, pattern string) (string, error) {
	return DownloadToTemp(pattern, func(dst string) error {
		return DownloadImage(ctx, rawURL, dst)
	})
}

// AppendMarker appends an image marker to the user text. The first marker of
// a bare image message becomes the whole text; further markers (and markers
// on captioned messages) join on new lines. The marker must appear in Text
// for the runtime's attachment envelope to accept the image.
func AppendMarker(text, marker string) string {
	if text == "" {
		return marker
	}
	return text + "\n" + marker
}

// AppendDownloadedImage keeps the message-specific marker unless it collides
// with the caption or a marker already assigned to another download.
func AppendDownloadedImage(text string, images []controlruntime.ImageAttachment, marker, path string) (string, []controlruntime.ImageAttachment) {
	if strings.Contains(text, marker) {
		marker = protocol.NumberedImageLabels(1, text)[0]
	}
	return AppendMarker(text, marker), append(images, DownloadedImage(marker, path))
}

// DownloadedImage gives an admitted run ownership of this one-shot download.
func DownloadedImage(label, path string) controlruntime.ImageAttachment {
	return controlruntime.ImageAttachment{Label: label, Path: path, Release: TemporaryImageRelease(path), DiscardOnReject: true}
}

// TemporaryImageRelease captures cleanup ownership of a newly downloaded file.
// A replaced path is no longer owned by this download and is left untouched.
func TemporaryImageRelease(path string) func() {
	original, err := os.Lstat(path)
	if err != nil || !original.Mode().IsRegular() {
		return nil
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			current, err := os.Lstat(path)
			if err == nil && os.SameFile(original, current) {
				_ = os.Remove(path)
			}
		})
	}
}

// ReleaseImages cleans up connector-owned downloads that a run did not accept.
// Attachments without a cleanup callback remain owned by their caller.
func ReleaseImages(images []controlruntime.ImageAttachment) {
	for _, image := range images {
		if image.Release != nil {
			image.Release()
		}
	}
}
