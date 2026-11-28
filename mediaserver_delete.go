package mediaserver

import (
	"errors"
	"io/fs"

	"github.com/benpate/derp"
)

// Delete completely removes a file from the MediaServer along with any cached files.
// A file whose original is already gone is not an error, so Delete is safe to repeat.
func (ms MediaServer) Delete(filename string) error {

	const location = "mediaserver.Delete"

	// Remove the original upload
	if err := ms.original.Remove(filename); err != nil {

		// An original that is already gone still leaves cached copies to remove
		if !errors.Is(err, fs.ErrNotExist) {
			return derp.Wrap(err, location, "Unable to remove media file in 'original' filesystem", filename)
		}
	}

	// Remove every processed version from the cache
	if err := ms.processed.RemoveAll(filename); err != nil {
		return derp.Wrap(err, location, "Unable to remove media files in 'cache' filesystem", filename)
	}

	// Purge the local working copies too. Serve checks the working directory FIRST,
	// so leaving them behind keeps a deleted file servable -- and because Open resets
	// the TTL on every request, a file that is still being requested never expires.
	ms.working.RemoveByOriginal(filename)

	// Gone, but not forgotten.
	return nil
}
