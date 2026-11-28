package mediaserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

// TestDelete confirms that Delete removes the original file.
func TestDelete(t *testing.T) {
	originals := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(originals, "file.txt", []byte("data"), 0777))
	ms := newTestServer(t, originals)

	require.NoError(t, ms.Delete("file.txt"))

	exists, err := afero.Exists(originals, "file.txt")
	require.NoError(t, err)
	require.False(t, exists)
}

// TestDelete_MissingOriginal confirms that Delete still removes the cached and working copies
// when the original is already gone, and that a repeated Delete succeeds.
func TestDelete_MissingOriginal(t *testing.T) {

	originals := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(originals, "file.txt", []byte("secret"), 0777))
	ms := newTestServer(t, originals)

	filespec := NewFileSpec()
	filespec.Filename = "file.txt"
	filespec.OriginalExtension = ".txt"
	filespec.Extension = ".txt"

	// One request populates the processed cache and the working directory
	recorder := httptest.NewRecorder()
	require.NoError(t, ms.Serve(recorder, httptest.NewRequest(http.MethodGet, "/file.txt", nil), filespec))

	cached, err := afero.Exists(ms.processed, filespec.ProcessedPath())
	require.NoError(t, err)
	require.True(t, cached, "the test needs a cached copy to remove")

	// The original disappears on its own, as after a delete that stopped halfway
	require.NoError(t, originals.Remove("file.txt"))

	// Delete succeeds, and takes the cached and working copies with it
	require.NoError(t, ms.Delete("file.txt"))

	cached, err = afero.Exists(ms.processed, filespec.ProcessedPath())
	require.NoError(t, err)
	require.False(t, cached, "cached copy must not survive Delete")
	require.False(t, ms.working.Exists(filespec.WorkingFilename()), "working copy must not survive Delete")

	// A second Delete finds nothing at all, and still succeeds
	require.NoError(t, ms.Delete("file.txt"))
}

// TestDelete_NeverStored confirms that Delete succeeds for a name that was never stored.
func TestDelete_NeverStored(t *testing.T) {
	ms := newTestServer(t, afero.NewMemMapFs())
	require.NoError(t, ms.Delete("never-stored.txt"))
}

// TestDelete_OriginalError confirms that Delete fails when the original cannot be removed.
func TestDelete_OriginalError(t *testing.T) {
	// Removing from a read-only filesystem fails.
	readOnly := afero.NewReadOnlyFs(afero.NewMemMapFs())
	ms := newTestServer(t, readOnly)

	require.Error(t, ms.Delete("missing.txt"))
}

// TestDelete_ProcessedError confirms that Delete fails when the processed cache cannot be removed.
func TestDelete_ProcessedError(t *testing.T) {
	// The original is removable, but the processed filesystem is read-only, so
	// removing the cached files fails.
	originals := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(originals, "file.txt", []byte("data"), 0777))

	working := NewWorkingDirectory(t.TempDir(), time.Minute, 100)
	t.Cleanup(working.Close)
	ms := New(originals, afero.NewReadOnlyFs(afero.NewMemMapFs()), working)

	require.Error(t, ms.Delete("file.txt"))
}

// TestDelete_PurgesWorkingDirectory confirms that Delete removes the local working copies as well
// as the original, so a later Serve fails instead of returning the deleted content.
func TestDelete_PurgesWorkingDirectory(t *testing.T) {

	originals := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(originals, "file.txt", []byte("secret"), 0777))
	ms := newTestServer(t, originals)

	filespec := NewFileSpec()
	filespec.Filename = "file.txt"
	filespec.OriginalExtension = ".txt"
	filespec.Extension = ".txt"

	// The first request populates the processed cache and the working directory
	first := httptest.NewRecorder()
	require.NoError(t, ms.Serve(first, httptest.NewRequest(http.MethodGet, "/file.txt", nil), filespec))
	require.Equal(t, "secret", first.Body.String())
	require.True(t, ms.working.Exists(filespec.WorkingFilename()))

	// Delete the file
	require.NoError(t, ms.Delete("file.txt"))
	require.False(t, ms.working.Exists(filespec.WorkingFilename()), "working copy must not survive Delete")

	// Serve checks the working directory first, so a leftover copy would keep
	// serving the deleted content; this second request must fail instead
	second := httptest.NewRecorder()
	err := ms.Serve(second, httptest.NewRequest(http.MethodGet, "/file.txt", nil), filespec)
	require.Error(t, err)
	require.NotContains(t, second.Body.String(), "secret")
}

// TestDelete_LeavesOtherWorkingFiles verifies that purging one original does not
// take out a different original whose name merely starts the same way.
func TestDelete_LeavesOtherWorkingFiles(t *testing.T) {

	originals := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(originals, "abc", []byte("one"), 0777))
	require.NoError(t, afero.WriteFile(originals, "abcdef", []byte("two"), 0777))
	ms := newTestServer(t, originals)

	serve := func(name string) FileSpec {
		filespec := NewFileSpec()
		filespec.Filename = name
		filespec.OriginalExtension = ".txt"
		filespec.Extension = ".txt"
		require.NoError(t, ms.Serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/"+name, nil), filespec))
		return filespec
	}

	shortSpec := serve("abc")
	longSpec := serve("abcdef")

	require.NoError(t, ms.Delete("abc"))

	require.False(t, ms.working.Exists(shortSpec.WorkingFilename()))
	require.True(t, ms.working.Exists(longSpec.WorkingFilename()), "unrelated original must survive")
}
