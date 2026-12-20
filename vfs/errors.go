package vfs

import (
	"errors"
	"fmt"
	stdfs "io/fs"
	"os"
	"syscall"
	"unicode/utf8"

	"github.com/regularkevvv/gomonty"
)

type decodeError string

func (e decodeError) Error() string { return string(e) }
func (e decodeError) Unwrap() error { return syscall.EILSEQ }

// Python reports a byte offset, including for a valid multibyte prefix.
func invalidUTF8(data []byte) error {
	for start := 0; start < len(data); {
		r, n := utf8.DecodeRune(data[start:])
		if r != utf8.RuneError || n != 1 {
			start += n
			continue
		}
		first := data[start]
		reason := "invalid start byte"
		if first >= 0xc2 && first <= 0xf4 {
			reason = "invalid continuation byte"
			if !utf8.FullRune(data[start:]) {
				reason = "unexpected end of data"
			}
		}
		end := start + 1
		for end < len(data) && !utf8.FullRune(data[start:end+1]) {
			end++
		}
		if end > start+1 {
			return decodeError(fmt.Sprintf("'utf-8' codec can't decode bytes in position %d-%d: %s", start, end-1, reason))
		}
		return decodeError(fmt.Sprintf("'utf-8' codec can't decode byte 0x%02x in position %d: %s", first, start, reason))
	}
	return syscall.EILSEQ
}

func mapError(err error) monty.Exception {
	if err == nil {
		return monty.Exception{Type: "RuntimeError"}
	}
	var kind, reason string
	switch {
	case errors.Is(err, syscall.EISDIR):
		kind, reason = "IsADirectoryError", "[Errno 21] Is a directory"
	case errors.Is(err, syscall.ENOTDIR):
		kind, reason = "NotADirectoryError", "[Errno 20] Not a directory"
	case errors.Is(err, syscall.ENOTEMPTY):
		kind, reason = "OSError", "[Errno 39] Directory not empty"
	case errors.Is(err, syscall.ENAMETOOLONG):
		kind, reason = "OSError", "[Errno 36] File name too long"
	case errors.Is(err, stdfs.ErrNotExist):
		kind, reason = "FileNotFoundError", "[Errno 2] No such file or directory"
	case errors.Is(err, stdfs.ErrExist):
		kind, reason = "FileExistsError", "[Errno 17] File exists"
	case errors.Is(err, stdfs.ErrPermission):
		kind, reason = "PermissionError", "[Errno 13] Permission denied"
	case errors.Is(err, syscall.EILSEQ):
		kind = "UnicodeDecodeError"
	default:
		kind = "OSError"
	}
	message := err.Error()
	var invalid decodeError
	if errors.As(err, &invalid) {
		message = invalid.Error()
	}
	if reason != "" {
		var pe *stdfs.PathError
		var le *os.LinkError
		switch {
		case errors.As(err, &le):
			message = fmt.Sprintf("%s: '%s' -> '%s'", reason, le.Old, le.New)
		case errors.As(err, &pe):
			message = fmt.Sprintf("%s: '%s'", reason, pe.Path)
		}
	}
	return monty.Exception{Type: kind, Arg: &message}
}
