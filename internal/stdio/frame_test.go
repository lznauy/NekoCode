package stdio

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

type partialWriter struct{ err error }

func (w partialWriter) Write([]byte) (int, error) { return 1, w.err }
func TestFrameWrite(t *testing.T) {
	data := []byte("frame")
	var out bytes.Buffer
	if err := WriteFrame(&out, data); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatal(err)
	}
	if err := WriteFrame(partialWriter{}, data); err != io.ErrShortWrite {
		t.Fatal(err)
	}
	failure := errors.New("closed")
	if err := WriteFrame(partialWriter{failure}, data); err != failure {
		t.Fatal(err)
	}
}
