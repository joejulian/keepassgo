//go:build linux || android

package platform

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// duplicateDocumentFD leaves the supplied descriptor owned by its caller.
// Only a regular file or a pollable local byte stream can become a document.
func duplicateDocumentFD(fd int) (*os.File, bool, error) {
	pipe, err := documentFDKind(fd)
	if err != nil {
		return nil, false, err
	}
	dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, false, errors.New("could not open the selected document")
	}
	if pipe {
		// os.NewFile registers a nonblocking pipe with the runtime poller,
		// so closing the Go file wakes a stalled Read without another buffer.
		if err := unix.SetNonblock(dup, true); err != nil {
			_ = unix.Close(dup)
			return nil, false, errors.New("could not configure the document stream")
		}
	}
	file := os.NewFile(uintptr(dup), "android document")
	if pipe && file.SetReadDeadline(time.Time{}) != nil {
		_ = file.Close()
		return nil, false, errors.New("document stream cannot be cancelled")
	}
	return file, pipe, nil
}

func documentFDKind(fd int) (pipe bool, err error) {
	var stat unix.Stat_t
	if fd < 0 || unix.Fstat(fd, &stat) != nil {
		return false, errors.New("invalid document descriptor")
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		return false, nil
	case unix.S_IFIFO:
		return true, nil
	case unix.S_IFSOCK:
		// Permit a local stream socketpair but never an INET socket or a
		// message socket whose discarded tail could defeat the byte limit.
		address, err := unix.Getsockname(fd)
		if _, local := address.(*unix.SockaddrUnix); err != nil || !local {
			return false, errors.New("unsupported document socket")
		}
		if socketType, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); err != nil || socketType != unix.SOCK_STREAM {
			return false, errors.New("unsupported document socket")
		}
		return true, nil
	default:
		return false, errors.New("unsupported document descriptor")
	}
}
