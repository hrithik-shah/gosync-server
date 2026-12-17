package controller

import (
	"net/http"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/config"
)

// Every route here runs behind RequireLibraryAccess; mutations also
// behind RequireLibraryRole(writer) and RequireDevice.
type DirectoryController struct {
	dirs *service.DirectoryService
}

func NewDirectoryController(dirs *service.DirectoryService) *DirectoryController {
	return &DirectoryController{dirs: dirs}
}

// Create handles POST /libraries/{library_id}/directories.
func (c *DirectoryController) Create(w http.ResponseWriter, r *http.Request) error {
	var req payload.CreateDirectoryRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	out, created, err := c.dirs.Create(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), dto.CreateDirectoryInput{
		ID:       uuid.MustParse(req.ID),
		ParentID: uuid.MustParse(req.ParentID),
		Name:     req.Name,
	})
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, createdStatus(created), out)
}

// Get handles GET /libraries/{library_id}/directories/{directory_id}.
func (c *DirectoryController) Get(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "directory_id")
	if err != nil {
		return err
	}
	d, err := c.dirs.Get(r.Context(), middleware.MustLibraryID(r), id)
	if err != nil {
		return err
	}
	httputil.SetETag(w, d.UpdatedSeq)
	return httputil.WriteJSON(w, http.StatusOK, d)
}

// Update handles PATCH /libraries/{library_id}/directories/{directory_id}.
func (c *DirectoryController) Update(w http.ResponseWriter, r *http.Request) error {
	id, in, err := parseUpdate(r, "directory_id")
	if err != nil {
		return err
	}
	out, err := c.dirs.Update(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), id, in)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, out)
}

// Delete handles DELETE /libraries/{library_id}/directories/{directory_id}.
func (c *DirectoryController) Delete(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "directory_id")
	if err != nil {
		return err
	}
	ifMatch, err := httputil.IfMatchSeq(r)
	if err != nil {
		return err
	}
	out, err := c.dirs.Delete(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), id, ifMatch)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, out)
}

// Restore handles POST /libraries/{library_id}/directories/{directory_id}/restore.
func (c *DirectoryController) Restore(w http.ResponseWriter, r *http.Request) error {
	id, in, err := parseRestore(r, "directory_id")
	if err != nil {
		return err
	}
	out, err := c.dirs.Restore(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), id, in)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, out)
}

// Children handles GET /libraries/{library_id}/directories/{directory_id}/children.
func (c *DirectoryController) Children(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "directory_id")
	if err != nil {
		return err
	}
	limit, err := httputil.QueryInt(r, "limit", config.DefaultChildrenPage, 1, config.MaxChildrenPage, false)
	if err != nil {
		return err
	}
	includeDeleted, err := httputil.QueryBool(r, "include_deleted")
	if err != nil {
		return err
	}
	page, err := c.dirs.ListChildren(r.Context(), middleware.MustLibraryID(r), id, r.URL.Query().Get("cursor"), int(limit), includeDeleted)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, page)
}

// parseUpdate reads a rename/move: the item ID, the body and If-Match.
func parseUpdate(r *http.Request, idParam string) (uuid.UUID, dto.UpdateItemInput, error) {
	id, err := httputil.ParseUUIDParam(r, idParam)
	if err != nil {
		return uuid.Nil, dto.UpdateItemInput{}, err
	}
	var req payload.UpdateItemRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return uuid.Nil, dto.UpdateItemInput{}, err
	}
	if req.Name == nil && req.ParentID == nil {
		return uuid.Nil, dto.UpdateItemInput{}, apperror.BadRequest("name or parent_id is required").
			WithDetail("rule", "min_properties")
	}
	ifMatch, err := httputil.IfMatchSeq(r)
	if err != nil {
		return uuid.Nil, dto.UpdateItemInput{}, err
	}
	return id, dto.UpdateItemInput{Name: req.Name, ParentID: payload.OptionalUUID(req.ParentID), IfMatch: ifMatch}, nil
}

// parseRestore reads a restore: the item ID and the optional body.
func parseRestore(r *http.Request, idParam string) (uuid.UUID, dto.RestoreInput, error) {
	id, err := httputil.ParseUUIDParam(r, idParam)
	if err != nil {
		return uuid.Nil, dto.RestoreInput{}, err
	}
	var req payload.RestoreRequest
	if err := httputil.DecodeOptional(r, &req); err != nil {
		return uuid.Nil, dto.RestoreInput{}, err
	}
	return id, dto.RestoreInput{ParentID: payload.OptionalUUID(req.ParentID), Name: req.Name}, nil
}

func createdStatus(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK // idempotent replay
}

// Tags handles PATCH /libraries/{library_id}/directories/{directory_id}/tags.
func (c *DirectoryController) Tags(w http.ResponseWriter, r *http.Request) error {
	id, in, err := parseTagChange(r, "directory_id")
	if err != nil {
		return err
	}
	out, err := c.dirs.ChangeTags(r.Context(), middleware.MustLibraryID(r), middleware.MustDeviceID(r), id, in)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, out)
}

// parseTagChange reads a tag change: the item ID, if idParam is set,
// and the body, which needs add or remove.
func parseTagChange(r *http.Request, idParam string) (uuid.UUID, dto.TagChange, error) {
	var id uuid.UUID
	if idParam != "" {
		var err error
		if id, err = httputil.ParseUUIDParam(r, idParam); err != nil {
			return uuid.Nil, dto.TagChange{}, err
		}
	}
	var req payload.TagChangeRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return uuid.Nil, dto.TagChange{}, err
	}
	if req.Add == nil && req.Remove == nil {
		return uuid.Nil, dto.TagChange{}, apperror.BadRequest("add or remove is required").
			WithDetail("rule", "min_properties")
	}
	return id, dto.TagChange{Add: req.Add, Remove: req.Remove}, nil
}
