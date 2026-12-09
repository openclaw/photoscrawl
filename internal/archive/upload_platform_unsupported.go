//go:build !darwin && !linux

package archive

import (
	"errors"
	"os"
)

func protectPrivateFile(*os.File) error {
	return errors.New("private manifests are unsupported on this platform")
}
func protectPrivateDirectory(*os.File) error {
	return errors.New("private manifests are unsupported on this platform")
}
func verifyPrivateFile(*os.File) error {
	return errors.New("private manifests are unsupported on this platform")
}
func verifyLocalFile(*os.File) error {
	return errors.New("local file inspection is unsupported on this platform")
}
func localResourceGuard() (func() error, error) {
	return nil, errors.New("local file inspection is unsupported on this platform")
}

func verifyLocalPath(string) error {
	return errors.New("local path inspection is unsupported in this build")
}
