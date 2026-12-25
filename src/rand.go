package main

import (
	"crypto/rand"
	"io"
)

// randRead is a tiny indirection so helpers can be exercised without binding to
// crypto/rand directly.
func randRead(b []byte) (int, error) { return io.ReadFull(rand.Reader, b) }
