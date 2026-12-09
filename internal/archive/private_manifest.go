package archive

import (
	"crypto/rand"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// No data is written until both the staging directory and its file are private.
// Linking the staged inode publishes it without inheriting destination ACLs or
// replacing an existing manifest.
func createPrivateManifest(destination string) (*os.File, func() error, func(), error) {
	parentPath, err := filepath.EvalSymlinks(filepath.Dir(destination))
	if err != nil {
		return nil, nil, nil, err
	}
	parentPath, err = filepath.Abs(parentPath)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := verifyManifestAncestors(parentPath); err != nil {
		return nil, nil, nil, err
	}
	root, err := os.OpenRoot(parentPath)
	if err != nil {
		return nil, nil, nil, err
	}
	fail := func(err error) (*os.File, func() error, func(), error) { root.Close(); return nil, nil, nil, err }
	parent, err := root.Open(".")
	if err != nil {
		return fail(err)
	}
	err = verifyPrivateFile(parent)
	parentInfo, statErr := parent.Stat()
	parent.Close()
	if err != nil {
		return fail(fmt.Errorf("manifest parent must be owner-private local storage: %w", err))
	}
	if statErr != nil {
		return fail(statErr)
	}
	if err := verifyManifestDestination(destination); err != nil {
		return fail(err)
	}
	current, err := os.Stat(parentPath)
	if err != nil || !os.SameFile(parentInfo, current) {
		return fail(fmt.Errorf("manifest parent changed identity"))
	}
	directory := ".photoscrawl-manifest-" + rand.Text()
	if err := root.Mkdir(directory, 0700); err != nil {
		return fail(err)
	}
	directoryInfo, err := root.Lstat(directory)
	if err != nil {
		root.Remove(directory)
		return fail(err)
	}
	cleanupDir := func() {
		if info, e := root.Lstat(directory); e == nil && os.SameFile(info, directoryInfo) {
			_ = root.Remove(directory)
		}
	}
	dir, err := root.Open(directory)
	if err != nil {
		cleanupDir()
		return fail(err)
	}
	err = protectPrivateDirectory(dir)
	closeErr := dir.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		cleanupDir()
		return fail(err)
	}
	name := filepath.Join(directory, "manifest.json")
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		cleanupDir()
		return fail(err)
	}
	fileInfo, err := file.Stat()
	if err != nil {
		file.Close()
		root.Remove(name)
		cleanupDir()
		return fail(err)
	}
	cleanup := func() {
		file.Close()
		if info, e := root.Lstat(name); e == nil && os.SameFile(info, fileInfo) {
			_ = root.Remove(name)
		}
		cleanupDir()
		root.Close()
	}
	if err := protectPrivateFile(file); err != nil {
		cleanup()
		return nil, nil, nil, err
	}
	publish := func() error {
		if err := root.Link(name, filepath.Base(destination)); err != nil {
			return fmt.Errorf("publish private manifest without replacing existing output: %w", err)
		}
		return nil
	}
	return file, publish, cleanup, nil
}

func verifyManifestDestination(destination string) error {
	parent, err := filepath.EvalSymlinks(filepath.Dir(destination))
	if err != nil {
		return err
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return err
	}
	account, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		return err
	}
	home, err := filepath.EvalSymlinks(account.HomeDir)
	if err != nil {
		return err
	}
	homes := []string{home}
	if configured, err := os.UserHomeDir(); err == nil {
		if resolved, err := filepath.EvalSymlinks(configured); err == nil && resolved != home {
			homes = append(homes, resolved)
		}
	}
	// Desktop and Documents may be transparently managed by iCloud Drive.
	// Custom third-party sync roots cannot be reliably inferred from a path.
	var syncRoots []os.FileInfo
	for _, home := range homes {
		for _, relative := range []string{"Desktop", "Documents", "Library/Mobile Documents", "Library/CloudStorage", "Dropbox", "OneDrive"} {
			root := filepath.Join(home, relative)
			if resolved, err := filepath.EvalSymlinks(root); err == nil {
				root = resolved
			}
			if strings.EqualFold(parent, root) || strings.HasPrefix(strings.ToLower(parent), strings.ToLower(root)+string(filepath.Separator)) {
				return fmt.Errorf("manifest destination must be outside known cloud-sync folders, Desktop and Documents")
			}
			if info, err := os.Stat(root); err == nil {
				syncRoots = append(syncRoots, info)
			} else if !os.IsNotExist(err) {
				return fmt.Errorf("inspect known sync destination: %w", err)
			}
		}
	}
	// APFS firmlinks and bind mounts can alias directories without symlinks.
	for ancestor := parent; ; ancestor = filepath.Dir(ancestor) {
		info, err := os.Stat(ancestor)
		if err != nil {
			return err
		}
		for _, root := range syncRoots {
			if os.SameFile(info, root) {
				return fmt.Errorf("manifest destination aliases a known cloud-sync folder")
			}
		}
		if filepath.Dir(ancestor) == ancestor {
			break
		}
	}
	return nil
}
