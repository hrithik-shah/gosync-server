package controller

import (
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"regexp"
	"time"

	"github.com/go-chi/chi/v5"

	"gosync/internal/api/apperror"
	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/api/utils/jwtutil"
	"gosync/internal/config"
)

// ContentController handles uploads and downloads (api/PROTOCOL.md §10).
type ContentController struct {
	blobs *service.BlobService
	links DownloadLinks
	idle  time.Duration
}

// DownloadLinks configures download links (api/PROTOCOL.md §10.3): their
// tokens are signed with a key derived from Secret, last TTL, and are
// re-checked against Libraries when used.
type DownloadLinks struct {
	Secret    string
	TTL       time.Duration
	Libraries middleware.LibraryAuthorizer
}

func NewContentController(blobs *service.BlobService, links DownloadLinks) *ContentController {
	return &ContentController{blobs: blobs, links: links, idle: config.TransferIdleTimeout}
}

// Missing handles POST /libraries/{library_id}/blobs/missing.
func (c *ContentController) Missing(w http.ResponseWriter, r *http.Request) error {
	var req payload.MissingBlobsRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	missing, err := c.blobs.Missing(r.Context(), middleware.MustLibraryID(r), req.Hashes)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.MissingBlobsResponse{Missing: missing})
}

var hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Upload handles PUT /libraries/{library_id}/blobs/{hash}.
func (c *ContentController) Upload(w http.ResponseWriter, r *http.Request) error {
	hash := chi.URLParam(r, "hash")
	if !hashPattern.MatchString(hash) {
		return apperror.BadRequest("hash must be 64 lowercase hex characters").
			WithDetail("field", "hash").WithDetail("rule", "format")
	}
	if r.ContentLength < 0 {
		return apperror.LengthRequired()
	}
	body := httputil.IdleReader(w, r.Body, c.idle)
	blob, created, err := c.blobs.Upload(r.Context(), middleware.MustLibraryID(r), hash, r.ContentLength, body)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, createdStatus(created), blob)
}

// VersionChunks handles
// GET /libraries/{library_id}/files/{file_id}/versions/{version_id}/chunks.
func (c *ContentController) VersionChunks(w http.ResponseWriter, r *http.Request) error {
	fileID, err := httputil.ParseUUIDParam(r, "file_id")
	if err != nil {
		return err
	}
	versionID, err := httputil.ParseUUIDParam(r, "version_id")
	if err != nil {
		return err
	}
	out, err := c.blobs.VersionChunks(r.Context(), middleware.MustLibraryID(r), fileID, versionID)
	if err != nil {
		return err
	}
	// A version's chunks never change.
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	return httputil.WriteJSON(w, http.StatusOK, out)
}

// DownloadBlob handles GET /libraries/{library_id}/blobs/{hash}: one
// chunk, so clients fetch only the chunks they lack (PROTOCOL.md §13.2).
func (c *ContentController) DownloadBlob(w http.ResponseWriter, r *http.Request) error {
	hash := chi.URLParam(r, "hash")
	if !hashPattern.MatchString(hash) {
		return apperror.BadRequest("hash must be 64 lowercase hex characters").
			WithDetail("field", "hash").WithDetail("rule", "format")
	}
	content, err := c.blobs.LibraryBlob(r.Context(), middleware.MustLibraryID(r), hash)
	if err != nil {
		return err
	}
	// Content addressed by its hash never changes.
	return c.serve(w, r, content, "private, max-age=31536000, immutable")
}

// DownloadFile handles GET /libraries/{library_id}/files/{file_id}/content.
func (c *ContentController) DownloadFile(w http.ResponseWriter, r *http.Request) error {
	fileID, err := httputil.ParseUUIDParam(r, "file_id")
	if err != nil {
		return err
	}
	content, err := c.blobs.HeadContent(r.Context(), middleware.MustLibraryID(r), fileID)
	if err != nil {
		return err
	}
	// The head can move, so clients revalidate.
	return c.serve(w, r, content, "private, no-cache")
}

// DownloadVersion handles
// GET /libraries/{library_id}/files/{file_id}/versions/{version_id}/content.
func (c *ContentController) DownloadVersion(w http.ResponseWriter, r *http.Request) error {
	fileID, err := httputil.ParseUUIDParam(r, "file_id")
	if err != nil {
		return err
	}
	versionID, err := httputil.ParseUUIDParam(r, "version_id")
	if err != nil {
		return err
	}
	content, err := c.blobs.VersionContent(r.Context(), middleware.MustLibraryID(r), fileID, versionID)
	if err != nil {
		return err
	}
	// A version's content never changes.
	return c.serve(w, r, content, "private, max-age=31536000, immutable")
}

// CreateDownloadLink handles
// POST /libraries/{library_id}/files/{file_id}/versions/{version_id}/download-link.
func (c *ContentController) CreateDownloadLink(w http.ResponseWriter, r *http.Request) error {
	fileID, err := httputil.ParseUUIDParam(r, "file_id")
	if err != nil {
		return err
	}
	versionID, err := httputil.ParseUUIDParam(r, "version_id")
	if err != nil {
		return err
	}
	libraryID := middleware.MustLibraryID(r)
	if _, err := c.blobs.VersionContent(r.Context(), libraryID, fileID, versionID); err != nil {
		return err
	}
	token, expires, err := jwtutil.EncodeDownload(jwtutil.Download{
		UserID: middleware.MustUserID(r), LibraryID: libraryID, FileID: fileID, VersionID: versionID,
	}, c.links.Secret, c.links.TTL)
	if err != nil {
		return apperror.Internal("signing a download link", err)
	}
	w.Header().Set("Cache-Control", "no-store")
	return httputil.WriteJSON(w, http.StatusOK, payload.DownloadLink{URL: "/api/v1/downloads/" + token, ExpiresAt: expires})
}

// Download handles GET /downloads/{token}: the link itself authorizes the
// request, so browsers can download straight to disk. Access to the
// library is checked again, so a link dies with its user's membership.
func (c *ContentController) Download(w http.ResponseWriter, r *http.Request) error {
	d, err := jwtutil.DecodeDownload(chi.URLParam(r, "token"), c.links.Secret)
	switch {
	case errors.Is(err, jwtutil.ErrTokenExpired):
		return apperror.UnauthorizedReason("download link expired", apperror.ReasonTokenExpired)
	case errors.Is(err, jwtutil.ErrEmptySecret):
		return apperror.Internal("download links are misconfigured", err)
	case err != nil:
		return apperror.UnauthorizedReason("invalid download link", apperror.ReasonInvalidToken)
	}
	role, err := c.links.Libraries.LibraryRole(r.Context(), d.UserID, d.LibraryID)
	if err != nil {
		return err
	}
	if !role.AtLeast(middleware.RoleReader) {
		return apperror.NotFound("library not found")
	}
	content, err := c.blobs.VersionContent(r.Context(), d.LibraryID, d.FileID, d.VersionID)
	if err != nil {
		return err
	}
	// The URL is a credential: keep it out of caches and Referer headers.
	w.Header().Set("Referrer-Policy", "no-referrer")
	return c.serve(w, r, content, "private, no-store")
}

// serve writes content with http.ServeContent, which implements Range,
// If-Range and If-None-Match against the ETag.
func (c *ContentController) serve(w http.ResponseWriter, r *http.Request, content service.Content, cacheControl string) error {
	h := w.Header()
	// User content is never rendered: a fixed type, no sniffing, and a
	// sandbox in case a browser opens it anyway.
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": content.Name})
	if disposition == "" {
		disposition = "attachment"
	}
	h.Set("Content-Disposition", disposition)
	h.Set("ETag", `"`+content.Hash+`"`)
	h.Set("Cache-Control", cacheControl)

	rd := c.blobs.Reader(r.Context(), content)
	defer rd.Close()
	iw, done := httputil.IdleWriter(w, c.idle)
	defer done()
	http.ServeContent(&errorAsJSON{ResponseWriter: iw, r: r}, r, "", time.Time{}, rd)

	if rd.Err != nil && r.Context().Err() == nil {
		slog.ErrorContext(r.Context(), "download failed mid-stream",
			"version_id", content.VersionID, "err", rd.Err, "request_id", middleware.RequestID(r.Context()))
	}
	return nil
}

// errorAsJSON turns the plain-text errors http.ServeContent writes (416,
// and 412 for If-Match) into the API's JSON error body.
type errorAsJSON struct {
	http.ResponseWriter
	r       *http.Request
	errored bool
}

func (w *errorAsJSON) WriteHeader(status int) {
	var err *apperror.AppError
	switch status {
	case http.StatusRequestedRangeNotSatisfiable:
		err = apperror.RangeNotSatisfiable()
	case http.StatusPreconditionFailed:
		err = apperror.New(http.StatusPreconditionFailed, apperror.CodePrecondition, "precondition failed")
	default:
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.errored = true
	middleware.WriteError(w.ResponseWriter, w.r, err)
}

func (w *errorAsJSON) Write(p []byte) (int, error) {
	if w.errored {
		return len(p), nil // drop ServeContent's plain-text message
	}
	return w.ResponseWriter.Write(p)
}

func (w *errorAsJSON) Unwrap() http.ResponseWriter { return w.ResponseWriter }
