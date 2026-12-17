package stdio

import "io"

// WriteFrame emits a single encoded frame. A partial write leaves the stream
// unusable. Callers own serialization and connection shutdown.
func WriteFrame(w io.Writer, data []byte) error {
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}
