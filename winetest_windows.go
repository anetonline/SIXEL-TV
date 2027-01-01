//go:build windows && winetest

package main

import (
	"log"
	"os"
	"strconv"

	"golang.org/x/sys/windows"
)

// Wine can't use a socket inherited from another program, so this test build
// (go build -tags winetest) waits for the caller by itself. Never ship it.
func init() {
	testSocket = func(u *userInfo) {
		port, _ := strconv.Atoi(os.Getenv("WINETEST_PORT"))
		ensureWinsock()
		l, err := windows.Socket(windows.AF_INET, windows.SOCK_STREAM, 0)
		if err == nil {
			err = windows.Bind(l, &windows.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
		}
		if err == nil {
			err = windows.Listen(l, 1)
		}
		if err != nil {
			log.Fatal(err)
		}
		println("ready")
		s, _, _ := windows.NewLazySystemDLL("ws2_32.dll").NewProc("accept").Call(uintptr(l), 0, 0)
		u.commType, u.socketFD = 2, int(s)
	}
}
