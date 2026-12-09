package main

import (
	"runtime"
	"testing"
	"unsafe"
)

// TestNotifyIconDataSize: NOTIFYICONDATAW's full size on 64-bit Windows.
func TestNotifyIconDataSize(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("64-bit only")
	}
	if n := unsafe.Sizeof(notifyIconData{}); n != 976 {
		t.Errorf("NOTIFYICONDATAW is %d bytes, want 976", n)
	}
}
