//go:build windows

package main

import (
	"io"
	"log"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// Mystic on Windows hands doors a Winsock SOCKET, not a Win32 file HANDLE.
// ReadFile/WriteFile fail on it, so we have to fall through to WSARecv /
// WSASend — which require WSAStartup to have run in this process. rdq3
// does the same in door32.c: ensure_winsock() before any socket I/O.
var wsaOnce sync.Once

func ensureWinsock() {
	wsaOnce.Do(func() {
		var d windows.WSAData
		if err := windows.WSAStartup(uint32(0x0202), &d); err != nil {
			log.Printf("WSAStartup failed: %v (Winsock fallback will be unavailable)", err)
			return
		}
		log.Printf("WSAStartup ok: ver=0x%04x", d.Version)
	})
}

// WSAEWOULDBLOCK — Winsock error code 10035, returned by recv on a
// non-blocking socket when no data is currently buffered. Mystic hands
// doors a non-blocking SOCKET, so we have to handle this even though
// our calls look synchronous.
const wsaeWouldBlock = syscall.Errno(10035)

// winSocket wraps a Windows SOCKET/HANDLE from door32.sys for BBS I/O.
//
// Synchronet on Windows hands doors a socket whose handle accepts
// ReadFile/WriteFile (same as RDQ3's preferred path).  Mystic BBS on
// Windows gives a Winsock socket that does NOT support ReadFile; those
// calls fail and we must use Winsock recv()/send() instead.
//
// To work against both BBSes from the same binary we try ReadFile first
// and automatically fall back to recv on failure (same pattern as
// RDQ3's input.c door_read_remote_win32).  Once we know a given socket
// needs recv, we remember and stop attempting ReadFile.
type winSocket struct {
	h       syscall.Handle
	useRecv bool
	useSend bool
}

func (s *winSocket) Read(p []byte) (int, error) {
	if !s.useRecv {
		var done uint32
		err := syscall.ReadFile(s.h, p, &done, nil)
		if err == nil && done > 0 {
			return int(done), nil
		}
		if err != nil {
			log.Printf("winSocket Read: ReadFile failed (%v), switching to Winsock recv()", err)
			s.useRecv = true
		}
		// If ReadFile succeeded with 0 bytes, we also try recv — could be
		// either genuine EOF (recv will also return 0) or a Mystic-style
		// handle that just doesn't populate ReadFile properly on the first
		// request.
	}
	if len(p) == 0 {
		return 0, nil
	}
	// rdq3-style retry loop: Mystic's inherited socket is non-blocking,
	// so the first WSARecv returns WSAEWOULDBLOCK with no data. Spin
	// with a short sleep until data arrives or the socket closes. rdq3
	// uses select() with a 30s timeout for the same effect; this
	// version uses a tight sleep loop because Go doesn't expose select
	// on Winsock handles directly.
	for {
		buf := windows.WSABuf{Len: uint32(len(p)), Buf: &p[0]}
		var received, flags uint32
		err := windows.WSARecv(windows.Handle(s.h), &buf, 1, &received, &flags, nil, nil)
		if err != nil {
			if errno, ok := err.(syscall.Errno); ok && errno == wsaeWouldBlock {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			log.Printf("winSocket Read: WSARecv failed: %v", err)
			return 0, err
		}
		if received == 0 {
			log.Printf("winSocket Read: WSARecv returned 0 bytes (EOF - peer closed)")
			return 0, io.EOF
		}
		return int(received), nil
	}
}

func (s *winSocket) Write(p []byte) (int, error) {
	total := 0
	if !s.useSend {
		for total < len(p) {
			var done uint32
			err := syscall.WriteFile(s.h, p[total:], &done, nil)
			if err != nil {
				log.Printf("winSocket Write: WriteFile failed (%v), switching to Winsock send()", err)
				s.useSend = true
				break
			}
			if done == 0 {
				break
			}
			total += int(done)
		}
		if s.useSend {
			// fall through to send() path with whatever hasn't been written
		} else if total == len(p) {
			return total, nil
		}
	}
	for total < len(p) {
		chunk := p[total:]
		buf := windows.WSABuf{Len: uint32(len(chunk)), Buf: &chunk[0]}
		var sent uint32
		err := windows.WSASend(windows.Handle(s.h), &buf, 1, &sent, 0, nil, nil)
		if err != nil {
			if errno, ok := err.(syscall.Errno); ok && errno == wsaeWouldBlock {
				// Send buffer full on non-blocking socket — back off and retry.
				time.Sleep(20 * time.Millisecond)
				continue
			}
			log.Printf("winSocket Write: WSASend failed: %v (sent %d/%d so far)", err, total, len(p))
			return total, err
		}
		if sent == 0 {
			break
		}
		total += int(sent)
	}
	return total, nil
}

// openBBSTransport returns the reader/writer the door should use for its
// BBS connection. On Windows with a door32.sys socket we go direct to
// that socket (RDQ3-style, Synchronet + Mystic compatible); otherwise we
// fall back to stdio.
func openBBSTransport(u *userInfo) (io.Reader, io.Writer) {
	ensureWinsock()
	log.Printf("windows transport: dropfile fields commType=%d socketFD=%d baud=%d bbsID=%q userRec=%d realName=%q handle=%q sec=%d time=%dm emu=%d node=%d",
		u.commType, u.socketFD, u.baud, u.bbsID, u.userRec,
		u.realName, u.handle, u.secLevel, u.timeLeft, u.emulation, u.nodeNumber)
	if u.commType == 2 && u.socketFD > 0 {
		log.Printf("windows transport: using DOOR32.SYS socket handle %d (Winsock recv/send + WSAEWOULDBLOCK retry armed)", u.socketFD)
		s := &winSocket{h: syscall.Handle(u.socketFD)}
		return s, s
	}
	log.Printf("windows transport: falling back to stdio (comm_type=%d socket=%d) - output will appear locally on the BBS console, NOT to the user",
		u.commType, u.socketFD)
	return os.Stdin, os.Stdout
}
