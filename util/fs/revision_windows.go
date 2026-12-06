package fs

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// FileRevision identifies the open file and its current contents for disposable indexes.
// Empty values indicate that the filesystem could not supply a revision.
func FileRevision(f *os.File) (identity, revision string) {
	h := windows.Handle(f.Fd())
	var id windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &id) != nil {
		return "", ""
	}
	// FILE_BASIC_INFO contains four LARGE_INTEGER times followed by attributes.
	var basic struct {
		Creation, Access, Write, Change int64
		Attributes, Padding             uint32
	}
	if windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))) != nil {
		return "", ""
	}
	identity = fmt.Sprintf("%d:%d:%d", id.VolumeSerialNumber, id.FileIndexHigh, id.FileIndexLow)
	return identity, fmt.Sprintf("%s:%d:%d:%d:%d", identity, id.FileSizeHigh, id.FileSizeLow, basic.Change, basic.Write)
}
