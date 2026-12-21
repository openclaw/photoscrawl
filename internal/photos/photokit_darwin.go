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
	"slices"
	"unsafe"
)

type PhotoKitProvider struct{}

const absenceCheckBatch = 500

func (PhotoKitProvider) Snapshot(ctx context.Context, libraryPath string) (LibrarySnapshot, error) {
	if err := ctx.Err(); err != nil {
		return LibrarySnapshot{}, err
	}

	cPath := C.CString(libraryPath)
	defer C.free(unsafe.Pointer(cPath))

	var cErr *C.char
	cJSON := C.photoscrawl_photokit_snapshot(cPath, &cErr)
	return decodePhotoKitJSON[LibrarySnapshot](cJSON, cErr, "PhotoKit returned no snapshot")
}

// ConfirmAbsent returns the identifiers PhotoKit no longer finds in the
// library. It needs full Photos access: limited access cannot prove absence.
func (PhotoKitProvider) ConfirmAbsent(ctx context.Context, localIdentifiers []string) ([]string, error) {
	var absent []string
	for identifiers := range slices.Chunk(localIdentifiers, absenceCheckBatch) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := photoKitAbsent(identifiers)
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
	return decodePhotoKitJSON[[]string](cJSON, cErr, "PhotoKit returned no absence result")
}

func decodePhotoKitJSON[T any](data, problem *C.char, missing string) (T, error) {
	var result T
	if problem != nil {
		defer C.free(unsafe.Pointer(problem))
		return result, errors.New(C.GoString(problem))
	}
	if data == nil {
		return result, errors.New(missing)
	}
	defer C.free(unsafe.Pointer(data))
	if err := json.Unmarshal([]byte(C.GoString(data)), &result); err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}
