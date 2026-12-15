package mediaserver

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
)

// TestNewWorkingDirectory_DefaultFolder confirms that an empty folder defaults to the OS temp
// directory.
func TestNewWorkingDirectory_DefaultFolder(t *testing.T) {
	// An empty folder argument defaults to the OS temp directory.
	wd := NewWorkingDirectory("", time.Minute, 10)
	t.Cleanup(wd.Close)

	require.Equal(t, os.TempDir(), wd.folder)
}

// TestNewWorkingDirectory_CustomFolder confirms that NewWorkingDirectory uses the folder it is given.
func TestNewWorkingDirectory_CustomFolder(t *testing.T) {
	dir := t.TempDir()
	wd := NewWorkingDirectory(dir, time.Minute, 10)
	t.Cleanup(wd.Close)

	require.Equal(t, dir, wd.folder)
}

// TestWorkingDirectory_Filename confirms that filename joins a name onto the working folder.
func TestWorkingDirectory_Filename(t *testing.T) {
	wd := NewWorkingDirectory("/base/dir", time.Minute, 10)
	t.Cleanup(wd.Close)

	filename, err := wd.filename("file.txt")
	require.NoError(t, err)
	require.Equal(t, filepath.Join("/base/dir", "file.txt"), filename)
}

// TestWorkingDirectory_FilenameEscape confirms that filename rejects an empty name and any name that
// would resolve outside the working folder.
func TestWorkingDirectory_FilenameEscape(t *testing.T) {
	wd := NewWorkingDirectory("/base/dir", time.Minute, 10)
	t.Cleanup(wd.Close)

	for _, name := range []string{"../escaped.txt", "../../escaped.txt", "/etc/passwd", ""} {
		filename, err := wd.filename(name)
		require.Error(t, err, "name %q must be rejected", name)
		require.Empty(t, filename)
	}
}

// TestWorkingDirectory_WriteEscape verifies that the containment check is actually
// enforced on the public entry points, not just in the private helper.
func TestWorkingDirectory_WriteEscape(t *testing.T) {

	base := t.TempDir()
	inner := filepath.Join(base, "work")
	require.NoError(t, os.Mkdir(inner, 0700))

	wd := NewWorkingDirectory(inner, time.Minute, 10)
	t.Cleanup(wd.Close)

	escape := filepath.Join("..", "escaped.txt")

	require.Error(t, wd.Write(escape, strings.NewReader("PWNED")))
	require.False(t, wd.Exists(escape))

	_, err := wd.Open(escape)
	require.Error(t, err)

	// Nothing may have been written outside the working folder
	_, err = os.Stat(filepath.Join(base, "escaped.txt"))
	require.True(t, os.IsNotExist(err), "must not write outside the working directory")
}

// TestWorkingDirectory_WriteExistsOpen confirms that a written file then exists and opens with the
// same contents.
func TestWorkingDirectory_WriteExistsOpen(t *testing.T) {
	wd := NewWorkingDirectory(t.TempDir(), time.Minute, 10)
	t.Cleanup(wd.Close)

	require.False(t, wd.Exists("a.txt"))

	require.NoError(t, wd.Write("a.txt", strings.NewReader("AAA")))
	require.True(t, wd.Exists("a.txt"))

	file, err := wd.Open("a.txt")
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })

	contents, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, "AAA", string(contents))
}

// TestWorkingDirectory_OpenMissing confirms that Open fails for a file that was never written.
func TestWorkingDirectory_OpenMissing(t *testing.T) {
	wd := NewWorkingDirectory(t.TempDir(), time.Minute, 10)
	t.Cleanup(wd.Close)

	_, err := wd.Open("missing.txt")
	require.Error(t, err)
}

// TestWorkingDirectory_WriteError confirms that Write fails when the working folder does not exist.
func TestWorkingDirectory_WriteError(t *testing.T) {
	// Writing into a folder that does not exist fails at os.Create.
	wd := NewWorkingDirectory(filepath.Join(t.TempDir(), "does", "not", "exist"), time.Minute, 10)
	t.Cleanup(wd.Close)

	err := wd.Write("a.txt", strings.NewReader("AAA"))
	require.Error(t, err)
}

// TestWorkingDirectory_WriteCopyError confirms that Write fails when its reader returns an error.
func TestWorkingDirectory_WriteCopyError(t *testing.T) {
	// The file is created, but copying from a failing reader errors out.
	wd := NewWorkingDirectory(t.TempDir(), time.Minute, 10)
	t.Cleanup(wd.Close)

	require.Error(t, wd.Write("a.txt", errorReader{}))
}

// TestWorkingDirectory_WriteIsHiddenUntilComplete confirms that a file being written cannot be
// seen until the whole file is in place.
func TestWorkingDirectory_WriteIsHiddenUntilComplete(t *testing.T) {
	wd := NewWorkingDirectory(t.TempDir(), time.Minute, 10)
	t.Cleanup(wd.Close)

	// Look for the file while Write is still copying into it
	seenDuringWrite := false
	reader := probeReader{
		Reader: strings.NewReader("the whole file"),
		probe:  func() { seenDuringWrite = seenDuringWrite || wd.Exists("a.txt") },
	}

	require.NoError(t, wd.Write("a.txt", &reader))
	require.False(t, seenDuringWrite, "a half-written file must not be visible")

	// Once Write returns, the whole file is there
	file, err := wd.Open("a.txt")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, file.Close()) })

	contents, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, "the whole file", string(contents))
}

// TestWorkingDirectory_WriteFailureLeavesNothing confirms that a failed Write leaves no file,
// finished or partial, in the working folder.
func TestWorkingDirectory_WriteFailureLeavesNothing(t *testing.T) {
	folder := t.TempDir()
	wd := NewWorkingDirectory(folder, time.Minute, 10)
	t.Cleanup(wd.Close)

	require.Error(t, wd.Write("a.txt", errorReader{}))
	require.False(t, wd.Exists("a.txt"))

	entries, err := os.ReadDir(folder)
	require.NoError(t, err)
	require.Empty(t, entries, "a failed write must not leave a temporary file behind")
}

// TestWorkingDirectory_WriteRenameError confirms that Write fails, and removes its temporary file,
// when the finished file cannot be moved into place.
func TestWorkingDirectory_WriteRenameError(t *testing.T) {
	folder := t.TempDir()
	wd := NewWorkingDirectory(folder, time.Minute, 10)
	t.Cleanup(wd.Close)

	// A folder that already holds the target name blocks the rename
	require.NoError(t, os.Mkdir(filepath.Join(folder, "a.txt"), 0700))
	require.Error(t, wd.Write("a.txt", strings.NewReader("AAA")))

	entries, err := os.ReadDir(folder)
	require.NoError(t, err)
	require.Len(t, entries, 1, "only the blocking folder may remain")
	require.Equal(t, "a.txt", entries[0].Name())
}

// TestWorkingDirectory_Build confirms that build runs its function, returns its error, and
// reports the build through isBuilding only while it runs.
func TestWorkingDirectory_Build(t *testing.T) {
	wd := NewWorkingDirectory(t.TempDir(), time.Minute, 10)
	t.Cleanup(wd.Close)

	require.False(t, wd.isBuilding("a.txt"))

	// A build is visible while it runs, and only under its own name
	seenDuringBuild := false
	seenOtherName := false

	require.NoError(t, wd.build("a.txt", func() error {
		seenDuringBuild = wd.isBuilding("a.txt")
		seenOtherName = wd.isBuilding("b.txt")
		return nil
	}))

	require.True(t, seenDuringBuild)
	require.False(t, seenOtherName)
	require.False(t, wd.isBuilding("a.txt"), "a finished build is no longer reported")

	// A failed build returns its error, and is not reported afterwards either
	err := wd.build("a.txt", func() error {
		return derp.Internal("mediaserver.TestWorkingDirectory_Build", "Simulated build failure")
	})

	require.Error(t, err)
	require.False(t, wd.isBuilding("a.txt"))
}

// probeReader wraps an io.Reader and calls probe before every Read.
type probeReader struct {
	io.Reader
	probe func() // runs before each Read, while the reader's consumer is mid-copy
}

// Read calls the probe, then reads from the wrapped reader.
func (reader *probeReader) Read(buffer []byte) (int, error) {
	reader.probe()
	return reader.Reader.Read(buffer)
}

// TestWorkingDirectory_WriteReplaceTriggersListener confirms that writing the same name twice
// leaves the file on disk after the cache replaces the entry.
func TestWorkingDirectory_WriteReplaceTriggersListener(t *testing.T) {
	// Writing the same name twice replaces the cache entry, which exercises the
	// deletion listener's "Replaced" branch (it must not delete the file).
	wd := NewWorkingDirectory(t.TempDir(), time.Minute, 10)
	t.Cleanup(wd.Close)

	require.NoError(t, wd.Write("a.txt", strings.NewReader("AAA")))
	require.NoError(t, wd.Write("a.txt", strings.NewReader("BBB")))

	// Give the listener a moment to run, then confirm the file still exists.
	time.Sleep(50 * time.Millisecond)
	require.True(t, wd.Exists("a.txt"))
}

// TestWorkingDirectory_Remove confirms that Remove deletes the file from disk.
func TestWorkingDirectory_Remove(t *testing.T) {
	wd := NewWorkingDirectory(t.TempDir(), time.Minute, 10)
	t.Cleanup(wd.Close)

	require.NoError(t, wd.Write("a.txt", strings.NewReader("AAA")))
	require.True(t, wd.Exists("a.txt"))

	wd.Remove("a.txt")

	require.Eventually(t, func() bool {
		return !wd.Exists("a.txt")
	}, time.Second, 10*time.Millisecond, "Remove should delete the file from disk")
}

// TestWorkingDirectory_RemoveAllAndClose confirms RemoveAll and Close run
// without panicking.
func TestWorkingDirectory_RemoveAllAndClose(t *testing.T) {
	wd := NewWorkingDirectory(t.TempDir(), time.Minute, 10)
	t.Cleanup(wd.Close)

	require.NoError(t, wd.Write("a.txt", strings.NewReader("AAA")))
	require.NoError(t, wd.Write("b.txt", strings.NewReader("BBB")))

	require.NotPanics(t, wd.RemoveAll)
}

// TestWorkingDirectory_CloseRemovesFiles confirms that Close deletes every working file from disk.
func TestWorkingDirectory_CloseRemovesFiles(t *testing.T) {

	dir := t.TempDir()
	wd := NewWorkingDirectory(dir, time.Minute, 10)

	require.NoError(t, wd.Write("a.txt", strings.NewReader("AAA")))
	require.NoError(t, wd.Write("b.txt", strings.NewReader("BBB")))

	// The cache notifies its deletion listener asynchronously, so a Clear that only
	// queued those notifications would be undone by the Close that follows it
	wd.Close()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries, "Close must leave no files behind")
}

// TestWorkingDirectory_RemoveIsSynchronous verifies that the file is gone from disk
// as soon as Remove returns, rather than whenever the cache drains its write buffer.
func TestWorkingDirectory_RemoveIsSynchronous(t *testing.T) {

	wd := NewWorkingDirectory(t.TempDir(), time.Minute, 10)
	t.Cleanup(wd.Close)

	require.NoError(t, wd.Write("a.txt", strings.NewReader("AAA")))
	require.True(t, wd.Exists("a.txt"))

	wd.Remove("a.txt")
	require.False(t, wd.Exists("a.txt"))
}

// TestIsWorkingFileFor verifies that a working file is matched to the original it
// was generated from, and never to a different original that merely shares a prefix.
func TestIsWorkingFileFor(t *testing.T) {

	require.True(t, isWorkingFileFor("abc", "abc"))
	require.True(t, isWorkingFileFor("abc.webp", "abc"))
	require.True(t, isWorkingFileFor("abc_w300_h300.webp", "abc"))
	require.True(t, isWorkingFileFor("file.txt.txt", "file.txt"))

	require.False(t, isWorkingFileFor("abcdef.webp", "abc"))
	require.False(t, isWorkingFileFor("abcdef_w300.webp", "abc"))
	require.False(t, isWorkingFileFor("xyz.webp", "abc"))
	require.False(t, isWorkingFileFor("file.txt2.txt", "file.txt"))
}
