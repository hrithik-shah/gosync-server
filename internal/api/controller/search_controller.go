package controller

import (
	"net/http"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/config"
)

type SearchController struct {
	search *service.SearchService
}

func NewSearchController(search *service.SearchService) *SearchController {
	return &SearchController{search: search}
}

// Search handles GET /search (PROTOCOL.md §20).
func (c *SearchController) Search(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	in := dto.SearchInput{
		Query:     query.Get("q"),
		Tags:      query["tag"],
		Type:      query.Get("type"),
		Extension: query.Get("ext"),
		Cursor:    query.Get("cursor"),
	}
	if raw := query.Get("library_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return apperror.BadRequest("library_id must be a UUID").WithDetail("field", "library_id").WithDetail("rule", "uuid")
		}
		in.LibraryID = &id
	}
	if query.Get("content") != "" {
		content, err := httputil.QueryBool(r, "content")
		if err != nil {
			return err
		}
		in.NamesOnly = !content
	}
	limit, err := httputil.QueryInt(r, "limit", config.DefaultSearchPage, 1, config.MaxSearchPage, false)
	if err != nil {
		return err
	}
	in.Limit = int(limit)
	page, err := c.search.Search(r.Context(), middleware.MustUserID(r), in)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, page)
}
