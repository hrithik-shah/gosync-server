package controller

import (
	"net/http"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/middleware"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/config"
)

type StarController struct {
	stars *service.StarService
}

func NewStarController(stars *service.StarService) *StarController {
	return &StarController{stars: stars}
}

// StarDirectory handles PUT /libraries/{library_id}/directories/{directory_id}/star.
func (c *StarController) StarDirectory(w http.ResponseWriter, r *http.Request) error {
	return c.set(w, r, service.StarDirectory, "directory_id", true)
}

// UnstarDirectory handles DELETE /libraries/{library_id}/directories/{directory_id}/star.
func (c *StarController) UnstarDirectory(w http.ResponseWriter, r *http.Request) error {
	return c.set(w, r, service.StarDirectory, "directory_id", false)
}

// StarFile handles PUT /libraries/{library_id}/files/{file_id}/star.
func (c *StarController) StarFile(w http.ResponseWriter, r *http.Request) error {
	return c.set(w, r, service.StarFile, "file_id", true)
}

// UnstarFile handles DELETE /libraries/{library_id}/files/{file_id}/star.
func (c *StarController) UnstarFile(w http.ResponseWriter, r *http.Request) error {
	return c.set(w, r, service.StarFile, "file_id", false)
}

func (c *StarController) set(w http.ResponseWriter, r *http.Request, kind service.StarKind, param string, on bool) error {
	id, err := httputil.ParseUUIDParam(r, param)
	if err != nil {
		return err
	}
	user, lib := middleware.MustUserID(r), middleware.MustLibraryID(r)
	if on {
		err = c.stars.Star(r.Context(), user, lib, kind, id)
	} else {
		err = c.stars.Unstar(r.Context(), user, lib, kind, id)
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// List handles GET /stars.
func (c *StarController) List(w http.ResponseWriter, r *http.Request) error {
	var library *uuid.UUID
	if raw := r.URL.Query().Get("library_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return apperror.BadRequest("library_id must be a UUID").WithDetail("field", "library_id").WithDetail("rule", "uuid")
		}
		library = &id
	}
	limit, err := httputil.QueryInt(r, "limit", config.DefaultStarsPage, 1, config.MaxStarsPage, false)
	if err != nil {
		return err
	}
	page, err := c.stars.List(r.Context(), middleware.MustUserID(r), library, r.URL.Query().Get("cursor"), int(limit))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, page)
}
