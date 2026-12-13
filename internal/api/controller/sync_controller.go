package controller

import (
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/config"
)

// DefaultWatchPing is how often a watch stream sends a keep-alive
// comment (PROTOCOL.md §4.4).
const DefaultWatchPing = 25 * time.Second

type SyncController struct {
	sync *service.SyncService
	// access re-checks a watcher's membership at every ping, so a stream
	// ends soon after its user is removed or the library is deleted
	// (PROTOCOL.md §16).
	access middleware.LibraryAuthorizer
	ping   time.Duration
}

func NewSyncController(sync *service.SyncService, access middleware.LibraryAuthorizer, ping time.Duration) *SyncController {
	if ping <= 0 {
		ping = DefaultWatchPing
	}
	return &SyncController{sync: sync, access: access, ping: ping}
}

// Plan handles POST /libraries/{library_id}/sync/plan.
func (c *SyncController) Plan(w http.ResponseWriter, r *http.Request) error {
	var req payload.SyncPlanRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	plan, err := c.sync.Plan(r.Context(), middleware.MustLibraryID(r), *req.CursorSeq, req.RootHash)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, plan)
}

// Events handles GET /libraries/{library_id}/sync/events.
func (c *SyncController) Events(w http.ResponseWriter, r *http.Request) error {
	after, err := httputil.QueryInt(r, "after", 0, 0, 1<<62, true)
	if err != nil {
		return err
	}
	limit, err := httputil.QueryInt(r, "limit", config.DefaultEventPage, 1, config.MaxEventPage, false)
	if err != nil {
		return err
	}
	page, err := c.sync.Events(r.Context(), middleware.MustLibraryID(r), after, int(limit))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, page)
}

// Tree handles POST /libraries/{library_id}/sync/tree.
func (c *SyncController) Tree(w http.ResponseWriter, r *http.Request) error {
	var req payload.SyncTreeRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	reqs := make([]dto.TreeRequest, len(req.Directories))
	for i, d := range req.Directories {
		reqs[i] = dto.TreeRequest{ID: uuid.MustParse(d.ID), EntriesCursor: d.EntriesCursor}
	}
	resp, err := c.sync.Tree(r.Context(), middleware.MustLibraryID(r), reqs)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, resp)
}

// Watch handles GET /libraries/{library_id}/sync/watch: a Server-Sent
// Events stream of head_seq. It carries no event data; clients pull
// with /sync/events.
func (c *SyncController) Watch(w http.ResponseWriter, r *http.Request) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return apperror.Internal("response writer can't stream", nil)
	}
	libraryID := middleware.MustLibraryID(r)
	userID := middleware.MustUserID(r)
	broker := c.sync.Broker()

	// Subscribe before reading the head, so no advance falls between.
	sub := broker.Subscribe(libraryID)
	defer broker.Unsubscribe(sub)
	head, err := c.sync.HeadSeq(r.Context(), libraryID)
	if err != nil {
		return err
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no") // don't let a proxy buffer the stream
	w.WriteHeader(http.StatusOK)

	send := func(format string, args ...any) bool {
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false // client gone
		}
		flusher.Flush()
		return true
	}
	if !send("event: head\ndata: {\"head_seq\": %d}\n\n", head) {
		return nil
	}

	ping := time.NewTicker(c.ping)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-broker.Done():
			return nil
		case h := <-sub.C:
			// Publishers can race, so a stale value may arrive late.
			if h > head {
				head = h
				if !send("event: head\ndata: {\"head_seq\": %d}\n\n", head) {
					return nil
				}
			}
		case <-ping.C:
			// No access any more: end the stream. Reconnecting gets the
			// 404 that tells the client.
			if _, err := c.access.LibraryRole(r.Context(), userID, libraryID); err != nil {
				return nil
			}
			if !send(": ping\n\n") {
				return nil
			}
		}
	}
}
