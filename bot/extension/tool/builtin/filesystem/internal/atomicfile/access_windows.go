package atomicfile

import (
	"encoding/binary"
	"errors"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func preserveAccess(original, tmp *os.File) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(original.Fd()), &info); err != nil {
		return err
	}
	if info.NumberOfLinks != 1 {
		return errHardLinks
	}
	// A rename would discard alternate streams (including the internet
	// zone marker) or filesystem-specific flags such as EFS encryption.
	if info.FileAttributes & ^uint32(windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_ATTRIBUTE_ARCHIVE) != 0 {
		return errors.New("cannot atomically preserve this file's Windows attributes")
	}
	var streams [1024]byte
	err := windows.GetFileInformationByHandleEx(windows.Handle(original.Fd()), windows.FileStreamInfo, &streams[0], uint32(len(streams)))
	if err != nil && !errors.Is(err, windows.ERROR_HANDLE_EOF) {
		return err
	}
	if err == nil {
		// FILE_STREAM_INFO carries the byte length at offset 4 and the UTF-16
		// stream name after two LARGE_INTEGER fields at offset 24.
		const dataStream = ":\x00:\x00$\x00D\x00A\x00T\x00A\x00"
		if binary.LittleEndian.Uint32(streams[:4]) != 0 ||
			binary.LittleEndian.Uint32(streams[4:8]) != uint32(len(dataStream)) ||
			string(streams[24:24+len(dataStream)]) != dataStream {
			return errors.New("cannot atomically preserve alternate file streams")
		}
	}
	access := func(file *os.File) (string, error) {
		d, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.LABEL_SECURITY_INFORMATION)
		if err != nil {
			return "", err
		}
		return d.String(), nil
	}
	source, err := access(original)
	if err != nil {
		return err
	}
	dest, err := access(tmp)
	if err != nil {
		return err
	}
	if source == "" || source != dest {
		return errors.New("cannot atomically preserve original ownership or access controls")
	}
	return nil
}

func changeTime(f *os.File, _ os.FileInfo) (time.Time, error) {
	// FILE_BASIC_INFO contains four LARGE_INTEGER timestamps in 100 ns units.
	var info struct {
		Creation, Access, Write, Change int64
		Attributes, Padding             uint32
	}
	err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return time.Unix(info.Change/1e7, info.Change%1e7*100), err
}

func createNoReplace(staged, path string) error {
	from, err := windows.UTF16PtrFromString(staged)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.MoveFile(from, to)
}

// Windows flushes the staged file and does not fsync directory entries.
func unlistableParentSync(_ *os.File) (func(bool) error, error) {
	return func(bool) error { return nil }, nil
}
