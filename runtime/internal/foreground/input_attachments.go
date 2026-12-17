package foreground

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"nekocode/internal/attachment"
	utilfs "nekocode/internal/fs"
	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

const MaxImageAttachments = protocol.MaxImageAttachments

// Defer finish(false) immediately and call finish(true) on acceptance. Only
// the first call owns the copies, even if a recipient or release hook panics.
func (r *Runtime) stageImageAttachments(ctx context.Context, input core.Input) (core.Input, func(bool), error) {
	input.Images = protocol.ValidImageAttachments(input.Text, input.Images)
	if len(input.Images) == 0 {
		return input, func(bool) {}, nil
	}
	type stagedImage struct {
		path    string
		release func()
	}
	var staged []stagedImage
	finish := func(accepted bool) {
		copies := staged
		staged = nil
		for _, image := range copies {
			if !accepted {
				_ = attachment.DeleteImage(image.path)
			} else if image.release != nil {
				image.release()
			}
		}
	}
	var sessionID string
	if current := r.services.Sessions.CurrentSessionID; current != nil {
		sessionID = current()
	}
	dir, err := attachment.ImageDir(sessionID)
	if sessionID == "" || err != nil {
		if slices.ContainsFunc(input.Images, func(img core.ImageAttachment) bool { return img.DiscardOnReject }) {
			return input, finish, fmt.Errorf("cannot save downloaded image: session attachment storage unavailable")
		}
		return input, finish, nil
	}
	// The filtered slice is private to this delivery. Leave the draft intact.
	for i, img := range input.Images {
		if strings.HasPrefix(img.Path, dir+string(os.PathSeparator)) {
			continue
		}
		data, err := utilfs.ReadRegularFile(ctx, img.Path, attachment.MaxImageBytes)
		if err != nil {
			if img.DiscardOnReject || errors.Is(err, utilfs.ErrNotRegular) || errors.Is(err, utilfs.ErrFileTooLarge) || ctx.Err() != nil {
				return input, finish, fmt.Errorf("read image attachment: %w", err)
			}
			continue
		}
		stored, err := attachment.SaveImage(sessionID, data)
		if err != nil {
			if img.DiscardOnReject {
				return input, finish, fmt.Errorf("save downloaded image: %w", err)
			}
			continue
		}
		input.Images[i] = core.ImageAttachment{Label: img.Label, Path: stored}
		staged = append(staged, stagedImage{path: stored, release: img.Release})
	}
	return input, finish, nil
}
