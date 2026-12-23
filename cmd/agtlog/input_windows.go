package main

import "io"

// Windows reports keys and the pointer as events, not as escape sequences.
func terminalInput(input io.Reader) io.Reader { return input }
