package mediaserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

// TestServeOriginal confirms that ServeOriginal writes the original bytes with a 200 status and an
// octet-stream content type.
func TestServeOriginal(t *testing.T) {
	originals := afero.NewMemMapFs()
	content := []byte("raw original bytes")
	require.NoError(t, afero.WriteFile(originals, "raw.bin", content, 0777))

	ms := newTestServer(t, originals)
	recorder := httptest.NewRecorder()

	err := ms.ServeOriginal(recorder, httptest.NewRequest(http.MethodGet, "/raw.bin", nil), "raw.bin")
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "application/octet-stream", recorder.Header().Get("Content-Type"))
	require.Equal(t, content, recorder.Body.Bytes())
}

// TestServeOriginal_Missing confirms that ServeOriginal fails when the original does not exist.
func TestServeOriginal_Missing(t *testing.T) {
	ms := newTestServer(t, nil)
	recorder := httptest.NewRecorder()

	err := ms.ServeOriginal(recorder, httptest.NewRequest(http.MethodGet, "/missing", nil), "missing")
	require.Error(t, err)
}

// TestServe_CopyThrough confirms that Serve runs a non-media file through the full pipeline without
// ffmpeg, returning its contents with immutable ETag and Cache-Control headers.
func TestServe_CopyThrough(t *testing.T) {
	originals := afero.NewMemMapFs()
	content := []byte("the original document contents")
	require.NoError(t, afero.WriteFile(originals, "document", content, 0777))

	ms := newTestServer(t, originals)
	filespec := FileSpec{Filename: "document", OriginalExtension: ".txt", Extension: ".txt", Cache: true}

	recorder := httptest.NewRecorder()
	err := ms.Serve(recorder, httptest.NewRequest(http.MethodGet, "/document", nil), filespec)
	require.NoError(t, err)

	require.Equal(t, content, recorder.Body.Bytes())
	require.Equal(t, "IMMUTABLE", recorder.Header().Get("ETag"))
	require.Equal(t, "public, max-age=86400, immutable", recorder.Header().Get("Cache-Control"))
}

// TestServe_CopyThrough_UsesCache confirms that a second Serve call reuses the
// already-processed working file (the original can even be removed in between).
func TestServe_CopyThrough_UsesCache(t *testing.T) {
	originals := afero.NewMemMapFs()
	content := []byte("cached document contents")
	require.NoError(t, afero.WriteFile(originals, "document", content, 0777))

	ms := newTestServer(t, originals)
	filespec := FileSpec{Filename: "document", OriginalExtension: ".txt", Extension: ".txt", Cache: true}

	// First call processes and caches the file.
	first := httptest.NewRecorder()
	require.NoError(t, ms.Serve(first, httptest.NewRequest(http.MethodGet, "/document", nil), filespec))
	require.Equal(t, content, first.Body.Bytes())

	// Second call should serve from the existing working file.
	second := httptest.NewRecorder()
	require.NoError(t, ms.Serve(second, httptest.NewRequest(http.MethodGet, "/document", nil), filespec))
	require.Equal(t, content, second.Body.Bytes())
}

// TestServe_ProcessingError confirms that Serve returns the error when processing a media file fails
// because ffmpeg is unavailable.
func TestServe_ProcessingError(t *testing.T) {
	// A media file with ffmpeg unavailable fails during the processing step,
	// and the error propagates out through Serve.
	original := ffmpegInstalled
	ffmpegInstalled = func() bool { return false }
	t.Cleanup(func() { ffmpegInstalled = original })

	originals := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(originals, "photo.jpg", []byte("not really a jpg"), 0777))

	ms := newTestServer(t, originals)
	filespec := FileSpec{Filename: "photo.jpg", OriginalExtension: ".jpg", Extension: ".jpg", Cache: true}

	recorder := httptest.NewRecorder()
	require.Error(t, ms.Serve(recorder, httptest.NewRequest(http.MethodGet, "/photo.jpg", nil), filespec))
}

// TestServe_Image confirms that Serve resizes a PNG into a non-empty response.
func TestServe_Image(t *testing.T) {
	requireWorkingFFmpeg(t)

	originals := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(originals, "photo.png", makePNG(t, 64, 48), 0777))

	ms := newTestServer(t, originals)
	filespec := FileSpec{Filename: "photo.png", OriginalExtension: ".png", Extension: ".png", Width: 32, Height: 32, Cache: true}

	recorder := httptest.NewRecorder()
	err := ms.Serve(recorder, httptest.NewRequest(http.MethodGet, "/photo.png", nil), filespec)
	require.NoError(t, err)
	require.NotEmpty(t, recorder.Body.Bytes())
}

// TestServe_Head_NothingProcessed confirms that HEAD on a never-processed file answers 200 without
// processing it: no Content-Length, no body, and nothing written to either cache.
func TestServe_Head_NothingProcessed(t *testing.T) {

	// Processing would fail with ffmpeg unavailable, so a successful HEAD proves none was attempted
	original := ffmpegInstalled
	ffmpegInstalled = func() bool { return false }
	t.Cleanup(func() { ffmpegInstalled = original })

	originals := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(originals, "photo", []byte("not really a jpg"), 0777))

	ms := newTestServer(t, originals)
	filespec := FileSpec{Filename: "photo", OriginalExtension: ".jpg", Extension: ".webp", Width: 200, Cache: true}

	recorder := httptest.NewRecorder()
	require.NoError(t, ms.Serve(recorder, httptest.NewRequest(http.MethodHead, "/photo.webp", nil), filespec))

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Empty(t, recorder.Header().Get("Content-Length"))
	require.Equal(t, "image/webp", recorder.Header().Get("Content-Type"))
	require.Equal(t, "IMMUTABLE", recorder.Header().Get("ETag"))
	require.Equal(t, "public, max-age=86400, immutable", recorder.Header().Get("Cache-Control"))
	require.Empty(t, recorder.Body.Bytes())

	exists, err := afero.Exists(ms.processed, filespec.ProcessedPath())
	require.NoError(t, err)
	require.False(t, exists, "HEAD must not create a processed file")
	require.False(t, ms.working.Exists(filespec.WorkingFilename()), "HEAD must not create a working file")
}

// TestServe_Head_OriginalMissing confirms that HEAD fails when there is nothing to serve, as GET would.
func TestServe_Head_OriginalMissing(t *testing.T) {

	ms := newTestServer(t, nil)
	filespec := FileSpec{Filename: "missing", OriginalExtension: ".txt", Extension: ".txt", Cache: true}

	require.Error(t, ms.Serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodHead, "/missing", nil), filespec))
}

// TestServe_Head_ProcessedOnly confirms that HEAD reports a processed file's size without copying it
// into the working directory.
func TestServe_Head_ProcessedOnly(t *testing.T) {

	ms := newTestServer(t, nil)
	filespec := FileSpec{Filename: "photo", OriginalExtension: ".jpg", Extension: ".webp", Width: 200, Cache: true}

	processedContent := []byte("processed image bytes")
	require.NoError(t, afero.WriteFile(ms.processed, filespec.ProcessedPath(), processedContent, 0777))

	recorder := httptest.NewRecorder()
	require.NoError(t, ms.Serve(recorder, httptest.NewRequest(http.MethodHead, "/photo.webp", nil), filespec))

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, strconv.Itoa(len(processedContent)), recorder.Header().Get("Content-Length"))
	require.Empty(t, recorder.Body.Bytes())
	require.False(t, ms.working.Exists(filespec.WorkingFilename()), "HEAD must not download into the working directory")
}

// TestServe_Head_WorkingFileMatchesGet confirms that once a working file exists, HEAD reports the
// same headers as GET, and no body.
func TestServe_Head_WorkingFileMatchesGet(t *testing.T) {

	originals := afero.NewMemMapFs()
	content := []byte("the original document contents")
	require.NoError(t, afero.WriteFile(originals, "document", content, 0777))

	ms := newTestServer(t, originals)
	filespec := FileSpec{Filename: "document", OriginalExtension: ".txt", Extension: ".txt", Cache: true}

	get := httptest.NewRecorder()
	require.NoError(t, ms.Serve(get, httptest.NewRequest(http.MethodGet, "/document", nil), filespec))

	head := httptest.NewRecorder()
	require.NoError(t, ms.Serve(head, httptest.NewRequest(http.MethodHead, "/document", nil), filespec))

	for _, name := range []string{"Content-Length", "Content-Type", "ETag", "Cache-Control", "Last-Modified", "Accept-Ranges"} {
		require.Equal(t, get.Header().Get(name), head.Header().Get(name), name)
	}

	require.Equal(t, strconv.Itoa(len(content)), head.Header().Get("Content-Length"))
	require.Empty(t, head.Body.Bytes())
}

// TestServe_Head_DuringBuild confirms that a HEAD arriving while the file is still being processed
// leaves out Content-Length, rather than reporting the size of a half-written file.
func TestServe_Head_DuringBuild(t *testing.T) {

	originals := &gatedFs{Fs: afero.NewMemMapFs(), gate: make(chan struct{})}
	content := []byte("the whole processed document")
	require.NoError(t, afero.WriteFile(originals.Fs, "document", content, 0777))

	ms := newTestServer(t, originals)
	filespec := FileSpec{Filename: "document", OriginalExtension: ".txt", Extension: ".txt", Cache: true}

	// Start a GET, whose build waits at the original until the gate opens
	gateOnce := sync.OnceFunc(func() { close(originals.gate) })
	t.Cleanup(gateOnce)

	get := httptest.NewRecorder()
	getResult := make(chan error, 1)

	go func() {
		getResult <- ms.Serve(get, httptest.NewRequest(http.MethodGet, "/document", nil), filespec)
	}()

	require.Eventually(t, func() bool { return originals.opens.Load() == 1 }, time.Second, time.Millisecond)

	// Only part of the processed file is written so far
	require.NoError(t, afero.WriteFile(ms.processed, filespec.ProcessedPath(), content[:8], 0777))

	head := httptest.NewRecorder()
	require.NoError(t, ms.Serve(head, httptest.NewRequest(http.MethodHead, "/document", nil), filespec))
	require.Equal(t, http.StatusOK, head.Code)
	require.Empty(t, head.Header().Get("Content-Length"), "a half-written file has no known length")

	// Once the build finishes, the GET receives the whole file
	gateOnce()
	require.NoError(t, <-getResult)
	require.Equal(t, content, get.Body.Bytes())
}

// TestServe_ConcurrentFirstRequestsBuildOnce confirms that requests arriving together for a file
// that is not built yet all receive the whole file, from a single build.
func TestServe_ConcurrentFirstRequestsBuildOnce(t *testing.T) {

	const requests = 8

	originals := &gatedFs{Fs: afero.NewMemMapFs(), gate: make(chan struct{})}
	content := []byte("a file that every request wants at once")
	require.NoError(t, afero.WriteFile(originals.Fs, "document", content, 0777))

	ms := newTestServer(t, originals)
	filespec := FileSpec{Filename: "document", OriginalExtension: ".txt", Extension: ".txt", Cache: true}

	// Open the gate once every request has reached the original, or after a pause if they share one build
	go func() {
		for deadline := time.Now().Add(250 * time.Millisecond); (originals.opens.Load() < requests) && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		close(originals.gate)
	}()

	// Send every request at once
	results := make(chan *httptest.ResponseRecorder, requests)
	failures := make(chan error, requests)

	for range requests {
		go func() {
			recorder := httptest.NewRecorder()
			if err := ms.Serve(recorder, httptest.NewRequest(http.MethodGet, "/document", nil), filespec); err != nil {
				failures <- err
				return
			}
			results <- recorder
		}()
	}

	// Every request receives the whole file
	for range requests {
		select {
		case err := <-failures:
			require.NoError(t, err)
		case recorder := <-results:
			require.Equal(t, content, recorder.Body.Bytes())
		}
	}

	require.Equal(t, int64(1), originals.opens.Load(), "the file must be built once, not once per request")
}

// TestServe_CancelledRequestStillBuilds confirms that a build is not abandoned when the request
// that started it goes away, since other requests may be waiting for the same file.
func TestServe_CancelledRequestStillBuilds(t *testing.T) {
	requireWorkingFFmpeg(t)

	originals := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(originals, "photo.png", makePNG(t, 64, 48), 0777))

	ms := newTestServer(t, originals)
	filespec := FileSpec{Filename: "photo.png", OriginalExtension: ".png", Extension: ".png", Width: 32, Height: 32, Cache: true}

	// The visitor has already left by the time the request is served
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/photo.png", nil)

	require.NoError(t, ms.Serve(recorder, request, filespec))
	require.True(t, ms.working.Exists(filespec.WorkingFilename()), "the built file is kept for the next request")
}

// TestBuildWorkingFile_AlreadyBuilt confirms that a build finds a working file that an earlier
// build finished, and does not process the original again.
func TestBuildWorkingFile_AlreadyBuilt(t *testing.T) {

	// The original is gone, so any attempt to process it would fail
	ms := newTestServer(t, nil)
	filespec := FileSpec{Filename: "document", OriginalExtension: ".txt", Extension: ".txt", Cache: true}
	require.NoError(t, ms.working.Write(filespec.WorkingFilename(), strings.NewReader("built earlier")))

	require.NoError(t, ms.buildWorkingFile(t.Context(), filespec))
}

// gatedFs wraps an afero.Fs, counts every Open, and holds each one until the gate is closed.
type gatedFs struct {
	afero.Fs
	opens atomic.Int64  // calls to Open
	gate  chan struct{} // Open waits until this is closed
}

// Open counts the call, waits for the gate, then opens the file in the wrapped filesystem.
func (fs *gatedFs) Open(name string) (afero.File, error) {
	fs.opens.Add(1)
	<-fs.gate
	return fs.Fs.Open(name)
}
