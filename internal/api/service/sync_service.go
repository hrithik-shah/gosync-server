package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/config"
	"gosync/internal/models"
)

type SyncService struct {
	store treeStore
	// replayThreshold is K in PROTOCOL.md §4.1.
	replayThreshold int64
	// treePage is the most entries one /sync/tree node returns.
	treePage int
}

func NewSyncService(db *gorm.DB, broker *Broker) *SyncService {
	return &SyncService{store: newTreeStore(db, broker), replayThreshold: config.EventReplayThreshold, treePage: config.MaxTreeEntriesPage}
}

// SetTuning changes K and the tree page size, so tests can reach the
// Merkle and paging paths with small trees. Call it before serving.
func (s *SyncService) SetTuning(replayThreshold int64, treePage int) {
	s.replayThreshold, s.treePage = replayThreshold, treePage
}

type libraryHead struct {
	EventSeq       int64
	MinRetainedSeq int64
	RootHash       string
}

func readHead(db *gorm.DB, libraryID uuid.UUID) (*libraryHead, error) {
	var rows []libraryHead
	err := db.Raw(`
		SELECT l.event_seq, l.min_retained_seq, d.merkle_hash AS root_hash
		FROM libraries l JOIN directories d ON d.library_id = l.id AND d.parent_id IS NULL
		WHERE l.id = ?`, libraryID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// Plan tells a client how to catch up (PROTOCOL.md §4.1).
func (s *SyncService) Plan(ctx context.Context, libraryID uuid.UUID, cursor int64, rootHash string) (dto.SyncPlan, error) {
	h, err := readHead(s.store.db.WithContext(ctx), libraryID)
	if err != nil {
		return dto.SyncPlan{}, apperror.Internal("failed to read library", err)
	}
	if h == nil {
		return dto.SyncPlan{}, apperror.NotFound("library not found")
	}
	return dto.SyncPlan{
		Mode:           planMode(cursor, rootHash, h, s.replayThreshold),
		HeadSeq:        h.EventSeq,
		RootHash:       h.RootHash,
		MinRetainedSeq: h.MinRetainedSeq,
	}, nil
}

func planMode(cursor int64, rootHash string, h *libraryHead, k int64) string {
	switch {
	case rootHash == h.RootHash:
		return "up_to_date"
	case cursor == h.EventSeq: // claims to be current but its tree differs: drifted
		return "merkle"
	case cursor > h.EventSeq: // server restored from backup, or wrong library
		return "merkle"
	case cursor < h.MinRetainedSeq-1: // events after the cursor were pruned
		return "merkle"
	case h.EventSeq-cursor > k:
		return "merkle"
	default:
		return "events"
	}
}

// Events returns the events after a cursor, in seq order. The page and
// head_seq come from one snapshot.
func (s *SyncService) Events(ctx context.Context, libraryID uuid.UUID, after int64, limit int) (dto.EventPage, error) {
	var page dto.EventPage
	err := s.store.snapshot(ctx, func(tx *gorm.DB) error {
		h, err := readHead(tx, libraryID)
		if err != nil {
			return err
		}
		if h == nil {
			return apperror.NotFound("library not found")
		}
		if after < h.MinRetainedSeq-1 {
			return apperror.CursorExpired().WithDetail("min_retained_seq", h.MinRetainedSeq)
		}

		var rows []models.Event
		if err := tx.Raw(`SELECT * FROM events WHERE library_id = ? AND seq > ? ORDER BY seq LIMIT ?`,
			libraryID, after, limit+1).Scan(&rows).Error; err != nil {
			return err
		}
		page.HeadSeq = h.EventSeq
		if len(rows) > limit {
			rows, page.HasMore = rows[:limit], true
		}
		page.Events = make([]dto.Event, len(rows))
		for i, e := range rows {
			page.Events[i] = dto.Event{
				Seq:        e.Seq,
				Type:       string(e.Type),
				DeviceID:   e.DeviceID,
				OccurredAt: e.CreatedAt.UTC(),
				Payload:    json.RawMessage(e.Payload),
			}
		}
		return nil
	})
	if err != nil {
		return dto.EventPage{}, wrapInternal(err, "failed to list events")
	}
	return page, nil
}

type treeCursor struct {
	After uuid.UUID `json:"a"`
}

// Tree returns Merkle nodes for a batch of directories, all read in one
// snapshot as of head_seq. Entries are live children ordered by id bytes,
// the hashing order (PROTOCOL.md §4.3).
func (s *SyncService) Tree(ctx context.Context, libraryID uuid.UUID, reqs []dto.TreeRequest) (dto.TreeResponse, error) {
	resp := dto.TreeResponse{Directories: make([]dto.TreeNode, 0, len(reqs))}
	err := s.store.snapshot(ctx, func(tx *gorm.DB) error {
		h, err := readHead(tx, libraryID)
		if err != nil {
			return err
		}
		if h == nil {
			return apperror.NotFound("library not found")
		}
		resp.HeadSeq = h.EventSeq

		for _, req := range reqs {
			node, err := s.treeNode(tx, libraryID, req)
			if err != nil {
				return err
			}
			resp.Directories = append(resp.Directories, node)
		}
		return nil
	})
	if err != nil {
		return dto.TreeResponse{}, wrapInternal(err, "failed to read tree")
	}
	return resp, nil
}

func (s *SyncService) treeNode(tx *gorm.DB, libraryID uuid.UUID, req dto.TreeRequest) (dto.TreeNode, error) {
	d, err := loadDirectory(tx, libraryID, req.ID)
	if err != nil {
		return dto.TreeNode{}, err
	}
	if d == nil {
		return dto.TreeNode{}, apperror.NotFound("directory not found").WithDetail("id", req.ID)
	}
	node := dto.TreeNode{ID: d.ID, Hash: d.MerkleHash, Deleted: d.DeletedAt != nil, Entries: []dto.TreeEntry{}}
	if node.Deleted {
		return node, nil
	}

	args := map[string]any{"p": d.ID, "limit": s.treePage + 1, "after": uuid.Nil}
	if req.EntriesCursor != "" {
		var c treeCursor
		if err := decodeCursor(req.EntriesCursor, &c); err != nil {
			return dto.TreeNode{}, err
		}
		args["after"] = c.After
	}
	var rows []struct {
		Kind       string
		ID         uuid.UUID
		Name       string
		MerkleHash string
	}
	err = tx.Raw(`
		SELECT c.* FROM (
			SELECT 'directory' AS kind, id, name, merkle_hash FROM directories WHERE parent_id = @p AND deleted_at IS NULL
			UNION ALL
			SELECT 'file', id, name, merkle_hash FROM files WHERE parent_id = @p AND deleted_at IS NULL
		) c WHERE c.id > @after ORDER BY c.id LIMIT @limit`, args).Scan(&rows).Error
	if err != nil {
		return dto.TreeNode{}, err
	}
	if len(rows) > s.treePage {
		rows = rows[:s.treePage]
		node.NextEntriesCursor = encodeCursor(treeCursor{After: rows[len(rows)-1].ID})
	}

	var fileIDs []uuid.UUID
	for _, r := range rows {
		if r.Kind == "file" {
			fileIDs = append(fileIDs, r.ID)
		}
	}
	heads := map[uuid.UUID][]dto.Version{}
	if len(fileIDs) > 0 {
		var fs []models.File
		if err := tx.Raw(`SELECT * FROM files WHERE id IN ?`, fileIDs).Scan(&fs).Error; err != nil {
			return dto.TreeNode{}, err
		}
		files, err := filesToDTO(tx, fs)
		if err != nil {
			return dto.TreeNode{}, err
		}
		for _, f := range files {
			heads[f.ID] = f.Heads
		}
	}
	for _, r := range rows {
		node.Entries = append(node.Entries, dto.TreeEntry{Type: r.Kind, ID: r.ID, Name: r.Name, Hash: r.MerkleHash, Heads: heads[r.ID]})
	}
	return node, nil
}

// HeadSeq returns the library's current head_seq.
func (s *SyncService) HeadSeq(ctx context.Context, libraryID uuid.UUID) (int64, error) {
	h, err := readHead(s.store.db.WithContext(ctx), libraryID)
	if err != nil {
		return 0, apperror.Internal("failed to read library", err)
	}
	if h == nil {
		return 0, apperror.NotFound("library not found")
	}
	return h.EventSeq, nil
}

// Broker returns the broker watch streams subscribe to.
func (s *SyncService) Broker() *Broker { return s.store.broker }

// PruneEvents deletes events that are both beyond each library's newest
// keepCount and older than keepAge, and advances min_retained_seq
// (PROTOCOL.md §3.4). It returns how many events it deleted.
func (s *SyncService) PruneEvents(ctx context.Context, keepCount int64, keepAge time.Duration) (int64, error) {
	db := s.store.db.WithContext(ctx)
	var libraries []uuid.UUID
	if err := db.Raw(`SELECT id FROM libraries WHERE event_seq - min_retained_seq + 1 > ?`, keepCount).
		Scan(&libraries).Error; err != nil {
		return 0, err
	}

	cutoffTime := s.store.now().Add(-keepAge)
	var total int64
	for _, lib := range libraries {
		err := db.Transaction(func(tx *gorm.DB) error {
			// The library lock keeps pruning from interleaving with a
			// writer or another instance's pruner. SKIP LOCKED: a busy
			// library waits for the next round rather than making writers
			// queue behind pruning, or pruners behind each other.
			var head []int64
			if err := tx.Raw(`SELECT event_seq FROM libraries WHERE id = ? FOR UPDATE SKIP LOCKED`, lib).Scan(&head).Error; err != nil || len(head) == 0 {
				return err
			}
			// Nothing to prune (0) when another instance's pruner got
			// here first: libraries are picked before they're locked.
			var cutoff int64
			if err := tx.Raw(`SELECT coalesce(max(seq), 0) FROM events WHERE library_id = ? AND seq <= ? AND created_at < ?`,
				lib, head[0]-keepCount, cutoffTime).Scan(&cutoff).Error; err != nil {
				return err
			}
			if cutoff == 0 {
				return nil
			}
			res := tx.Exec(`DELETE FROM events WHERE library_id = ? AND seq <= ?`, lib, cutoff)
			if res.Error != nil {
				return res.Error
			}
			total += res.RowsAffected
			return tx.Exec(`UPDATE libraries SET min_retained_seq = ? WHERE id = ?`, cutoff+1, lib).Error
		})
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// RunPruner calls PruneEvents every interval until ctx ends.
func (s *SyncService) RunPruner(ctx context.Context, interval time.Duration, keepCount int64, keepAge time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := s.PruneEvents(ctx, keepCount, keepAge)
			if err != nil {
				slog.ErrorContext(ctx, "event pruning failed", "err", err)
			} else if n > 0 {
				slog.InfoContext(ctx, "pruned events", "count", n)
			}
		}
	}
}
