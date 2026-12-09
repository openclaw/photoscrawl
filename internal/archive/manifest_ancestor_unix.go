//go:build darwin || linux

package archive

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// A held directory prevents symlink replacement; trusted ancestors also prevent
// another account from moving that directory into a synced location.
func verifyManifestAncestors(path string) error {
	for {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		info, err := file.Stat()
		if err == nil {
			err = verifyManifestAncestorPermissions(file)
		}
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || (owner.Uid != 0 && owner.Uid != uint32(os.Geteuid())) || (info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0) {
			return fmt.Errorf("manifest ancestors must not be controlled by another account")
		}
		parent := filepath.Dir(path)
		if parent == path {
			return nil
		}
		path = parent
	}
}
