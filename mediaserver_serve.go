package mediaserver

import (
	"context"
	"io"
	"net/http"
	"strconv"

	"github.com/benpate/derp"
)

// Serve locates the file, processes it if necessary, and returns it to the caller, reading
// from (and adding to) the processed cache and the working directory along the way.
func (ms MediaServer) Serve(responseWriter http.ResponseWriter, request *http.Request, filespec FileSpec) error {

	const location = "mediaserver.Serve"

	workingFilename := filespec.WorkingFilename()

	// RULE: HEAD never downloads or processes a file; without a working copy, it is answered
	// from the caches alone.  A working copy is cheap to describe, so it takes the path below.
	if (request.Method == http.MethodHead) && !ms.working.Exists(workingFilename) {
		return ms.serveHead(responseWriter, filespec)
	}

	// Guarantee that we have a working file to serve
	if err := ms.ensureWorkingFileExists(request.Context(), filespec); err != nil {
		return derp.Wrap(err, location, "Unable to ensure working file exists", filespec)
	}

	// Load the working file
	workingFile, err := ms.working.Open(workingFilename)

	if err != nil {
		return derp.Wrap(err, location, "Unable to open working file", workingFilename)
	}

	defer derp.ReportFunc(workingFile.Close)

	// Populate header values
	setImmutableHeaders(responseWriter.Header())

	// Serve the working file
	workingFileInfo, err := workingFile.Stat()

	if err != nil {
		return derp.Wrap(err, location, "Unable to get stats for working file", workingFilename)
	}

	http.ServeContent(responseWriter, request, filespec.DownloadFilename(), workingFileInfo.ModTime(), workingFile)

	// Content (should be) served.
	return nil
}

// serveHead answers a HEAD request that has no working file, from what the caches already hold.
func (ms MediaServer) serveHead(responseWriter http.ResponseWriter, filespec FileSpec) error {

	const location = "mediaserver.serveHead"

	// Describe the file the way http.ServeContent would, minus Last-Modified, which a GET
	// takes from the working copy's creation time and so cannot be known here
	header := responseWriter.Header()
	setImmutableHeaders(header)
	header.Set("Accept-Ranges", "bytes")

	if contentType := filespec.MimeType(); (contentType != "") && (header.Get("Content-Type") == "") {
		header.Set("Content-Type", contentType)
	}

	// A processed file reports its true size, with no download
	if size := ms.finishedProcessedSize(filespec); size > 0 {
		header.Set("Content-Length", strconv.FormatInt(size, 10))
		responseWriter.WriteHeader(http.StatusOK)
		return nil
	}

	// RULE: With nothing processed yet, the original must still exist, so a HEAD fails where its GET would
	if _, err := ms.original.Stat(filespec.Filename); err != nil {
		return derp.Wrap(err, location, "Unable to locate original file", filespec)
	}

	// Leave out Content-Length, which only processing can determine (RFC 9110 s9.3.2)
	responseWriter.WriteHeader(http.StatusOK)
	return nil
}

// finishedProcessedSize returns the size of the file's processed version, or zero when
// there is none yet or it is still being written.
func (ms MediaServer) finishedProcessedSize(filespec FileSpec) int64 {

	info, err := ms.processed.Stat(filespec.ProcessedPath())

	if err != nil {
		return 0
	}

	// RULE: A file still being built has only part of its length, so it reports none.
	// Checking after the Stat misses only a build that finished in the moment between the two.
	if ms.working.isBuilding(filespec.WorkingFilename()) {
		return 0
	}

	// Measure twice, serve once
	return info.Size()
}

// ensureWorkingFileExists guarantees that a local working copy of the requested
// file is present, building it when it is missing.
func (ms MediaServer) ensureWorkingFileExists(ctx context.Context, filespec FileSpec) error {

	const location = "mediaserver.ensureWorkingFileExists"

	workingFilename := filespec.WorkingFilename()

	// If the working file already exists, then there's nothing more to do.
	if ms.working.Exists(workingFilename) {
		return nil
	}

	// RULE: Only one request builds a file at a time; the rest wait for it and share its result.
	// The build ignores this request's cancellation, because the requests waiting on it may not.
	build := func() error {
		return ms.buildWorkingFile(context.WithoutCancel(ctx), filespec)
	}

	if err := ms.working.build(workingFilename, build); err != nil {
		return derp.Wrap(err, location, "Unable to build working file", filespec)
	}

	// Ready when you are
	return nil
}

// buildWorkingFile writes the working copy of a file, processing the original first
// when the processed cache does not have it yet.
func (ms MediaServer) buildWorkingFile(ctx context.Context, filespec FileSpec) error {

	const location = "mediaserver.buildWorkingFile"

	workingFilename := filespec.WorkingFilename()

	// A build that finished just before this one started has already done the work
	if ms.working.Exists(workingFilename) {
		return nil
	}

	// Guarantee that we have a processed file to work with
	if err := ms.ensureProcessedFileExists(ctx, filespec); err != nil {
		return derp.Wrap(err, location, "Unable to ensure processed file exists", filespec)
	}

	// Re-open the processedFile
	processedFile, err := ms.processed.Open(filespec.ProcessedPath())

	if err != nil {
		return derp.Wrap(err, location, "Unable to open processed file", filespec)
	}

	defer derp.ReportFunc(processedFile.Close)

	// Copy the (probably remote) processed file to a (definitely local) working file
	if err := ms.working.Write(workingFilename, processedFile); err != nil {
		return derp.Wrap(err, location, "Unable to copy working file", filespec)
	}

	// Triumph
	return nil
}

// setImmutableHeaders marks a served file as unchanging, and cacheable for a day unless the caller set otherwise.
func setImmutableHeaders(header http.Header) {

	header.Set("ETag", "IMMUTABLE")

	if header.Get("Cache-Control") == "" {
		header.Set("Cache-Control", "public, max-age=86400, immutable") // Store in public caches for 1 day
	}
}

// ServeOriginal returns the original, unprocessed file that was added to the mediaserver
func (ms MediaServer) ServeOriginal(responseWriter http.ResponseWriter, _ *http.Request, filename string) error {

	const location = "mediaserver.ServeOriginal"

	// Load the original file
	originalFile, err := ms.original.Open(filename)

	if err != nil {
		return derp.Wrap(err, location, "Unable to open working file", filename)
	}

	defer derp.ReportFunc(originalFile.Close)

	// Write the HTTP response
	responseWriter.Header().Set("Content-Type", "application/octet-stream")
	responseWriter.WriteHeader(http.StatusOK)

	// Copy the original file directly to the response. We don't need any fancy processing.
	if _, err := io.Copy(responseWriter, originalFile); err != nil {
		return derp.Wrap(err, location, "Unable to copy original file to response", filename)
	}

	// You got served.
	return nil
}
