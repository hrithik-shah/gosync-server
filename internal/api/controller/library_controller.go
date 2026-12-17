package controller

import (
	"net/http"

	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/models"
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

// Create handles POST /libraries.
func (c *LibraryController) Create(w http.ResponseWriter, r *http.Request) error {
	var req payload.CreateLibraryRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	library, err := c.libraries.Create(r.Context(), middleware.MustUserID(r), req.Name)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusCreated, payload.FromLibrary(library))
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

// Update handles PATCH /libraries/{library_id} (owners).
func (c *LibraryController) Update(w http.ResponseWriter, r *http.Request) error {
	var req payload.UpdateLibraryRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	library, err := c.libraries.Rename(r.Context(), middleware.MustUserID(r), middleware.MustLibraryID(r), req.Name)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromLibrary(library))
}

// Delete handles DELETE /libraries/{library_id} (owners).
func (c *LibraryController) Delete(w http.ResponseWriter, r *http.Request) error {
	if err := c.libraries.Delete(r.Context(), middleware.MustUserID(r), middleware.MustLibraryID(r)); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Members handles GET /libraries/{library_id}/members (any member).
func (c *LibraryController) Members(w http.ResponseWriter, r *http.Request) error {
	members, err := c.libraries.Members(r.Context(), middleware.MustLibraryID(r))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.ListMembersResponse{Members: payload.FromMembers(members)})
}

// AddMember handles POST /libraries/{library_id}/members (owners).
func (c *LibraryController) AddMember(w http.ResponseWriter, r *http.Request) error {
	var req payload.AddMemberRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	m, err := c.libraries.AddMember(r.Context(), middleware.MustLibraryID(r), req.Email, models.Role(req.Role))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusCreated, payload.FromMember(m))
}

// UpdateMember handles PATCH /libraries/{library_id}/members/{user_id}
// (owners).
func (c *LibraryController) UpdateMember(w http.ResponseWriter, r *http.Request) error {
	user, err := httputil.ParseUUIDParam(r, "user_id")
	if err != nil {
		return err
	}
	var req payload.UpdateMemberRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	m, err := c.libraries.SetRole(r.Context(), middleware.MustLibraryID(r), user, models.Role(req.Role))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromMember(m))
}

// RemoveMember handles DELETE /libraries/{library_id}/members/{user_id}:
// owners remove anyone, and any member can remove themselves.
func (c *LibraryController) RemoveMember(w http.ResponseWriter, r *http.Request) error {
	user, err := httputil.ParseUUIDParam(r, "user_id")
	if err != nil {
		return err
	}
	role, _ := middleware.LibraryRole(r.Context())
	if err := c.libraries.RemoveMember(r.Context(), middleware.MustUserID(r), role, middleware.MustLibraryID(r), user); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Tags handles PATCH /libraries/{library_id}/tags (owners): the
// library's own tags.
func (c *LibraryController) Tags(w http.ResponseWriter, r *http.Request) error {
	_, in, err := parseTagChange(r, "")
	if err != nil {
		return err
	}
	library, err := c.libraries.ChangeTags(r.Context(), middleware.MustUserID(r), middleware.MustLibraryID(r), in)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromLibrary(library))
}

// ItemTags handles GET /libraries/{library_id}/item-tags: the tags on
// the library's folders and files, most used first.
func (c *LibraryController) ItemTags(w http.ResponseWriter, r *http.Request) error {
	tags, err := c.libraries.ItemTags(r.Context(), middleware.MustLibraryID(r))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.ItemTagsResponse{Tags: tags})
}
