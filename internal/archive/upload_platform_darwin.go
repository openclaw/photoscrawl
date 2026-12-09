//go:build darwin && cgo

package archive

/*
#include <errno.h>
#include <sys/acl.h>
#include <sys/resource.h>
#include <sys/mount.h>
#include <sys/stat.h>
#include <unistd.h>
#include <string.h>
#include <stdlib.h>
static int photoscrawl_local_fs(struct statfs *info) {
    if (!(info->f_flags & MNT_LOCAL) || (info->f_flags & MNT_IGNORE_OWNERSHIP) ||
        (strcmp(info->f_fstypename, "apfs") && strcmp(info->f_fstypename, "hfs"))) {
        errno = EPERM; return -1;
    }
    return 0;
}
static int photoscrawl_local_path(const char *path) {
    struct statfs info;
    if (statfs(path, &info) < 0) return -1;
    return photoscrawl_local_fs(&info);
}
static int photoscrawl_local_fd(int fd) {
    struct statfs info;
    if (fstatfs(fd, &info) < 0) return -1;
    return photoscrawl_local_fs(&info);
}
static int photoscrawl_private_volume(int fd) {
    struct stat owner;
    if (fstat(fd, &owner) < 0) return -1;
    if (owner.st_uid != geteuid()) { errno = EPERM; return -1; }
    return photoscrawl_local_fd(fd);
}
static int photoscrawl_has_acl(int fd) {
    acl_t acl = acl_get_fd_np(fd, ACL_TYPE_EXTENDED);
    if (acl == NULL) return errno == ENOENT ? 0 : -1;
    acl_entry_t entry;
    int result = acl_get_entry(acl, ACL_FIRST_ENTRY, &entry);
    int saved = errno;
    acl_free(acl);
    if (result == 0) return 1;
    if (saved == EINVAL) return 0;
    errno = saved;
    return -1;
}
static int photoscrawl_clear_acl(int fd) {
    acl_t acl = acl_init(0);
    if (acl == NULL) return -1;
    int result = acl_set_fd_np(fd, acl, ACL_TYPE_EXTENDED);
    int saved = errno;
    acl_free(acl);
    errno = saved;
    return result;
}
static int photoscrawl_unsafe_ancestor_acl(int fd) {
    acl_t acl = acl_get_fd_np(fd, ACL_TYPE_EXTENDED);
    if (acl == NULL) return errno == ENOENT ? 0 : -1;
    acl_entry_t entry;
    int selector = ACL_FIRST_ENTRY;
    while (acl_get_entry(acl, selector, &entry) == 0) {
        selector = ACL_NEXT_ENTRY;
        acl_tag_t tag;
        acl_permset_t perms;
        if (acl_get_tag_type(entry, &tag) < 0 || acl_get_permset(entry, &perms) < 0) {
            int saved = errno; acl_free(acl); errno = saved; return -1;
        }
        if (tag == ACL_EXTENDED_ALLOW &&
            (acl_get_perm_np(perms, ACL_DELETE) || acl_get_perm_np(perms, ACL_DELETE_CHILD) ||
             acl_get_perm_np(perms, ACL_WRITE_DATA) || acl_get_perm_np(perms, ACL_APPEND_DATA) ||
             acl_get_perm_np(perms, ACL_WRITE_SECURITY) || acl_get_perm_np(perms, ACL_CHANGE_OWNER))) {
            acl_free(acl); return 1;
        }
    }
    int saved = errno; acl_free(acl);
    if (saved == EINVAL) return 0;
    errno = saved; return -1;
}
*/
import "C"

import (
	"fmt"
	"os"
	"runtime"
	"unsafe"
)

func protectPrivateFile(file *os.File) error      { return protectPrivateMode(file, 0600) }
func protectPrivateDirectory(file *os.File) error { return protectPrivateMode(file, 0700) }
func protectPrivateMode(file *os.File, mode os.FileMode) error {
	if result, err := C.photoscrawl_private_volume(C.int(file.Fd())); result != 0 {
		return fmt.Errorf("private manifests require a volume that enforces ownership: %w", err)
	}
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if result, err := C.photoscrawl_clear_acl(C.int(file.Fd())); result != 0 {
		return fmt.Errorf("remove inherited manifest ACL: %w", err)
	}
	return nil
}

func localResourceGuard() (func() error, error) {
	runtime.LockOSThread()
	old, err := C.getiopolicy_np(C.IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES, C.IOPOL_SCOPE_THREAD)
	if old < 0 {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("inspect local-only file policy: %w", err)
	}
	if result, err := C.setiopolicy_np(C.IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES, C.IOPOL_SCOPE_THREAD, C.IOPOL_MATERIALIZE_DATALESS_FILES_OFF); result != 0 {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("disable cloud file materialization: %w", err)
	}
	return func() error {
		result, err := C.setiopolicy_np(C.IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES, C.IOPOL_SCOPE_THREAD, old)
		runtime.UnlockOSThread()
		if result != 0 {
			return fmt.Errorf("restore file materialization policy: %w", err)
		}
		return nil
	}, nil
}

func verifyPrivateFile(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("selection or reservation file must be owner-private")
	}
	if result, err := C.photoscrawl_private_volume(C.int(file.Fd())); result != 0 {
		return fmt.Errorf("private files require a volume that enforces ownership: %w", err)
	}
	if result, err := C.photoscrawl_has_acl(C.int(file.Fd())); result < 0 {
		return fmt.Errorf("inspect private file ACL: %w", err)
	} else if result != 0 {
		return fmt.Errorf("private file must not have an extended ACL")
	}
	return nil
}

func verifyLocalFile(file *os.File) error {
	if result, err := C.photoscrawl_local_fd(C.int(file.Fd())); result != 0 {
		return fmt.Errorf("planning requires local storage with ownership enabled: %w", err)
	}
	return nil
}

func verifyLocalPath(path string) error {
	value := C.CString(path)
	defer C.free(unsafe.Pointer(value))
	if result, err := C.photoscrawl_local_path(value); result != 0 {
		return fmt.Errorf("planning requires ownership-enforcing APFS or HFS storage: %w", err)
	}
	return nil
}

func verifyManifestAncestorPermissions(file *os.File) error {
	if result, err := C.photoscrawl_unsafe_ancestor_acl(C.int(file.Fd())); result < 0 {
		return fmt.Errorf("inspect manifest ancestor ACL: %w", err)
	} else if result != 0 {
		return fmt.Errorf("manifest ancestor ACL permits directory mutation")
	}
	return nil
}
