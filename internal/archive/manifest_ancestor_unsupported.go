//go:build !darwin && !linux

package archive

import "errors"

func verifyManifestAncestors(string) error {
	return errors.New("private manifests are unsupported on this platform")
}

func uploadArchiveIdentity(string) (string, error) {
	return "", errors.New("upload plans are unsupported on this platform")
}
