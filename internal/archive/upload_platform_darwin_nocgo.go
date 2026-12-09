//go:build darwin && !cgo

package archive

import (
	"errors"
	"os"
)

func verifyManifestAncestorPermissions(*os.File) error {
	return errors.New("private manifests on macOS require a CGO build")
}

func protectPrivateFile(*os.File) error {
	return errors.New("private manifests on macOS require a CGO build")
}
func localResourceGuard() (func() error, error) {
	return nil, errors.New("local-only file inspection on macOS requires a CGO build")
}

func protectPrivateDirectory(*os.File) error {
	return errors.New("private manifests on macOS require a CGO build")
}

func verifyPrivateFile(*os.File) error {
	return errors.New("private files on macOS require a CGO build")
}

func verifyLocalFile(*os.File) error {
	return errors.New("local-only file inspection on macOS requires a CGO build")
}

func verifyLocalPath(string) error {
	return errors.New("local path inspection is unsupported in this build")
}
