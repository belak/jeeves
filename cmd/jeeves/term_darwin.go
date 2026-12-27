package main

import "golang.org/x/sys/unix"

// readTermios reads a terminal's settings, which fails for anything else.
const readTermios = unix.TIOCGETA
