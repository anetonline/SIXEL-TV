//go:build !windows

package main

import (
	"io"
	"log"
	"os"
)

// openBBSTransport returns the reader/writer sixeldoor should use for BBS
// I/O on Linux/Unix: always stdio.
//
// This used to branch on door32.sys's commType/socketFD fields and try to
// open a "Socket I/O Method" fd directly, on the theory that Synchronet
// could hand the door a real, unredirected socket fd that way (mirroring
// RMDoor's own Unix comm.pas). That branch broke a real, previously-working
// Mystic-on-Linux SSH connection TWICE — first by trusting any socketFD > 2
// outright, then again (same live BBS, same symptom) even after adding a
// getsockopt(SO_TYPE) validity check, meaning whatever Mystic actually puts
// in that field on Linux isn't something we've correctly identified, and
// isn't worth a third guess against a production BBS. Reverted to the
// unconditionally-stdio behavior that was proven to work before either
// attempt: Synchronet, Mystic, and ANetBBS's own door_native launcher (see
// its dropfile.py — door_native games always get commType=2, socketFD=-1,
// its own documented "Mystic Linux STDIO convention") all dup2 the live
// connection onto the child's stdin/stdout before exec'ing the door, so
// stdio IS the socket — same as how RDQ3 handles its Linux build. If a
// sysop's Synchronet install is configured for a real, non-redirecting
// Socket I/O Method on Linux, this build does not support that — use
// Standard I/O / "Intercept I/O: Yes" instead (see README).
func openBBSTransport(u *userInfo) (io.Reader, io.Writer) {
	log.Printf("unix transport: using stdio (comm_type=%d socket=%d)",
		u.commType, u.socketFD)
	return os.Stdin, os.Stdout
}
