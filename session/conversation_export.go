package session

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/protocol"
	"nekocode/provider/types"
)

// ExportConversation streams the manifest's committed transcript prefix. v3
// and v4 share that journal format. Some v3 sessions committed their only
// conversation to the active slot instead of the journal.
func ExportConversation(ctx context.Context, id string, out io.Writer) error {
	if err := fs.ValidateSessionID(id); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	sessions, err := os.OpenRoot(dir())
	if err != nil {
		return err
	}
	defer cleanup.Close(sessions)
	root, err := sessions.OpenRoot(id)
	if err != nil {
		return err
	}
	defer cleanup.Close(root)
	manifest, err := fs.OpenRegularFileAt(root, "session.json")
	if err != nil {
		return err
	}
	defer cleanup.Close(manifest)
	var header struct {
		ID            string          `json:"id"`
		FormatVersion int             `json:"format_version"`
		TranscriptSeq int             `json:"transcript_seq"`
		Messages      json.RawMessage `json:"messages"`
	}
	decoder := json.NewDecoder(manifest)
	if err := decoder.Decode(&header); err != nil {
		return fmt.Errorf("read session manifest: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF || header.ID != id || header.TranscriptSeq < 0 {
		return fmt.Errorf("invalid session manifest for %q", id)
	}
	if header.FormatVersion != 3 && header.FormatVersion != currentSnapshotVersion {
		return fmt.Errorf("dialogue export supports v3 and v%d, found v%d", currentSnapshotVersion, header.FormatVersion)
	}
	// A truncated JSON array must not be reported as a complete export.
	out = io.MultiWriter(out)
	separator := "[\n"
	writeMessage := func(seq int, message types.Message) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if message.Role == "" {
			return fmt.Errorf("invalid committed message role at record %d", seq)
		}
		text := message.PublicAssistantText()
		if message.IsPublicUserInput() {
			text = protocol.VisibleInputText(message.Content)
		}
		if text == "" {
			return nil
		}
		if _, err := io.WriteString(out, separator); err != nil {
			return err
		}
		row, err := json.Marshal(struct {
			Sequence int    `json:"sequence"`
			Role     string `json:"role"`
			Content  string `json:"content"`
		}{seq, message.Role, text})
		if err != nil {
			return err
		}
		if _, err := out.Write(row); err != nil {
			return err
		}
		separator = ",\n"
		return nil
	}
	switch {
	case header.TranscriptSeq > 0:
		err = exportJournal(ctx, root, header.TranscriptSeq, writeMessage)
	case header.FormatVersion == 3:
		err = exportV3Slot(root, header.Messages, writeMessage)
	}
	if err != nil {
		return err
	}
	if separator == "[\n" {
		_, err = io.WriteString(out, "[]\n")
	} else {
		_, err = io.WriteString(out, "\n]\n")
	}
	return err
}

func exportV3Slot(root *os.Root, raw json.RawMessage, writeMessage func(int, types.Message) error) error {
	ref := messageRef{Slot: -1, Count: -1}
	if err := json.Unmarshal(raw, &ref); err != nil {
		return fmt.Errorf("read v3 session messages reference: %w", err)
	}
	if err := ref.validate(); err != nil {
		return err
	}
	f, err := fs.OpenRegularFileAt(root, messagesPath("", ref.Slot))
	if err != nil {
		return err
	}
	defer cleanup.Close(f)
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	messages, err := decodeMessageSlot(data, ref)
	if err != nil {
		return err
	}
	for i, m := range messages {
		if err := writeMessage(i+1, m); err != nil {
			return err
		}
	}
	return nil
}

func exportJournal(ctx context.Context, root *os.Root, count int, writeMessage func(int, types.Message) error) error {
	// Later appends and unconfirmed crash tails are outside the watermark.
	file, err := fs.OpenRegularFileAt(root, transcriptFileName)
	if err != nil {
		return err
	}
	defer cleanup.Close(file)
	scanner := transcriptScanner(file)
	for seq := 1; seq <= count; seq++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !scanner.Scan() {
			err := scanner.Err()
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return fmt.Errorf("read committed transcript record %d: %w", seq, err)
		}
		var r transcriptRecord
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil || r.Seq != seq {
			return fmt.Errorf("invalid committed transcript record %d", seq)
		}
		if err := writeMessage(seq, r.Message); err != nil {
			return err
		}
	}
	return nil
}
