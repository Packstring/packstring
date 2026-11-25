//go:build windows && (amd64 || arm64)

package main

import (
	"testing"
	"unsafe"
)

// SHFILEOPSTRUCTW is 56 bytes on 64-bit Windows; a different size would mean
// SHFileOperationW reads the fields from the wrong offsets.
func TestShFileOpLayout(t *testing.T) {
	var op shFileOp
	if got := unsafe.Sizeof(op); got != 56 {
		t.Fatalf("shFileOp is %d bytes, want 56", got)
	}
	if got := unsafe.Offsetof(op.flags); got != 32 {
		t.Fatalf("flags at %d, want 32", got)
	}
}
