//go:build linux

package archive

import (
	"errors"
	"os"
	"syscall"
)

func protectPrivateFile(file *os.File) error    { return file.Chmod(0600) }
func localResourceGuard() (func() error, error) { return func() error { return nil }, nil }

func protectPrivateDirectory(file *os.File) error { return file.Chmod(0700) }

func verifyManifestAncestorPermissions(*os.File) error { return nil }

func verifyPrivateFile(file *os.File) error {
	if err := verifyLocalFile(file); err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || owner.Uid != uint32(os.Geteuid()) {
		return errors.New("private file must belong to the invoking user")
	}
	if info.Mode().Perm()&0077 != 0 {
		return errors.New("selection or reservation file must be owner-private")
	}
	return nil
}

func verifyLocalFile(file *os.File) error {
	var info syscall.Statfs_t
	if err := syscall.Fstatfs(int(file.Fd()), &info); err != nil {
		return err
	}
	return supportedLocalFilesystem(uint32(info.Type))
}
func verifyLocalPath(path string) error {
	var info syscall.Statfs_t
	if err := syscall.Statfs(path, &info); err != nil {
		return err
	}
	return supportedLocalFilesystem(uint32(info.Type))
}
func supportedLocalFilesystem(kind uint32) error {
	// ext, XFS, Btrfs, tmpfs and ramfs are the supported Linux proof stores.
	switch kind {
	case 0xef53, 0x58465342, 0x9123683e, 0x01021994, 0x858458f6:
		return nil
	}
	return errors.New("planning requires a supported local filesystem")
}
