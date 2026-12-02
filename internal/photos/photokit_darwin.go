//go:build darwin

package photos

/*
#cgo darwin LDFLAGS: -framework Foundation -framework Photos -framework CoreLocation
#include <stdlib.h>

char *photoscrawl_photokit_snapshot(const char *libraryPath, char **errorOut);
char *photoscrawl_photokit_absent(const char *identifiersJSON, char **errorOut);
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"unsafe"
)

type PhotoKitProvider struct{}

const absenceCheckBatch = 500

func (PhotoKitProvider) Snapshot(ctx context.Context, libraryPath string) (LibrarySnapshot, error) {
	select {
	case <-ctx.Done():
		return LibrarySnapshot{}, ctx.Err()
	default:
	}

	cPath := C.CString(libraryPath)
	defer C.free(unsafe.Pointer(cPath))

	var cErr *C.char
	cJSON := C.photoscrawl_photokit_snapshot(cPath, &cErr)
	if cErr != nil {
		defer C.free(unsafe.Pointer(cErr))
		return LibrarySnapshot{}, errors.New(C.GoString(cErr))
	}
	if cJSON == nil {
		return LibrarySnapshot{}, errors.New("PhotoKit returned no snapshot")
	}
	defer C.free(unsafe.Pointer(cJSON))

	var snapshot LibrarySnapshot
	if err := json.Unmarshal([]byte(C.GoString(cJSON)), &snapshot); err != nil {
		return LibrarySnapshot{}, err
	}
	return snapshot, nil
}

// ConfirmAbsent returns the identifiers PhotoKit no longer finds in the
// library. It needs full Photos access: limited access cannot prove absence.
func (PhotoKitProvider) ConfirmAbsent(ctx context.Context, localIdentifiers []string) ([]string, error) {
	var absent []string
	for start := 0; start < len(localIdentifiers); start += absenceCheckBatch {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := photoKitAbsent(localIdentifiers[start:min(start+absenceCheckBatch, len(localIdentifiers))])
		if err != nil {
			return nil, err
		}
		absent = append(absent, batch...)
	}
	return absent, nil
}

func photoKitAbsent(localIdentifiers []string) ([]string, error) {
	input, err := json.Marshal(localIdentifiers)
	if err != nil {
		return nil, err
	}
	cInput := C.CString(string(input))
	defer C.free(unsafe.Pointer(cInput))

	var cErr *C.char
	cJSON := C.photoscrawl_photokit_absent(cInput, &cErr)
	if cErr != nil {
		defer C.free(unsafe.Pointer(cErr))
		return nil, errors.New(C.GoString(cErr))
	}
	if cJSON == nil {
		return nil, errors.New("PhotoKit returned no absence result")
	}
	defer C.free(unsafe.Pointer(cJSON))

	var absent []string
	if err := json.Unmarshal([]byte(C.GoString(cJSON)), &absent); err != nil {
		return nil, err
	}
	return absent, nil
}
