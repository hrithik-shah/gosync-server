package controller

import (
	"net/http"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/config"
)

type FileController struct {
	files *service.FileService
}

func NewFileController(files *service.FileService) *FileController {
	return &FileController{files: files}
}

// Create handles POST /libraries/{library_id}/files.
func (c *FileController) Create(w http.ResponseWriter, r *http.Request) error {
	var req payload.CreateFileRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	out, created, err := c.files.Create(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), dto.CreateFileInput{
		ID:       uuid.MustParse(req.ID),
		ParentID: uuid.MustParse(req.ParentID),
		Name:     req.Name,
		Version:  req.Version.Input(),
	})
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, createdStatus(created), out)
}

// Get handles GET /libraries/{library_id}/files/{file_id}.
func (c *FileController) Get(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "file_id")
	if err != nil {
		return err
	}
	f, err := c.files.Get(r.Context(), middleware.MustLibraryID(r), id)
	if err != nil {
		return err
	}
	httputil.SetETag(w, f.UpdatedSeq)
	return httputil.WriteJSON(w, http.StatusOK, f)
}

// Update handles PATCH /libraries/{library_id}/files/{file_id}.
func (c *FileController) Update(w http.ResponseWriter, r *http.Request) error {
	id, in, err := parseUpdate(r, "file_id")
	if err != nil {
		return err
	}
	out, err := c.files.Update(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), id, in)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, out)
}

// Delete handles DELETE /libraries/{library_id}/files/{file_id}.
func (c *FileController) Delete(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "file_id")
	if err != nil {
		return err
	}
	ifMatch, err := httputil.IfMatchSeq(r)
	if err != nil {
		return err
	}
	out, err := c.files.Delete(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), id, ifMatch)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, out)
}

// Restore handles POST /libraries/{library_id}/files/{file_id}/restore.
func (c *FileController) Restore(w http.ResponseWriter, r *http.Request) error {
	id, in, err := parseRestore(r, "file_id")
	if err != nil {
		return err
	}
	out, err := c.files.Restore(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), id, in)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, out)
}

// CreateVersion handles POST /libraries/{library_id}/files/{file_id}/versions.
func (c *FileController) CreateVersion(w http.ResponseWriter, r *http.Request) error {
	fileID, err := httputil.ParseUUIDParam(r, "file_id")
	if err != nil {
		return err
	}
	var req payload.CreateVersionRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	out, created, err := c.files.CreateVersion(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), fileID,
		dto.CreateVersionInput{NewVersionInput: req.NewVersion.Input(), ParentVersionIDs: payload.UUIDs(req.ParentVersionIDs), Squash: req.Squash})
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, createdStatus(created), out)
}

// ListVersions handles GET /libraries/{library_id}/files/{file_id}/versions.
func (c *FileController) ListVersions(w http.ResponseWriter, r *http.Request) error {
	fileID, err := httputil.ParseUUIDParam(r, "file_id")
	if err != nil {
		return err
	}
	limit, err := httputil.QueryInt(r, "limit", config.DefaultVersionPage, 1, config.MaxVersionPage, false)
	if err != nil {
		return err
	}
	page, err := c.files.ListVersions(r.Context(), middleware.MustLibraryID(r), fileID, r.URL.Query().Get("cursor"), int(limit))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, page)
}

// GetVersion handles GET /libraries/{library_id}/files/{file_id}/versions/{version_id}.
func (c *FileController) GetVersion(w http.ResponseWriter, r *http.Request) error {
	fileID, err := httputil.ParseUUIDParam(r, "file_id")
	if err != nil {
		return err
	}
	versionID, err := httputil.ParseUUIDParam(r, "version_id")
	if err != nil {
		return err
	}
	v, err := c.files.GetVersion(r.Context(), middleware.MustLibraryID(r), fileID, versionID)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, v)
}

// Tags handles PATCH /libraries/{library_id}/files/{file_id}/tags.
func (c *FileController) Tags(w http.ResponseWriter, r *http.Request) error {
	id, in, err := parseTagChange(r, "file_id")
	if err != nil {
		return err
	}
	out, err := c.files.ChangeTags(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), id, in)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, out)
}
