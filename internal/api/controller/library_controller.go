package controller

import (
	"net/http"

	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
)

type LibraryController struct {
	libraries *service.LibraryService
}

func NewLibraryController(libraries *service.LibraryService) *LibraryController {
	return &LibraryController{libraries: libraries}
}

// List handles GET /libraries.
func (c *LibraryController) List(w http.ResponseWriter, r *http.Request) error {
	libraries, err := c.libraries.List(r.Context(), middleware.MustUserID(r))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.ListLibrariesResponse{Libraries: payload.FromLibraries(libraries)})
}

// Get handles GET /libraries/{library_id}. It runs behind
// RequireLibraryAccess, which has already resolved the library.
func (c *LibraryController) Get(w http.ResponseWriter, r *http.Request) error {
	library, err := c.libraries.Get(r.Context(), middleware.MustUserID(r), middleware.MustLibraryID(r))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromLibrary(library))
}
