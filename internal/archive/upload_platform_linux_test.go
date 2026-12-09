//go:build linux

package archive

import "testing"

func TestUploadRejectsOpaqueBackingFilesystems(t *testing.T) {
	for _, kind := range []uint32{0x794c7630, 0x65735546, 0x6969, 0xff534d42} {
		if err := supportedLocalFilesystem(kind); err == nil {
			t.Fatalf("accepted opaque/network filesystem %x", kind)
		}
	}
	for _, kind := range []uint32{0xef53, 0x58465342, 0x9123683e, 0x01021994, 0x858458f6} {
		if err := supportedLocalFilesystem(kind); err != nil {
			t.Fatal(err)
		}
	}
}
