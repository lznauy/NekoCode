package foreground

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/util/attachment"
	utilfs "nekocode/util/fs"
)

const MaxImageAttachments = protocol.MaxImageAttachments

// Staging keeps connector downloads available until the recipient accepts
// the message. A rejected submission discards only the newly copied files.
func (r *Runtime) stageImageAttachments(ctx context.Context, input core.Input) (core.Input, func(bool), error) {
	type stagedImage struct {
		path    string
		release func()
	}
	var staged []stagedImage
	finish := func(accepted bool) {
		for _, image := range staged {
			if !accepted {
				_ = attachment.DeleteImage(image.path)
			} else if image.release != nil {
				image.release()
			}
		}
	}
	if len(input.Images) == 0 {
		return input, finish, nil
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
	adopted := append([]core.ImageAttachment(nil), input.Images...)
	for i, img := range adopted {
		if img.Path == "" || strings.HasPrefix(img.Path, dir+string(os.PathSeparator)) {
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
		adopted[i] = core.ImageAttachment{Label: img.Label, Path: stored}
		staged = append(staged, stagedImage{path: stored, release: img.Release})
	}
	input.Images = adopted
	return input, finish, nil
}
