// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build hurd

package unix

// Hand-maintained mirrors of the cross toolchain's struct layouts for
// the Hurd port (no generated ztypes exist for hurd in this tree).
// Winsize is from <bits/ioctls.h>; Termios is from <bits/termios.h>,
// which uses NCCS=20.
type Winsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

type Termios struct {
	Iflag  uint32
	Oflag  uint32
	Cflag  uint32
	Lflag  uint32
	Line   uint8
	Cc     [20]uint8
	Ispeed uint32
	Ospeed uint32
}
