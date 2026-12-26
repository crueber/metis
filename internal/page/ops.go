package page

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	MaxBatchOps          = 100
	MaxBatchBytes        = 256 * 1024
	MaxLiveBlocksPerPage = 5000
	MaxChildrenPerParent = 200
	MaxBlockDepth        = 4 // 5 nesting levels: depth 0..4
	MaxOrderKeyRetries   = 3
	IdempotencyTTL       = 24 * time.Hour
)

var (
	ErrValidation        = errors.New("validation failed")
	ErrNotFound          = errors.New("page or block not found")
	ErrPageDeleted       = errors.New("page is deleted")
	ErrStalePage         = errors.New("stale page version")
	ErrTextConflict      = errors.New("block version conflict")
	ErrPropsConflict     = errors.New("props version conflict")
	ErrIdempotencyReused = errors.New("idempotency key reused with different payload")
	ErrInvalidMove       = errors.New("invalid block move or depth")
	ErrCapacityExceeded  = errors.New("page or parent block capacity exceeded")
	ErrBatchRejected     = errors.New("atomic batch rejected")
	ErrPayloadTooLarge   = errors.New("batch payload exceeds 256 KB")
)

// BatchRequest represents an atomic (default) or bulk-import op batch against one page.
type BatchRequest struct {
	WorkspaceID    string `json:"workspace_id,omitempty"`
	PageID         string `json:"page_id,omitempty"`
	ActorID        string `json:"actor_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	RawBody        []byte `json:"-"`

	BaseVersion         int64  `json:"base_version"`
	Atomic              *bool  `json:"atomic,omitempty"`
	ClientID            string `json:"client_id,omitempty"`
	ConnID              string `json:"conn_id,omitempty"`
	Ops                 []Op   `json:"ops"`
	SkipInsertRevisions bool   `json:"-"`
}

func (r BatchRequest) isAtomic() bool {
	return r.Atomic == nil || *r.Atomic
}

// Op represents a single edit operation inside a BatchRequest.
type Op struct {
	OpID          string          `json:"op_id"`
	Kind          string          `json:"kind,omitempty"`
	OpAlias       string          `json:"op,omitempty"`
	BlockID       string          `json:"block_id,omitempty"`
	ClientBlockID string          `json:"client_block_id,omitempty"`
	BlockVersion  int64           `json:"block_version,omitempty"`
	ParentID      *string         `json:"parent_id,omitempty"`
	AfterID       *string         `json:"after_id,omitempty"`
	Prepend       *bool           `json:"prepend,omitempty"`
	Type          string          `json:"type,omitempty"`
	Props         json.RawMessage `json:"props,omitempty"`
	Field         string          `json:"field,omitempty"`
	Spans         []block.Span    `json:"spans,omitempty"`
	Text          []block.Span    `json:"text,omitempty"`
	LeaseID       string          `json:"lease_id,omitempty"`
	Offset        int             `json:"offset,omitempty"`
	IntoID        string          `json:"into_id,omitempty"`
	Mode          string          `json:"mode,omitempty"`
	Patch         json.RawMessage `json:"patch,omitempty"`
	RowID         *string         `json:"row_id,omitempty"`
	RowVersion    *int64          `json:"row_version,omitempty"`
	RowPageID     string          `json:"row_page_id,omitempty"`
	PropertyID    string          `json:"property_id,omitempty"`
	Value         json.RawMessage `json:"value,omitempty"`
	ValueVersion  int64           `json:"value_version,omitempty"`
}

func (o Op) canonicalKind() string {
	k := o.Kind
	if k == "" {
		k = o.OpAlias
	}
	switch k {
	case "insert_block", "insert":
		return "insert"
	case "move_block", "move":
		return "move"
	case "delete_block", "delete":
		return "delete"
	case "restore_block", "restore":
		return "restore"
	default:
		return k
	}
}

func (o Op) targetBlockID() string {
	if o.BlockID != "" {
		return o.BlockID
	}
	return o.ClientBlockID
}

func (o Op) resolvedSpans() []block.Span {
	if o.Spans != nil {
		return o.Spans
	}
	return o.Text
}

type AppliedOp struct {
	OpID         string          `json:"op_id"`
	BlockID      string          `json:"block_id"`
	BlockVersion int64           `json:"block_version"`
	OrderKey     string          `json:"order_key,omitempty"`
	DeletedIDs   []string        `json:"deleted_ids,omitempty"`
	CreatedID    string          `json:"created_id,omitempty"`
	Merged       bool            `json:"merged,omitempty"`
	MergedProps  json.RawMessage `json:"merged_props,omitempty"`
}

type RejectedOp struct {
	OpID       string `json:"op_id"`
	BlockID    string `json:"block_id,omitempty"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	HolderID   string `json:"holder_id,omitempty"`
	HolderName string `json:"holder_name,omitempty"`
}

type BatchResponse struct {
	PageVersion     int64        `json:"page_version"`
	Partial         bool         `json:"partial"`
	Applied         []AppliedOp  `json:"applied"`
	Rejected        []RejectedOp `json:"rejected"`
	ServerTime      string       `json:"server_time"`
	Replayed        bool         `json:"-"`
	NotifiedUserIDs []string     `json:"-"`
}

// Service executes block operations, lease checks, and page snapshots.
type Service struct {
	store  *store.Store
	leases *LeaseManager
	Now    func() time.Time
}

// NewService constructs a page Service backed by store and LeaseManager.
func NewService(st *store.Store, leases *LeaseManager) *Service {
	if leases == nil {
		leases = NewLeaseManager(st, nil)
	}
	return &Service{
		store:  st,
		leases: leases,
		Now:    leases.Now,
	}
}

// Leases returns the underlying LeaseManager.
func (s *Service) Leases() *LeaseManager { return s.leases }

func (s *Service) nowUTC() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

type pendingMention struct {
	recipientID string
	blockID     string
}

// ApplyBatch validates and atomically applies a batch of ops inside a SQLite BEGIN IMMEDIATE transaction.
func (s *Service) ApplyBatch(ctx context.Context, req BatchRequest) (BatchResponse, error) {
	if s.store == nil {
		return BatchResponse{}, errors.New("store is not configured")
	}
	if err := validateBatchEnvelope(&req); err != nil {
		return BatchResponse{}, err
	}

	reqHash, err := computeBatchHash(req)
	if err != nil {
		return BatchResponse{}, fmt.Errorf("%w: %v", ErrValidation, err)
	}
	batchID := ids.New()
	now := s.nowUTC()
	atomic := req.isAtomic()

	var resp BatchResponse
	var conflictErr error
	var deletedLeaseBlocks []string
	var newMentions []pendingMention

	err = s.store.WithTx(ctx, func(tx *sql.Tx) error {
		// 1. Idempotency check inside tx.
		if req.IdempotencyKey != "" {
			rec, err := s.store.GetIdempotencyKeyTx(ctx, tx, req.WorkspaceID, req.ActorID, req.IdempotencyKey, now)
			if err == nil {
				if rec.RequestHash != reqHash {
					return ErrIdempotencyReused
				}
				if rec.Response != nil {
					if uerr := json.Unmarshal([]byte(*rec.Response), &resp); uerr == nil {
						resp.Replayed = true
						return nil
					}
				}
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}

		// 2. Load page & verify not trashed.
		pageVersion, pageTitle, _, pageDeleted, err := s.store.GetPageHeaderTx(ctx, tx, req.WorkspaceID, req.PageID)
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if pageDeleted {
			return ErrPageDeleted
		}

		// 2b. Cross-batch (page_id, op_id) deduplication via persisted block_revision rows.
		// Check before stale_page rejection so retries across batches with a new Idempotency-Key stay idempotent.
		dedupedByIdx := make(map[int]AppliedOp)
		for i := range req.Ops {
			op := req.Ops[i]
			if op.OpID == "" {
				continue
			}
			rev, ferr := s.store.FindBlockRevisionByOpIDTx(ctx, tx, req.PageID, op.OpID)
			if ferr == nil {
				ao := AppliedOp{
					OpID:         op.OpID,
					BlockID:      rev.BlockID,
					BlockVersion: rev.BlockVersion,
				}
				if rev.Op == "split" {
					ao.CreatedID = s.store.FindSplitCreatedBlockByOpIDTx(ctx, tx, req.PageID, op.OpID, rev.BlockID)
				}
				dedupedByIdx[i] = ao
			} else if !errors.Is(ferr, store.ErrNotFound) {
				return ferr
			}
		}
		if len(dedupedByIdx) == len(req.Ops) {
			appliedAll := make([]AppliedOp, len(req.Ops))
			for i := range req.Ops {
				appliedAll[i] = dedupedByIdx[i]
			}
			resp = BatchResponse{
				PageVersion: pageVersion,
				Partial:     false,
				Applied:     appliedAll,
				Rejected:    []RejectedOp{},
				ServerTime:  now.Format("2006-01-02T15:04:05.000Z"),
				Replayed:    true,
			}
			return nil
		}

		// 3. Structural ops require base_version == page.version unless all intervening
		// revisions are non-structural edits on blocks disjoint from the structural op.
		hasStructural := batchHasStructuralOp(req.Ops)
		if hasStructural && req.BaseVersion != pageVersion {
			canRebase, rerr := s.canRebaseStructuralBatchTx(ctx, tx, req, pageVersion)
			if rerr != nil {
				return rerr
			}
			if !canRebase {
				resp = BatchResponse{
					PageVersion: pageVersion,
					Applied:     []AppliedOp{},
					Rejected: []RejectedOp{{
						OpID:    req.Ops[0].OpID,
						Code:    "stale_page",
						Message: fmt.Sprintf("expected page version %d, got %d", pageVersion, req.BaseVersion),
					}},
					ServerTime: now.Format("2006-01-02T15:04:05.000Z"),
				}
				conflictErr = ErrStalePage
				return ErrStalePage
			}
		}

		newPageVersion := pageVersion + 1
		applied := make([]AppliedOp, 0, len(req.Ops))
		rejected := make([]RejectedOp, 0)
		var batchMentions []pendingMention
		var batchDeleted []string
		batchState := &batchExecState{
			createdInBatch:      make(map[string]bool),
			firstVersionInBatch: make(map[string]int64),
		}
		if req.SkipInsertRevisions && batchAllInserts(req.Ops) {
			liveCount, cerr := s.store.CountLiveBlocksTx(ctx, tx, req.PageID)
			if cerr != nil {
				return cerr
			}
			if liveCount == 0 {
				revCount, rerr := s.store.CountPageRevisionsTx(ctx, tx, req.PageID)
				if rerr != nil {
					return rerr
				}
				if revCount == 0 {
					batchState.skipInsertRevisions = true
				}
			}
		}

		for i := range req.Ops {
			if prev, dup := dedupedByIdx[i]; dup {
				applied = append(applied, prev)
				continue
			}
			op := req.Ops[i]
			kind := op.canonicalKind()
			a, mentions, delIDs, rej, opErr := s.applyOneOpTx(ctx, tx, req, op, kind, pageTitle, newPageVersion, batchID, now, batchState)
			if opErr != nil {
				if atomic {
					if rej != nil {
						rejected = append(rejected, *rej)
					}
					resp = BatchResponse{
						PageVersion: pageVersion,
						Partial:     false,
						Applied:     []AppliedOp{},
						Rejected:    rejected,
						ServerTime:  now.Format("2006-01-02T15:04:05.000Z"),
					}
					conflictErr = opErr
					return opErr
				}
				if rej != nil {
					rejected = append(rejected, *rej)
					continue
				}
				return opErr
			}
			applied = append(applied, a)
			batchMentions = append(batchMentions, mentions...)
			batchDeleted = append(batchDeleted, delIDs...)
		}

		if len(applied) == 0 && len(rejected) > 0 {
			resp = BatchResponse{
				PageVersion: pageVersion,
				Partial:     !atomic,
				Applied:     applied,
				Rejected:    rejected,
				ServerTime:  now.Format("2006-01-02T15:04:05.000Z"),
			}
			conflictErr = ErrBatchRejected
			return ErrBatchRejected
		}

		expected := pageVersion
		bumped, err := s.store.BumpPageVersionTx(ctx, tx, req.WorkspaceID, req.PageID, req.ActorID, &expected, now)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				return ErrStalePage
			}
			return err
		}

		resp = BatchResponse{
			PageVersion: bumped,
			Partial:     !atomic && len(rejected) > 0,
			Applied:     applied,
			Rejected:    rejected,
			ServerTime:  now.Format("2006-01-02T15:04:05.000Z"),
		}

		if req.IdempotencyKey != "" {
			rawResp, err := json.Marshal(resp)
			if err != nil {
				return err
			}
			respStr := string(rawResp)
			resID := req.PageID
			if err := s.store.PutIdempotencyKeyTx(ctx, tx, store.IdempotencyRecord{
				WorkspaceID: req.WorkspaceID,
				ActorID:     req.ActorID,
				Key:         req.IdempotencyKey,
				RequestHash: reqHash,
				Status:      200,
				Response:    &respStr,
				ResourceID:  &resID,
				CreatedAt:   now,
				ExpiresAt:   now.Add(IdempotencyTTL),
			}); err != nil {
				return err
			}
		}

		newMentions = batchMentions
		deletedLeaseBlocks = batchDeleted
		return nil
	})

	if err != nil {
		if conflictErr != nil {
			return resp, conflictErr
		}
		return resp, err
	}
	if resp.Replayed {
		return resp, nil
	}

	// Post-commit side effects: release deleted block leases and enqueue mention notifications.
	for _, bid := range deletedLeaseBlocks {
		s.leases.ReleaseByBlock(ctx, req.PageID, bid)
	}
	notifiedSeen := make(map[string]bool)
	for _, m := range newMentions {
		payload, _ := json.Marshal(map[string]string{
			"page_id":  req.PageID,
			"block_id": m.blockID,
		})
		inserted, _ := s.store.InsertMentionNotification(ctx, store.MentionNotificationInput{
			WorkspaceID:     req.WorkspaceID,
			RecipientUserID: m.recipientID,
			ActorID:         req.ActorID,
			PageID:          req.PageID,
			BlockID:         m.blockID,
			Payload:         string(payload),
			CreatedAt:       now,
		})
		if inserted && !notifiedSeen[m.recipientID] {
			notifiedSeen[m.recipientID] = true
			resp.NotifiedUserIDs = append(resp.NotifiedUserIDs, m.recipientID)
		}
	}
	return resp, nil
}

func validateBatchEnvelope(req *BatchRequest) error {
	if len(req.RawBody) > MaxBatchBytes {
		return ErrPayloadTooLarge
	}
	if len(req.RawBody) == 0 {
		if b, err := json.Marshal(req); err == nil && len(b) > MaxBatchBytes {
			return ErrPayloadTooLarge
		}
	}
	if !ids.IsValid(req.WorkspaceID) {
		return fmt.Errorf("%w: invalid workspace_id", ErrValidation)
	}
	if !ids.IsValid(req.PageID) {
		return fmt.Errorf("%w: invalid page_id", ErrValidation)
	}
	if !ids.IsValid(req.ActorID) {
		return fmt.Errorf("%w: invalid actor_id", ErrValidation)
	}
	if req.IdempotencyKey != "" && !ids.IsValid(req.IdempotencyKey) {
		return fmt.Errorf("%w: invalid idempotency_key", ErrValidation)
	}
	if len(req.Ops) == 0 || len(req.Ops) > MaxBatchOps {
		return fmt.Errorf("%w: ops count must be between 1 and %d", ErrValidation, MaxBatchOps)
	}

	seenOps := make(map[string]struct{}, len(req.Ops))
	for i := range req.Ops {
		op := &req.Ops[i]
		if !ids.IsValid(op.OpID) {
			return fmt.Errorf("%w: ops[%d] invalid op_id", ErrValidation, i)
		}
		if _, dup := seenOps[op.OpID]; dup {
			return fmt.Errorf("%w: duplicate op_id %q", ErrValidation, op.OpID)
		}
		seenOps[op.OpID] = struct{}{}

		kind := op.canonicalKind()
		switch kind {
		case "insert":
			bid := op.targetBlockID()
			if !ids.IsValid(bid) {
				return fmt.Errorf("%w: ops[%d] insert requires valid block_id", ErrValidation, i)
			}
			if op.ParentID != nil && *op.ParentID != "" && !ids.IsValid(*op.ParentID) {
				return fmt.Errorf("%w: ops[%d] invalid parent_id", ErrValidation, i)
			}
			if op.AfterID != nil && *op.AfterID != "" && !ids.IsValid(*op.AfterID) {
				return fmt.Errorf("%w: ops[%d] invalid after_id", ErrValidation, i)
			}
			norm, _, err := block.Validate(op.Type, op.Props)
			if err != nil {
				return fmt.Errorf("%w: ops[%d] %v", ErrValidation, i, err)
			}
			op.Props = norm

		case "split":
			if !ids.IsValid(op.BlockID) {
				return fmt.Errorf("%w: ops[%d] split requires valid block_id", ErrValidation, i)
			}
			if op.Offset < 0 {
				return fmt.Errorf("%w: ops[%d] split offset cannot be negative", ErrValidation, i)
			}
			if op.IntoID != "" && !ids.IsValid(op.IntoID) {
				return fmt.Errorf("%w: ops[%d] invalid split target id", ErrValidation, i)
			}
			if op.ClientBlockID != "" && !ids.IsValid(op.ClientBlockID) {
				return fmt.Errorf("%w: ops[%d] invalid client_block_id", ErrValidation, i)
			}

		case "merge":
			if !ids.IsValid(op.BlockID) || !ids.IsValid(op.IntoID) || op.BlockID == op.IntoID {
				return fmt.Errorf("%w: ops[%d] merge requires distinct valid block_id and into_id", ErrValidation, i)
			}

		case "indent", "outdent", "restore":
			if !ids.IsValid(op.BlockID) {
				return fmt.Errorf("%w: ops[%d] %s requires valid block_id", ErrValidation, i, kind)
			}

		case "move":
			if !ids.IsValid(op.BlockID) {
				return fmt.Errorf("%w: ops[%d] move requires valid block_id", ErrValidation, i)
			}
			if op.ParentID != nil && *op.ParentID != "" {
				if !ids.IsValid(*op.ParentID) || *op.ParentID == op.BlockID {
					return fmt.Errorf("%w: ops[%d] invalid move parent_id", ErrValidation, i)
				}
			}
			if op.AfterID != nil && *op.AfterID != "" {
				if !ids.IsValid(*op.AfterID) || *op.AfterID == op.BlockID {
					return fmt.Errorf("%w: ops[%d] invalid move after_id", ErrValidation, i)
				}
			}

		case "convert":
			if !ids.IsValid(op.BlockID) {
				return fmt.Errorf("%w: ops[%d] convert requires valid block_id", ErrValidation, i)
			}
			if !block.IsKnown(op.Type) {
				return fmt.Errorf("%w: ops[%d] convert target type %q unknown", ErrValidation, i, op.Type)
			}
			if len(bytes.TrimSpace(op.Props)) > 0 {
				norm, _, err := block.Validate(op.Type, op.Props)
				if err != nil {
					return fmt.Errorf("%w: ops[%d] %v", ErrValidation, i, err)
				}
				op.Props = norm
			}

		case "delete":
			if !ids.IsValid(op.BlockID) {
				return fmt.Errorf("%w: ops[%d] delete requires valid block_id", ErrValidation, i)
			}
			if op.Mode != "" && op.Mode != "subtree" && op.Mode != "block" {
				return fmt.Errorf("%w: ops[%d] invalid delete mode %q", ErrValidation, i, op.Mode)
			}

		case "update_text":
			if !ids.IsValid(op.BlockID) {
				return fmt.Errorf("%w: ops[%d] update_text requires valid block_id", ErrValidation, i)
			}
			if op.Field != "" && op.Field != "text" {
				return fmt.Errorf("%w: ops[%d] unsupported text field %q", ErrValidation, i, op.Field)
			}
			if op.LeaseID != "" && !ids.IsValid(op.LeaseID) {
				return fmt.Errorf("%w: ops[%d] invalid lease_id", ErrValidation, i)
			}
			canon, err := block.CanonicalizeSpans(op.resolvedSpans())
			if err != nil {
				return fmt.Errorf("%w: ops[%d] %v", ErrValidation, i, err)
			}
			op.Spans = canon
			op.Text = nil

		case "update_props":
			if !ids.IsValid(op.BlockID) {
				return fmt.Errorf("%w: ops[%d] update_props requires valid block_id", ErrValidation, i)
			}
			if len(op.Patch) > block.MaxPropsBytes {
				return fmt.Errorf("%w: ops[%d] patch exceeds 64 KB", ErrValidation, i)
			}
			var patchObj map[string]json.RawMessage
			if err := json.Unmarshal(op.Patch, &patchObj); err != nil || patchObj == nil {
				return fmt.Errorf("%w: ops[%d] patch must be a JSON object", ErrValidation, i)
			}

		case "set_row_value":
			if !ids.IsValid(op.RowPageID) || !ids.IsValid(op.PropertyID) {
				return fmt.Errorf("%w: ops[%d] set_row_value requires valid row_page_id and property_id", ErrValidation, i)
			}
			if len(op.Value) == 0 || !json.Valid(op.Value) || len(op.Value) > block.MaxPropsBytes {
				return fmt.Errorf("%w: ops[%d] invalid row value JSON", ErrValidation, i)
			}

		default:
			return fmt.Errorf("%w: ops[%d] unknown kind %q", ErrValidation, i, op.Kind)
		}
	}
	return nil
}

func batchHasStructuralOp(ops []Op) bool {
	for _, op := range ops {
		switch op.canonicalKind() {
		case "insert", "merge", "indent", "outdent", "move", "delete", "restore":
			return true
		}
	}
	return false
}

func (s *Service) canRebaseStructuralBatchTx(ctx context.Context, tx *sql.Tx, req BatchRequest, pageVersion int64) (bool, error) {
	if req.BaseVersion <= 0 || req.BaseVersion >= pageVersion {
		return false, nil
	}
	revs, err := s.store.ListRevisionsSince(ctx, req.PageID, req.BaseVersion)
	if err != nil {
		return false, err
	}
	if len(revs) == 0 {
		metaRevs, merr := s.store.ListPageMetaRevisionsSince(ctx, req.PageID, req.BaseVersion)
		if merr != nil {
			return false, merr
		}
		if len(metaRevs) == 0 {
			return false, nil
		}
		return true, nil
	}

	involved := make(map[string]bool, len(req.Ops)*3)
	var deleteSubtreeRoots []string
	for _, op := range req.Ops {
		if bid := op.targetBlockID(); bid != "" {
			involved[bid] = true
		}
		if op.ParentID != nil && *op.ParentID != "" {
			involved[*op.ParentID] = true
		}
		if op.AfterID != nil && *op.AfterID != "" {
			involved[*op.AfterID] = true
		}
		if op.IntoID != "" {
			involved[op.IntoID] = true
		}
		if op.canonicalKind() == "delete" && op.Mode != "block" && op.BlockID != "" {
			deleteSubtreeRoots = append(deleteSubtreeRoots, op.BlockID)
		}
	}

	if len(deleteSubtreeRoots) > 0 {
		liveBlocks, lerr := s.store.ListLiveBlocksByPageTx(ctx, tx, req.PageID)
		if lerr != nil {
			return false, lerr
		}
		childrenByParent := make(map[string][]string)
		for _, b := range liveBlocks {
			if b.ParentBlockID != nil && *b.ParentBlockID != "" {
				childrenByParent[*b.ParentBlockID] = append(childrenByParent[*b.ParentBlockID], b.ID)
			}
		}
		queue := append([]string(nil), deleteSubtreeRoots...)
		for len(queue) > 0 {
			curID := queue[0]
			queue = queue[1:]
			for _, childID := range childrenByParent[curID] {
				if !involved[childID] {
					involved[childID] = true
					queue = append(queue, childID)
				}
			}
		}
	}

	for _, r := range revs {
		switch r.Op {
		case "update_text", "update_props", "set_row_value":
		default:
			return false, nil
		}
		if involved[r.BlockID] {
			return false, nil
		}
	}
	return true, nil
}

func batchAllInserts(ops []Op) bool {
	if len(ops) == 0 {
		return false
	}
	for _, op := range ops {
		if op.canonicalKind() != "insert" {
			return false
		}
	}
	return true
}

func computeBatchHash(req BatchRequest) (string, error) {
	canonicalOps := make([]json.RawMessage, len(req.Ops))
	for i, op := range req.Ops {
		normProps, err := canonicalJSON(op.Props)
		if err != nil {
			return "", err
		}
		normPatch, err := canonicalJSON(op.Patch)
		if err != nil {
			return "", err
		}
		normValue, err := canonicalJSON(op.Value)
		if err != nil {
			return "", err
		}
		op.Props = normProps
		op.Patch = normPatch
		op.Value = normValue
		op.Kind = op.canonicalKind()
		op.OpAlias = ""
		if op.Spans == nil && op.Text != nil {
			op.Spans = op.Text
			op.Text = nil
		}
		b, err := json.Marshal(op)
		if err != nil {
			return "", err
		}
		canonicalOps[i] = b
	}

	payload := struct {
		WorkspaceID string            `json:"workspace_id"`
		PageID      string            `json:"page_id"`
		ActorID     string            `json:"actor_id"`
		BaseVersion int64             `json:"base_version"`
		Atomic      bool              `json:"atomic"`
		Ops         []json.RawMessage `json:"ops"`
	}{
		WorkspaceID: req.WorkspaceID,
		PageID:      req.PageID,
		ActorID:     req.ActorID,
		BaseVersion: req.BaseVersion,
		Atomic:      req.isAtomic(),
		Ops:         canonicalOps,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b, nil
}

type batchExecState struct {
	createdInBatch      map[string]bool
	firstVersionInBatch map[string]int64
	skipInsertRevisions bool
}

func (bs *batchExecState) recordStartVersion(blockID string, version int64) {
	if bs == nil {
		return
	}
	if _, ok := bs.firstVersionInBatch[blockID]; !ok {
		bs.firstVersionInBatch[blockID] = version
	}
}

func (bs *batchExecState) versionMatches(blockID string, curVersion, opVersion int64, allowZero bool) bool {
	if allowZero && opVersion == 0 {
		return true
	}
	if curVersion == opVersion {
		return true
	}
	if bs == nil {
		return false
	}
	if bs.createdInBatch[blockID] && (opVersion == 0 || opVersion == 1) {
		return true
	}
	if startVer, ok := bs.firstVersionInBatch[blockID]; ok && opVersion == startVer {
		return true
	}
	return false
}

func (s *Service) applyOneOpTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	kind string,
	pageTitle string,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	switch kind {
	case "insert":
		return s.applyInsertTx(ctx, tx, req, op, pageTitle, newPageVersion, batchID, now, bs)
	case "update_text":
		return s.applyUpdateTextTx(ctx, tx, req, op, pageTitle, newPageVersion, batchID, now, bs)
	case "update_props":
		return s.applyUpdatePropsTx(ctx, tx, req, op, pageTitle, newPageVersion, batchID, now, bs)
	case "split":
		return s.applySplitTx(ctx, tx, req, op, pageTitle, newPageVersion, batchID, now, bs)
	case "merge":
		return s.applyMergeTx(ctx, tx, req, op, pageTitle, newPageVersion, batchID, now, bs)
	case "indent":
		return s.applyIndentTx(ctx, tx, req, op, newPageVersion, batchID, now, bs)
	case "outdent":
		return s.applyOutdentTx(ctx, tx, req, op, newPageVersion, batchID, now, bs)
	case "move":
		return s.applyMoveTx(ctx, tx, req, op, newPageVersion, batchID, now, bs)
	case "convert":
		return s.applyConvertTx(ctx, tx, req, op, pageTitle, newPageVersion, batchID, now, bs)
	case "delete":
		return s.applyDeleteTx(ctx, tx, req, op, newPageVersion, batchID, now)
	case "restore":
		return s.applyRestoreTx(ctx, tx, req, op, pageTitle, newPageVersion, batchID, now)
	case "set_row_value":
		return s.applySetRowValueTx(ctx, tx, req, op, now)
	default:
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", "unsupported op kind", nil), fmt.Errorf("%w: unsupported op %q", ErrValidation, kind)
	}
}

func reject(opID, blockID, code, msg string, err error) *RejectedOp {
	r := &RejectedOp{
		OpID:    opID,
		BlockID: blockID,
		Code:    code,
		Message: msg,
	}
	var lc *LeaseConflictError
	if errors.As(err, &lc) {
		r.HolderID = lc.HolderID
		r.HolderName = lc.HolderName
	}
	return r
}

func normalizeParentPtr(p *string) *string {
	if p == nil || *p == "" {
		return nil
	}
	v := *p
	return &v
}

func ptrEqual(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func validateBlockParenting(childType string, parent *store.Block) error {
	if childType == block.TypeColumn {
		if parent == nil || parent.Type != block.TypeColumnList {
			return fmt.Errorf("%w: column must have a column_list parent", ErrInvalidMove)
		}
	}
	if parent != nil && parent.Type == block.TypeColumnList && childType != block.TypeColumn {
		return fmt.Errorf("%w: column_list can only contain column children", ErrInvalidMove)
	}
	return nil
}

func (s *Service) computeOrderKeyAndInsertTx(
	ctx context.Context,
	tx *sql.Tx,
	b store.Block,
	afterID *string,
	prepend *bool,
	now time.Time,
) (store.Block, error) {
	afterNorm := normalizeParentPtr(afterID)
	for attempt := 0; attempt < MaxOrderKeyRetries; attempt++ {
		siblings, err := s.listLiveSiblingsTx(ctx, tx, b.PageID, b.ParentBlockID, "")
		if err != nil {
			return store.Block{}, err
		}
		effAfter := afterNorm
		if effAfter == nil && prepend != nil && !*prepend && len(siblings) > 0 {
			lastID := siblings[len(siblings)-1].ID
			effAfter = &lastID
		}
		key, err := s.pickAndMaybeRebalanceKeyTx(ctx, tx, b.PageID, siblings, effAfter, now)
		if err != nil {
			return store.Block{}, err
		}
		b.OrderKey = key
		inserted, err := s.store.InsertBlockTx(ctx, tx, b)
		if err == nil {
			return inserted, nil
		}
		if !errors.Is(err, store.ErrConflict) || attempt == MaxOrderKeyRetries-1 {
			return store.Block{}, err
		}
	}
	return store.Block{}, store.ErrConflict
}

func (s *Service) computeOrderKeyAndUpdateTx(
	ctx context.Context,
	tx *sql.Tx,
	b store.Block,
	afterID *string,
	prepend *bool,
	now time.Time,
) (store.Block, error) {
	afterNorm := normalizeParentPtr(afterID)
	for attempt := 0; attempt < MaxOrderKeyRetries; attempt++ {
		siblings, err := s.listLiveSiblingsTx(ctx, tx, b.PageID, b.ParentBlockID, b.ID)
		if err != nil {
			return store.Block{}, err
		}
		effAfter := afterNorm
		if effAfter == nil && prepend != nil && !*prepend && len(siblings) > 0 {
			lastID := siblings[len(siblings)-1].ID
			effAfter = &lastID
		}
		key, err := s.pickAndMaybeRebalanceKeyTx(ctx, tx, b.PageID, siblings, effAfter, now)
		if err != nil {
			return store.Block{}, err
		}
		b.OrderKey = key
		updated, err := s.store.UpdateBlockTx(ctx, tx, b)
		if err == nil {
			return updated, nil
		}
		if !errors.Is(err, store.ErrConflict) || attempt == MaxOrderKeyRetries-1 {
			return store.Block{}, err
		}
	}
	return store.Block{}, store.ErrConflict
}

func (s *Service) pickAndMaybeRebalanceKeyTx(
	ctx context.Context,
	tx *sql.Tx,
	pageID string,
	siblings []store.Block,
	afterID *string,
	now time.Time,
) (string, error) {
	lo, hi := "", ""
	insertIdx := 0
	if afterID == nil {
		if len(siblings) > 0 {
			hi = siblings[0].OrderKey
		}
		insertIdx = 0
	} else {
		foundIdx := -1
		for i, sib := range siblings {
			if sib.ID == *afterID {
				foundIdx = i
				break
			}
		}
		if foundIdx < 0 {
			return "", fmt.Errorf("%w: after_id %q is not a sibling under target parent", ErrInvalidMove, *afterID)
		}
		lo = siblings[foundIdx].OrderKey
		if foundIdx+1 < len(siblings) {
			hi = siblings[foundIdx+1].OrderKey
		}
		insertIdx = foundIdx + 1
	}

	key, err := block.KeyBetween(lo, hi)
	if err != nil {
		// Force rebalance if siblings somehow hit an un-splittable boundary.
		return s.rebalanceAndPickTx(ctx, tx, pageID, siblings, insertIdx, now)
	}

	keys := make([]string, 0, len(siblings)+1)
	for i, sib := range siblings {
		if i == insertIdx {
			keys = append(keys, key)
		}
		keys = append(keys, sib.OrderKey)
	}
	if insertIdx == len(siblings) {
		keys = append(keys, key)
	}
	if block.NeedsRebalance(keys) {
		return s.rebalanceAndPickTx(ctx, tx, pageID, siblings, insertIdx, now)
	}
	return key, nil
}

func (s *Service) rebalanceAndPickTx(
	ctx context.Context,
	tx *sql.Tx,
	pageID string,
	siblings []store.Block,
	insertIdx int,
	now time.Time,
) (string, error) {
	rebal := block.RebalanceKeys(len(siblings) + 1)
	updates := make(map[string]string, len(siblings))
	var picked string
	rkIdx := 0
	for i := 0; i <= len(siblings); i++ {
		if i == insertIdx {
			picked = rebal[rkIdx]
			rkIdx++
		}
		if i < len(siblings) {
			updates[siblings[i].ID] = rebal[rkIdx]
			rkIdx++
		}
	}
	if err := s.store.UpdateSiblingOrderKeysTx(ctx, tx, pageID, updates, now); err != nil {
		return "", err
	}
	return picked, nil
}

func (s *Service) listLiveSiblingsTx(ctx context.Context, tx *sql.Tx, pageID string, parentID *string, excludeID string) ([]store.Block, error) {
	return s.store.ListLiveBlocksByParentTx(ctx, tx, pageID, parentID, excludeID)
}

func (s *Service) applyInsertTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	pageTitle string,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	bid := op.targetBlockID()
	existing, err := s.store.GetBlockTx(ctx, tx, req.PageID, bid)
	if err == nil && existing.ID != "" {
		return AppliedOp{}, nil, nil, reject(op.OpID, bid, "block_id_exists", "client block_id is already in use", nil), fmt.Errorf("%w: block_id already exists", ErrValidation)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return AppliedOp{}, nil, nil, nil, err
	}

	liveCount, err := s.store.CountLiveBlocksTx(ctx, tx, req.PageID)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if liveCount >= MaxLiveBlocksPerPage {
		return AppliedOp{}, nil, nil, reject(op.OpID, bid, "capacity_exceeded", "page exceeds 5000 live blocks", nil), ErrCapacityExceeded
	}

	parentID := normalizeParentPtr(op.ParentID)
	depth := 0
	var parentPtr *store.Block
	if parentID != nil {
		parent, err := s.store.GetBlockTx(ctx, tx, req.PageID, *parentID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && parent.DeletedAt != nil) {
			return AppliedOp{}, nil, nil, reject(op.OpID, bid, "invalid_move", "parent block not found", nil), ErrInvalidMove
		}
		if err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
		parentPtr = &parent
		depth = parent.Depth + 1
		if depth > MaxBlockDepth {
			return AppliedOp{}, nil, nil, reject(op.OpID, bid, "invalid_move", "maximum block depth (4) exceeded", nil), ErrInvalidMove
		}
	}
	if err := validateBlockParenting(op.Type, parentPtr); err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, bid, "invalid_move", err.Error(), nil), err
	}

	childCount, err := s.store.CountLiveChildrenTx(ctx, tx, req.PageID, parentID)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if childCount >= MaxChildrenPerParent {
		return AppliedOp{}, nil, nil, reject(op.OpID, bid, "capacity_exceeded", "parent exceeds 200 live children", nil), ErrCapacityExceeded
	}

	normProps, plainText, err := block.Validate(op.Type, op.Props)
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, bid, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}

	b := store.Block{
		ID:            bid,
		WorkspaceID:   req.WorkspaceID,
		PageID:        req.PageID,
		ParentBlockID: parentID,
		Depth:         depth,
		Type:          op.Type,
		Props:         string(normProps),
		PlainText:     plainText,
		Version:       1,
		CreatedBy:     req.ActorID,
		UpdatedBy:     req.ActorID,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	inserted, err := s.computeOrderKeyAndInsertTx(ctx, tx, b, op.AfterID, op.Prepend, now)
	if err != nil {
		if errors.Is(err, ErrInvalidMove) {
			return AppliedOp{}, nil, nil, reject(op.OpID, bid, "invalid_move", err.Error(), nil), err
		}
		return AppliedOp{}, nil, nil, nil, err
	}
	if bs != nil {
		bs.createdInBatch[inserted.ID] = true
	}

	if bs == nil || !bs.skipInsertRevisions {
		if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
			WorkspaceID:  req.WorkspaceID,
			PageID:       req.PageID,
			BlockID:      inserted.ID,
			PageVersion:  newPageVersion,
			BlockVersion: inserted.Version,
			Op:           "insert",
			OpID:         op.OpID,
			BatchID:      batchID,
			ActorID:      req.ActorID,
			Before:       nil,
			After:        nil,
			CreatedAt:    now,
		}); err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
	}

	mentions, err := s.syncBlockIndexesTx(ctx, tx, inserted, pageTitle, nil)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      inserted.ID,
		BlockVersion: inserted.Version,
		OrderKey:     inserted.OrderKey,
	}, mentions, nil, nil, nil
}

func (s *Service) applyUpdateTextTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	pageTitle string,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	field := op.Field
	if field == "" {
		field = "text"
	}
	if bs == nil || !bs.createdInBatch[op.BlockID] {
		if err := s.leases.ValidateHeldForConn(ctx, req.PageID, op.BlockID, field, req.ActorID, op.LeaseID, req.ConnID); err != nil {
			code := "lease_held"
			if errors.Is(err, ErrLeaseRequired) {
				code = "lease_required"
			}
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, code, err.Error(), err), err
		}
	}

	cur, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && cur.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "block_deleted", "block is deleted or missing", nil), ErrTextConflict
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	merged := false
	spansToApply := op.resolvedSpans()
	if !bs.versionMatches(op.BlockID, cur.Version, op.BlockVersion, false) {
		modifiedInBatch := bs != nil && bs.firstVersionInBatch[cur.ID] != 0
		if modifiedInBatch || op.BlockVersion <= 0 || op.BlockVersion >= cur.Version {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "text_conflict", fmt.Sprintf("expected block version %d, got %d", cur.Version, op.BlockVersion), nil), ErrTextConflict
		}
		baseBlock, ok := reconstructBlockAtVersionTx(ctx, s.store, req.PageID, cur, op.BlockVersion)
		if !ok {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "text_conflict", fmt.Sprintf("expected block version %d, got %d", cur.Version, op.BlockVersion), nil), ErrTextConflict
		}
		baseSpans, okBase := extractBlockTextSpans(baseBlock.Type, json.RawMessage(baseBlock.Props))
		curSpans, okCur := extractBlockTextSpans(cur.Type, json.RawMessage(cur.Props))
		if !okBase || !okCur {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "text_conflict", fmt.Sprintf("expected block version %d, got %d", cur.Version, op.BlockVersion), nil), ErrTextConflict
		}
		mergedSpans, okMerge := MergeSpans3Way(baseSpans, curSpans, spansToApply)
		if !okMerge {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "text_conflict", fmt.Sprintf("concurrent text conflict at block version %d (base %d)", cur.Version, op.BlockVersion), nil), ErrTextConflict
		}
		spansToApply = mergedSpans
		merged = true
	}
	bs.recordStartVersion(cur.ID, cur.Version)

	_, oldMentions, _ := block.ExtractLinksAndMentions(cur.Type, json.RawMessage(cur.Props))
	updatedProps, err := replaceBlockTextProps(cur.Type, json.RawMessage(cur.Props), spansToApply)
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}
	normProps, plainText, err := block.Validate(cur.Type, updatedProps)
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}

	prev := cur
	cur.Props = string(normProps)
	cur.PlainText = plainText
	cur.Version++
	cur.UpdatedBy = req.ActorID
	cur.UpdatedAt = now

	updated, err := s.store.UpdateBlockTx(ctx, tx, cur)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      updated.ID,
		PageVersion:  newPageVersion,
		BlockVersion: updated.Version,
		Op:           "update_text",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(prev, updated),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	mentions, err := s.syncBlockIndexesTx(ctx, tx, updated, pageTitle, oldMentions)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	ao := AppliedOp{
		OpID:         op.OpID,
		BlockID:      updated.ID,
		BlockVersion: updated.Version,
		OrderKey:     updated.OrderKey,
	}
	if merged {
		ao.Merged = true
		ao.MergedProps = json.RawMessage(updated.Props)
	}
	return ao, mentions, nil, nil, nil
}

func (s *Service) applyUpdatePropsTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	pageTitle string,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	cur, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && cur.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "block_deleted", "block is deleted or missing", nil), ErrPropsConflict
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	needsMerge := !bs.versionMatches(op.BlockID, cur.Version, op.BlockVersion, false)
	if needsMerge {
		modifiedInBatch := bs != nil && bs.firstVersionInBatch[cur.ID] != 0
		if modifiedInBatch || op.BlockVersion <= 0 || op.BlockVersion >= cur.Version {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "props_conflict", fmt.Sprintf("expected block version %d, got %d", cur.Version, op.BlockVersion), nil), ErrPropsConflict
		}
	}

	var existing map[string]json.RawMessage
	if err := json.Unmarshal([]byte(cur.Props), &existing); err != nil || existing == nil {
		existing = make(map[string]json.RawMessage)
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(op.Patch, &patch); err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}
	_, patchHasText := patch["text"]
	_, patchHasCode := patch["code"]
	if (patchHasText || patchHasCode) && (bs == nil || !bs.createdInBatch[op.BlockID]) {
		field := op.Field
		if field == "" {
			field = "text"
		}
		if err := s.leases.ValidateHeldForConn(ctx, req.PageID, op.BlockID, field, req.ActorID, op.LeaseID, req.ConnID); err != nil {
			code := "lease_held"
			if errors.Is(err, ErrLeaseRequired) {
				code = "lease_required"
			}
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, code, err.Error(), err), err
		}
	}

	merged := false
	if needsMerge {
		baseBlock, ok := reconstructBlockAtVersionTx(ctx, s.store, req.PageID, cur, op.BlockVersion)
		if !ok {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "props_conflict", fmt.Sprintf("expected block version %d, got %d", cur.Version, op.BlockVersion), nil), ErrPropsConflict
		}
		var patchAny map[string]any
		dec := json.NewDecoder(bytes.NewReader(op.Patch))
		dec.UseNumber()
		if err := dec.Decode(&patchAny); err != nil || patchAny == nil {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", "invalid patch JSON", nil), fmt.Errorf("%w: invalid patch JSON", ErrValidation)
		}
		mergedMap, _, okMerge := MergeProps3Way(baseBlock.Props, cur.Props, patchAny)
		if !okMerge {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "props_conflict", fmt.Sprintf("concurrent props conflict at block version %d (base %d)", cur.Version, op.BlockVersion), nil), ErrPropsConflict
		}
		nextExisting := make(map[string]json.RawMessage, len(mergedMap))
		for k, v := range mergedMap {
			rawVal, merr := json.Marshal(v)
			if merr != nil {
				return AppliedOp{}, nil, nil, nil, merr
			}
			nextExisting[k] = rawVal
		}
		existing = nextExisting
		merged = true
	}
	bs.recordStartVersion(cur.ID, cur.Version)

	// If editing a static table row with row_id + row_version, verify and bump row version.
	if cur.Type == block.TypeTable && op.RowID != nil && op.RowVersion != nil {
		var tp block.TableProps
		if err := json.Unmarshal([]byte(cur.Props), &tp); err == nil {
			var rowIdx int
			if _, serr := fmt.Sscanf(*op.RowID, "%d", &rowIdx); serr == nil && rowIdx >= 0 && rowIdx < len(tp.RowVersions) {
				if tp.RowVersions[rowIdx] != *op.RowVersion {
					return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "props_conflict", "table row_version mismatch", nil), ErrPropsConflict
				}
				if _, hasRVs := patch["row_versions"]; !hasRVs {
					tp.RowVersions[rowIdx]++
					if rvRaw, merr := json.Marshal(tp.RowVersions); merr == nil {
						existing["row_versions"] = rvRaw
					}
				}
			}
		}
	}

	if !merged {
		for k, v := range patch {
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				delete(existing, k)
			} else {
				existing[k] = v
			}
		}
	}
	if cur.Type == block.TypeTable {
		if rawRows, hasRows := patch["rows"]; hasRows {
			if _, hasRVs := patch["row_versions"]; !hasRVs {
				var newRows []json.RawMessage
				if bytes.Equal(bytes.TrimSpace(rawRows), []byte("null")) {
					delete(existing, "row_versions")
				} else if json.Unmarshal(rawRows, &newRows) == nil {
					if len(newRows) == 0 {
						delete(existing, "row_versions")
					} else {
						var oldRVs []int64
						if rawOld, ok := existing["row_versions"]; ok {
							_ = json.Unmarshal(rawOld, &oldRVs)
						}
						nextRVs := make([]int64, len(newRows))
						for i := range nextRVs {
							if i < len(oldRVs) && oldRVs[i] >= 1 {
								nextRVs[i] = oldRVs[i]
							} else {
								nextRVs[i] = 1
							}
						}
						if rvRaw, merr := json.Marshal(nextRVs); merr == nil {
							existing["row_versions"] = rvRaw
						}
					}
				}
			}
		}
	}
	mergedRaw, err := json.Marshal(existing)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	oldMediaFileIDs := block.ExtractFileIDs(cur.Type, json.RawMessage(cur.Props))
	_, oldMentions, _ := block.ExtractLinksAndMentions(cur.Type, json.RawMessage(cur.Props))
	normProps, plainText, err := block.Validate(cur.Type, mergedRaw)
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}

	prev := cur
	cur.Props = string(normProps)
	cur.PlainText = plainText
	cur.Version++
	cur.UpdatedBy = req.ActorID
	cur.UpdatedAt = now

	updated, err := s.store.UpdateBlockTx(ctx, tx, cur)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if err := s.softDeleteDroppedFilesTx(ctx, tx, req.WorkspaceID, oldMediaFileIDs, block.ExtractFileIDs(updated.Type, json.RawMessage(updated.Props)), now); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      updated.ID,
		PageVersion:  newPageVersion,
		BlockVersion: updated.Version,
		Op:           "update_props",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(prev, updated),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	mentions, err := s.syncBlockIndexesTx(ctx, tx, updated, pageTitle, oldMentions)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	ao := AppliedOp{
		OpID:         op.OpID,
		BlockID:      updated.ID,
		BlockVersion: updated.Version,
		OrderKey:     updated.OrderKey,
	}
	if merged {
		ao.Merged = true
		ao.MergedProps = json.RawMessage(updated.Props)
	}
	return ao, mentions, nil, nil, nil
}

func (s *Service) applySplitTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	pageTitle string,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	if bs == nil || !bs.createdInBatch[op.BlockID] {
		if err := s.leases.ValidateHeldForConn(ctx, req.PageID, op.BlockID, "text", req.ActorID, op.LeaseID, req.ConnID); err != nil {
			code := "lease_held"
			if errors.Is(err, ErrLeaseRequired) {
				code = "lease_required"
			}
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, code, err.Error(), err), err
		}
	}

	cur, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && cur.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "block_deleted", "block is deleted or missing", nil), ErrTextConflict
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if !bs.versionMatches(op.BlockID, cur.Version, op.BlockVersion, false) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "text_conflict", fmt.Sprintf("expected block version %d, got %d", cur.Version, op.BlockVersion), nil), ErrTextConflict
	}
	bs.recordStartVersion(cur.ID, cur.Version)

	liveCount, err := s.store.CountLiveBlocksTx(ctx, tx, req.PageID)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if liveCount >= MaxLiveBlocksPerPage {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "capacity_exceeded", "page exceeds 5000 live blocks", nil), ErrCapacityExceeded
	}
	childCount, err := s.store.CountLiveChildrenTx(ctx, tx, req.PageID, cur.ParentBlockID)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if childCount >= MaxChildrenPerParent {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "capacity_exceeded", "parent exceeds 200 live children", nil), ErrCapacityExceeded
	}

	leftProps, rightType, rightProps, err := splitBlockProps(cur.Type, json.RawMessage(cur.Props), op.Offset)
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}
	normLeft, leftPT, err := block.Validate(cur.Type, leftProps)
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}
	normRight, rightPT, err := block.Validate(rightType, rightProps)
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}

	newBlockID := op.IntoID
	if newBlockID == "" {
		newBlockID = op.ClientBlockID
	}
	if newBlockID == "" {
		newBlockID = ids.New()
	} else if existing, gerr := s.store.GetBlockTx(ctx, tx, req.PageID, newBlockID); gerr == nil && existing.ID != "" {
		return AppliedOp{}, nil, nil, reject(op.OpID, newBlockID, "block_id_exists", "split target id already in use", nil), fmt.Errorf("%w: block_id already exists", ErrValidation)
	}

	prev := cur
	cur.Props = string(normLeft)
	cur.PlainText = leftPT
	cur.Version++
	cur.UpdatedBy = req.ActorID
	cur.UpdatedAt = now

	updatedLeft, err := s.store.UpdateBlockTx(ctx, tx, cur)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      updatedLeft.ID,
		PageVersion:  newPageVersion,
		BlockVersion: updatedLeft.Version,
		Op:           "split",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(prev, updatedLeft),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if _, err := s.syncBlockIndexesTx(ctx, tx, updatedLeft, pageTitle, nil); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	afterID := updatedLeft.ID
	rightBlock := store.Block{
		ID:            newBlockID,
		WorkspaceID:   req.WorkspaceID,
		PageID:        req.PageID,
		ParentBlockID: updatedLeft.ParentBlockID,
		Depth:         updatedLeft.Depth,
		Type:          rightType,
		Props:         string(normRight),
		PlainText:     rightPT,
		Version:       1,
		CreatedBy:     req.ActorID,
		UpdatedBy:     req.ActorID,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	insertedRight, err := s.computeOrderKeyAndInsertTx(ctx, tx, rightBlock, &afterID, nil, now)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if bs != nil {
		bs.createdInBatch[insertedRight.ID] = true
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      insertedRight.ID,
		PageVersion:  newPageVersion,
		BlockVersion: insertedRight.Version,
		Op:           "split",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       nil,
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if _, err := s.syncBlockIndexesTx(ctx, tx, insertedRight, pageTitle, nil); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      updatedLeft.ID,
		BlockVersion: updatedLeft.Version,
		OrderKey:     updatedLeft.OrderKey,
		CreatedID:    insertedRight.ID,
	}, nil, nil, nil, nil
}

func (s *Service) applyMergeTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	pageTitle string,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	if bs == nil || (!bs.createdInBatch[op.BlockID] && !bs.createdInBatch[op.IntoID]) {
		errInto := s.leases.ValidateHeldForConn(ctx, req.PageID, op.IntoID, "text", req.ActorID, op.LeaseID, req.ConnID)
		if errors.Is(errInto, ErrLeaseHeld) {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.IntoID, "lease_held", errInto.Error(), errInto), errInto
		}
		if errInto != nil {
			errSrc := s.leases.ValidateHeldForConn(ctx, req.PageID, op.BlockID, "text", req.ActorID, op.LeaseID, req.ConnID)
			if errSrc != nil {
				code := "lease_held"
				if errors.Is(errSrc, ErrLeaseRequired) {
					code = "lease_required"
				}
				return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, code, errSrc.Error(), errSrc), errSrc
			}
		}
	}

	src, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && src.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "block_deleted", "source block not found", nil), ErrTextConflict
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	into, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.IntoID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && into.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.IntoID, "block_deleted", "target block not found", nil), ErrTextConflict
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if !ptrEqual(src.ParentBlockID, into.ParentBlockID) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "merge requires sibling blocks", nil), ErrInvalidMove
	}

	mergedProps, err := mergeBlockProps(into.Type, json.RawMessage(into.Props), src.Type, json.RawMessage(src.Props))
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.IntoID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}
	normProps, plainText, err := block.Validate(into.Type, mergedProps)
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.IntoID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}

	_, oldMentions, _ := block.ExtractLinksAndMentions(into.Type, json.RawMessage(into.Props))
	prevInto := into
	bs.recordStartVersion(into.ID, into.Version)
	into.Props = string(normProps)
	into.PlainText = plainText
	into.Version++
	into.UpdatedBy = req.ActorID
	into.UpdatedAt = now

	updatedInto, err := s.store.UpdateBlockTx(ctx, tx, into)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      updatedInto.ID,
		PageVersion:  newPageVersion,
		BlockVersion: updatedInto.Version,
		Op:           "merge",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(prevInto, updatedInto),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	mentions, err := s.syncBlockIndexesTx(ctx, tx, updatedInto, pageTitle, oldMentions)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	// Re-parent any live children of src under into before deleting src, or delete subtree if none.
	children, err := s.listLiveSiblingsTx(ctx, tx, req.PageID, &src.ID, "")
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	for _, child := range children {
		child.ParentBlockID = &updatedInto.ID
		child.UpdatedBy = req.ActorID
		child.UpdatedAt = now
		child.Version++
		if _, err := s.computeOrderKeyAndUpdateTx(ctx, tx, child, nil, nil, now); err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
	}

	nextSrc := src
	nextSrc.Version = src.Version + 1
	nextSrc.UpdatedBy = req.ActorID
	nextSrc.UpdatedAt = now
	nextSrc.DeletedAt = &now
	deletedIDs, err := s.store.SoftDeleteBlockSubtreeTx(ctx, tx, req.WorkspaceID, req.PageID, src.ID, req.ActorID, now)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      src.ID,
		PageVersion:  newPageVersion,
		BlockVersion: nextSrc.Version,
		Op:           "merge",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(src, nextSrc),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	_ = s.store.ReplaceBlockPageLinksTx(ctx, tx, req.WorkspaceID, req.PageID, src.ID, nil)

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      updatedInto.ID,
		BlockVersion: updatedInto.Version,
		OrderKey:     updatedInto.OrderKey,
		DeletedIDs:   deletedIDs,
	}, mentions, deletedIDs, nil, nil
}

func (s *Service) applyIndentTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	cur, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && cur.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "block_deleted", "block not found", nil), ErrNotFound
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	if cur.Type == block.TypeColumn || cur.Type == block.TypeColumnList {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "column and column_list blocks cannot be indented", nil), ErrInvalidMove
	}

	siblings, err := s.listLiveSiblingsTx(ctx, tx, req.PageID, cur.ParentBlockID, "")
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	var prevSib *store.Block
	for i := range siblings {
		if siblings[i].ID == cur.ID {
			if i > 0 {
				prevSib = &siblings[i-1]
			}
			break
		}
	}
	if prevSib == nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "no previous sibling to indent under", nil), ErrInvalidMove
	}
	if err := validateBlockParenting(cur.Type, prevSib); err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", err.Error(), nil), err
	}

	maxSubDepth, err := s.maxSubtreeRelativeDepthTx(ctx, tx, req.PageID, cur.ID, cur.Depth)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	newDepth := prevSib.Depth + 1
	if newDepth+maxSubDepth > MaxBlockDepth {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "maximum block depth (4) exceeded", nil), ErrInvalidMove
	}

	childCount, err := s.store.CountLiveChildrenTx(ctx, tx, req.PageID, &prevSib.ID)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if childCount >= MaxChildrenPerParent {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "capacity_exceeded", "parent exceeds 200 live children", nil), ErrCapacityExceeded
	}

	destChildren, err := s.listLiveSiblingsTx(ctx, tx, req.PageID, &prevSib.ID, "")
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	var afterID *string
	if len(destChildren) > 0 {
		lastID := destChildren[len(destChildren)-1].ID
		afterID = &lastID
	}

	prev := cur
	bs.recordStartVersion(cur.ID, cur.Version)
	depthDelta := newDepth - cur.Depth
	cur.ParentBlockID = &prevSib.ID
	cur.Depth = newDepth
	cur.Version++
	cur.UpdatedBy = req.ActorID
	cur.UpdatedAt = now

	updated, err := s.computeOrderKeyAndUpdateTx(ctx, tx, cur, afterID, nil, now)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if depthDelta != 0 {
		if err := s.shiftDescendantsDepthTx(ctx, tx, req.PageID, updated.ID, depthDelta, req.ActorID, now); err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      updated.ID,
		PageVersion:  newPageVersion,
		BlockVersion: updated.Version,
		Op:           "indent",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(prev, updated),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      updated.ID,
		BlockVersion: updated.Version,
		OrderKey:     updated.OrderKey,
	}, nil, nil, nil, nil
}

func (s *Service) applyOutdentTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	cur, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && cur.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "block_deleted", "block not found", nil), ErrNotFound
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if cur.Type == block.TypeColumn {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "column cannot be outdented out of column_list", nil), ErrInvalidMove
	}
	if cur.ParentBlockID == nil || *cur.ParentBlockID == "" {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "root-level block cannot be outdented", nil), ErrInvalidMove
	}

	parent, err := s.store.GetBlockTx(ctx, tx, req.PageID, *cur.ParentBlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && parent.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "parent block not found", nil), ErrInvalidMove
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if parent.Type == block.TypeColumn {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "cannot outdent block out of column into column_list", nil), ErrInvalidMove
	}

	grandParentID := parent.ParentBlockID
	var grandParentPtr *store.Block
	if grandParentID != nil && *grandParentID != "" {
		gp, gerr := s.store.GetBlockTx(ctx, tx, req.PageID, *grandParentID)
		if errors.Is(gerr, store.ErrNotFound) || (gerr == nil && gp.DeletedAt != nil) {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "grandparent block not found", nil), ErrInvalidMove
		}
		if gerr != nil {
			return AppliedOp{}, nil, nil, nil, gerr
		}
		grandParentPtr = &gp
	}
	if err := validateBlockParenting(cur.Type, grandParentPtr); err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", err.Error(), nil), err
	}
	childCount, err := s.store.CountLiveChildrenTx(ctx, tx, req.PageID, grandParentID)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if childCount >= MaxChildrenPerParent {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "capacity_exceeded", "parent exceeds 200 live children", nil), ErrCapacityExceeded
	}

	newDepth := parent.Depth
	depthDelta := newDepth - cur.Depth
	prev := cur
	bs.recordStartVersion(cur.ID, cur.Version)
	cur.ParentBlockID = grandParentID
	cur.Depth = newDepth
	cur.Version++
	cur.UpdatedBy = req.ActorID
	cur.UpdatedAt = now

	afterID := parent.ID
	updated, err := s.computeOrderKeyAndUpdateTx(ctx, tx, cur, &afterID, nil, now)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if depthDelta != 0 {
		if err := s.shiftDescendantsDepthTx(ctx, tx, req.PageID, updated.ID, depthDelta, req.ActorID, now); err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      updated.ID,
		PageVersion:  newPageVersion,
		BlockVersion: updated.Version,
		Op:           "outdent",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(prev, updated),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      updated.ID,
		BlockVersion: updated.Version,
		OrderKey:     updated.OrderKey,
	}, nil, nil, nil, nil
}

func (s *Service) applyMoveTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	cur, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && cur.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "block_deleted", "block not found", nil), ErrNotFound
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	destParentID := normalizeParentPtr(op.ParentID)
	newDepth := 0
	var destParentPtr *store.Block
	if destParentID != nil {
		parent, err := s.store.GetBlockTx(ctx, tx, req.PageID, *destParentID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && parent.DeletedAt != nil) {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "target parent not found", nil), ErrInvalidMove
		}
		if err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
		destParentPtr = &parent
		// Cycle check using recursive CTE capped at depth 5.
		hasCycle, err := s.wouldCreateCycleTx(ctx, tx, req.PageID, cur.ID, *destParentID)
		if err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
		if hasCycle {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "move would create a cycle", nil), ErrInvalidMove
		}
		newDepth = parent.Depth + 1
	}
	if err := validateBlockParenting(cur.Type, destParentPtr); err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", err.Error(), nil), err
	}

	maxSubDepth, err := s.maxSubtreeRelativeDepthTx(ctx, tx, req.PageID, cur.ID, cur.Depth)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if newDepth+maxSubDepth > MaxBlockDepth {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "maximum block depth (4) exceeded", nil), ErrInvalidMove
	}

	if !ptrEqual(cur.ParentBlockID, destParentID) {
		childCount, err := s.store.CountLiveChildrenTx(ctx, tx, req.PageID, destParentID)
		if err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
		if childCount >= MaxChildrenPerParent {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "capacity_exceeded", "target parent exceeds 200 live children", nil), ErrCapacityExceeded
		}
	}

	prev := cur
	bs.recordStartVersion(cur.ID, cur.Version)
	depthDelta := newDepth - cur.Depth
	cur.ParentBlockID = destParentID
	cur.Depth = newDepth
	cur.Version++
	cur.UpdatedBy = req.ActorID
	cur.UpdatedAt = now

	updated, err := s.computeOrderKeyAndUpdateTx(ctx, tx, cur, op.AfterID, op.Prepend, now)
	if err != nil {
		if errors.Is(err, ErrInvalidMove) {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", err.Error(), nil), err
		}
		return AppliedOp{}, nil, nil, nil, err
	}
	if depthDelta != 0 {
		if err := s.shiftDescendantsDepthTx(ctx, tx, req.PageID, updated.ID, depthDelta, req.ActorID, now); err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      updated.ID,
		PageVersion:  newPageVersion,
		BlockVersion: updated.Version,
		Op:           "move",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(prev, updated),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      updated.ID,
		BlockVersion: updated.Version,
		OrderKey:     updated.OrderKey,
	}, nil, nil, nil, nil
}

func (s *Service) applyConvertTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	pageTitle string,
	newPageVersion int64,
	batchID string,
	now time.Time,
	bs *batchExecState,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	cur, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && cur.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "block_deleted", "block not found", nil), ErrTextConflict
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if !bs.versionMatches(op.BlockID, cur.Version, op.BlockVersion, false) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "text_conflict", fmt.Sprintf("expected block version %d, got %d", cur.Version, op.BlockVersion), nil), ErrTextConflict
	}
	bs.recordStartVersion(cur.ID, cur.Version)

	if !block.CanConvert(cur.Type, op.Type) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", fmt.Sprintf("cannot convert %s to %s", cur.Type, op.Type), nil), fmt.Errorf("%w: cannot convert %s to %s", ErrValidation, cur.Type, op.Type)
	}

	convertedProps, err := block.ConvertProps(cur.Type, op.Type, json.RawMessage(cur.Props))
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}
	nextProps := convertedProps
	if len(bytes.TrimSpace(op.Props)) > 0 {
		// Merge supplied props onto converted props so omitted text/code fields are preserved instead of wiped.
		var baseMap, overrideMap map[string]json.RawMessage
		if json.Unmarshal(convertedProps, &baseMap) == nil && json.Unmarshal(op.Props, &overrideMap) == nil {
			overridesTextOrCode := false
			for k, v := range overrideMap {
				trimmedV := string(bytes.TrimSpace(v))
				if (k == "text" || k == "code") && (trimmedV == "null" || trimmedV == `""` || trimmedV == "[]") {
					if _, hasExisting := baseMap[k]; hasExisting {
						continue
					}
				}
				if k == "items" && (trimmedV == "null" || trimmedV == "[]" || trimmedV == `[{"text":[]}]` || trimmedV == `[{"checked":false,"text":[]}]` || trimmedV == `[{"text":[],"depth":0}]` || trimmedV == `[{"checked":false,"text":[],"depth":0}]`) {
					if _, hasExisting := baseMap[k]; hasExisting {
						continue
					}
				}
				if k == "text" || k == "code" {
					if !bytes.Equal(bytes.TrimSpace(baseMap[k]), bytes.TrimSpace(v)) {
						overridesTextOrCode = true
					}
				}
				baseMap[k] = v
			}
			if overridesTextOrCode && (bs == nil || !bs.createdInBatch[op.BlockID]) {
				field := op.Field
				if field == "" {
					field = "text"
				}
				if err := s.leases.ValidateHeldForConn(ctx, req.PageID, op.BlockID, field, req.ActorID, op.LeaseID, req.ConnID); err != nil {
					code := "lease_held"
					if errors.Is(err, ErrLeaseRequired) {
						code = "lease_required"
					}
					return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, code, err.Error(), err), err
				}
			}
			if merged, merr := json.Marshal(baseMap); merr == nil {
				nextProps = merged
			}
		} else {
			nextProps = op.Props
		}
	}
	normProps, plainText, err := block.Validate(op.Type, nextProps)
	if err != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "validation_failed", err.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, err)
	}

	oldMediaFileIDs := block.ExtractFileIDs(cur.Type, json.RawMessage(cur.Props))
	_, oldMentions, _ := block.ExtractLinksAndMentions(cur.Type, json.RawMessage(cur.Props))
	prev := cur
	cur.Type = op.Type
	cur.Props = string(normProps)
	cur.PlainText = plainText
	cur.Version++
	cur.UpdatedBy = req.ActorID
	cur.UpdatedAt = now

	updated, err := s.store.UpdateBlockTx(ctx, tx, cur)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if err := s.softDeleteDroppedFilesTx(ctx, tx, req.WorkspaceID, oldMediaFileIDs, block.ExtractFileIDs(updated.Type, json.RawMessage(updated.Props)), now); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      updated.ID,
		PageVersion:  newPageVersion,
		BlockVersion: updated.Version,
		Op:           "convert",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(prev, updated),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	mentions, err := s.syncBlockIndexesTx(ctx, tx, updated, pageTitle, oldMentions)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      updated.ID,
		BlockVersion: updated.Version,
		OrderKey:     updated.OrderKey,
	}, mentions, nil, nil, nil
}

func (s *Service) applyDeleteTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	newPageVersion int64,
	batchID string,
	now time.Time,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	cur, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && cur.DeletedAt != nil) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "block_deleted", "block already deleted or missing", nil), ErrNotFound
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	if op.Mode == "block" {
		children, err := s.listLiveSiblingsTx(ctx, tx, req.PageID, &cur.ID, "")
		if err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
		if len(children) > 0 && (cur.Type == block.TypeColumn || cur.Type == block.TypeColumnList) {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "invalid_move", "cannot unwrap children of column or column_list via block delete", nil), ErrInvalidMove
		}
		afterID := cur.ID
		for _, ch := range children {
			ch.ParentBlockID = cur.ParentBlockID
			ch.Depth = cur.Depth
			ch.Version++
			ch.UpdatedBy = req.ActorID
			ch.UpdatedAt = now
			updatedCh, err := s.computeOrderKeyAndUpdateTx(ctx, tx, ch, &afterID, nil, now)
			if err != nil {
				return AppliedOp{}, nil, nil, nil, err
			}
			if err := s.shiftDescendantsDepthTx(ctx, tx, req.PageID, updatedCh.ID, -1, req.ActorID, now); err != nil {
				return AppliedOp{}, nil, nil, nil, err
			}
			afterID = updatedCh.ID
		}
	}

	next := cur
	next.Version = cur.Version + 1
	next.UpdatedBy = req.ActorID
	next.UpdatedAt = now
	next.DeletedAt = &now
	deletedIDs, err := s.store.SoftDeleteBlockSubtreeTx(ctx, tx, req.WorkspaceID, req.PageID, cur.ID, req.ActorID, now)
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	for _, did := range deletedIDs {
		_ = s.store.ReplaceBlockPageLinksTx(ctx, tx, req.WorkspaceID, req.PageID, did, nil)
	}
	if err := s.softDeleteDroppedFilesTx(ctx, tx, req.WorkspaceID, block.ExtractFileIDs(cur.Type, json.RawMessage(cur.Props)), nil, now); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      cur.ID,
		PageVersion:  newPageVersion,
		BlockVersion: next.Version,
		Op:           "delete",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(cur, next),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      cur.ID,
		BlockVersion: cur.Version + 1,
		DeletedIDs:   deletedIDs,
	}, nil, deletedIDs, nil, nil
}

func (s *Service) applyRestoreTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	pageTitle string,
	newPageVersion int64,
	batchID string,
	now time.Time,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	cur, err := s.store.GetBlockTx(ctx, tx, req.PageID, op.BlockID)
	if errors.Is(err, store.ErrNotFound) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "not_found", "block not found", nil), ErrNotFound
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}
	if cur.DeletedAt == nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "not_deleted", "block is already live", nil), ErrStalePage
	}

	restored, err := s.store.RestoreBlockSubtreeTx(ctx, tx, req.WorkspaceID, req.PageID, op.BlockID, req.ActorID, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "not_found", "block not found", nil), ErrNotFound
		}
		if errors.Is(err, store.ErrInvalidMove) {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "parent_deleted", err.Error(), nil), ErrInvalidMove
		}
		if errors.Is(err, store.ErrConflict) {
			return AppliedOp{}, nil, nil, reject(op.OpID, op.BlockID, "restore_conflict", err.Error(), nil), ErrStalePage
		}
		return AppliedOp{}, nil, nil, nil, err
	}

	root := restored[0]
	for _, rb := range restored {
		if rb.ID == op.BlockID {
			root = rb
		}
		if _, err := s.syncBlockIndexesTx(ctx, tx, rb, pageTitle, nil); err != nil {
			return AppliedOp{}, nil, nil, nil, err
		}
	}
	if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
		WorkspaceID:  req.WorkspaceID,
		PageID:       req.PageID,
		BlockID:      root.ID,
		PageVersion:  newPageVersion,
		BlockVersion: root.Version,
		Op:           "restore",
		OpID:         op.OpID,
		BatchID:      batchID,
		ActorID:      req.ActorID,
		Before:       reverseBlockDelta(cur, root),
		After:        nil,
		CreatedAt:    now,
	}); err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      root.ID,
		BlockVersion: root.Version,
		OrderKey:     root.OrderKey,
	}, nil, nil, nil, nil
}

func (s *Service) applySetRowValueTx(
	ctx context.Context,
	tx *sql.Tx,
	req BatchRequest,
	op Op,
	now time.Time,
) (AppliedOp, []pendingMention, []string, *RejectedOp, error) {
	// Verify target row belongs to req.WorkspaceID and is scoped to req.PageID.
	rowCollID, err := s.store.GetRowPageCollectionTx(ctx, tx, req.WorkspaceID, op.RowPageID)
	if errors.Is(err, store.ErrNotFound) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.RowPageID, "not_found", "row page not found", nil), ErrNotFound
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	prop, err := s.store.GetCollectionPropertyTx(ctx, tx, req.WorkspaceID, rowCollID, op.PropertyID)
	if errors.Is(err, store.ErrNotFound) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.PropertyID, "not_found", "property not found on row collection", nil), ErrNotFound
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	normVal, sortProj, verr := dbview.ValidateCellValue(prop, op.Value)
	if verr != nil {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.RowPageID, "validation_failed", verr.Error(), nil), fmt.Errorf("%w: %v", ErrValidation, verr)
	}

	syncTitle := ""
	if prop.Type == "title" {
		var titleStr string
		if json.Unmarshal([]byte(normVal), &titleStr) == nil && strings.TrimSpace(titleStr) != "" {
			syncTitle = strings.TrimSpace(titleStr)
		}
	}
	nextVer, err := s.store.UpsertRowCellValueTx(ctx, tx, req.WorkspaceID, op.RowPageID, op.PropertyID, normVal, sortProj.SortText, sortProj.SortNum, sortProj.SortTS, op.ValueVersion, syncTitle, req.ActorID, now)
	if errors.Is(err, store.ErrConflict) {
		return AppliedOp{}, nil, nil, reject(op.OpID, op.RowPageID, "props_conflict", "row_value version mismatch", nil), ErrPropsConflict
	}
	if err != nil {
		return AppliedOp{}, nil, nil, nil, err
	}

	return AppliedOp{
		OpID:         op.OpID,
		BlockID:      op.RowPageID,
		BlockVersion: nextVer,
	}, nil, nil, nil, nil
}

func (s *Service) syncBlockIndexesTx(ctx context.Context, tx *sql.Tx, b store.Block, pageTitle string, oldMentions []string) ([]pendingMention, error) {
	if err := s.store.UpsertBlockFTSTx(ctx, tx, b.WorkspaceID, b.PageID, b.ID, pageTitle, b.PlainText); err != nil {
		return nil, err
	}
	links, mentions, err := block.ExtractLinksAndMentions(b.Type, json.RawMessage(b.Props))
	if err != nil {
		return nil, err
	}
	if err := s.store.ReplaceBlockPageLinksTx(ctx, tx, b.WorkspaceID, b.PageID, b.ID, links); err != nil {
		return nil, err
	}
	var added []pendingMention
	for _, uid := range mentions {
		if !slices.Contains(oldMentions, uid) {
			added = append(added, pendingMention{recipientID: uid, blockID: b.ID})
		}
	}
	return added, nil
}

func (s *Service) wouldCreateCycleTx(ctx context.Context, tx *sql.Tx, pageID, movingBlockID, targetParentID string) (bool, error) {
	return s.store.BlockWouldCreateCycleTx(ctx, tx, pageID, movingBlockID, targetParentID)
}

func (s *Service) maxSubtreeRelativeDepthTx(ctx context.Context, tx *sql.Tx, pageID, rootID string, rootDepth int) (int, error) {
	return s.store.BlockMaxSubtreeRelativeDepthTx(ctx, tx, pageID, rootID, rootDepth)
}

func (s *Service) shiftDescendantsDepthTx(ctx context.Context, tx *sql.Tx, pageID, rootID string, delta int, actorID string, now time.Time) error {
	return s.store.ShiftBlockDescendantsDepthTx(ctx, tx, pageID, rootID, delta, actorID, now)
}

func replaceBlockTextProps(blockType string, rawProps json.RawMessage, spans []block.Span) (json.RawMessage, error) {
	switch blockType {
	case block.TypeParagraph:
		var p block.ParagraphProps
		_ = json.Unmarshal(rawProps, &p)
		p.Text = spans
		return json.Marshal(p)
	case block.TypeHeading:
		var p block.HeadingProps
		_ = json.Unmarshal(rawProps, &p)
		p.Text = spans
		return json.Marshal(p)
	case block.TypeTodo:
		var p block.TodoProps
		_ = json.Unmarshal(rawProps, &p)
		p.Text = spans
		if len(p.Items) > 0 {
			p.Items[0].Text = spans
		}
		return json.Marshal(p)
	case block.TypeCallout:
		var p block.CalloutProps
		_ = json.Unmarshal(rawProps, &p)
		p.Text = spans
		return json.Marshal(p)
	case block.TypeToggle:
		var p block.ToggleProps
		_ = json.Unmarshal(rawProps, &p)
		p.Text = spans
		return json.Marshal(p)
	case block.TypeBlockquote:
		var p block.BlockquoteProps
		_ = json.Unmarshal(rawProps, &p)
		p.Text = spans
		return json.Marshal(p)
	default:
		return nil, fmt.Errorf("block type %q has no inline text field", blockType)
	}
}

func splitBlockProps(blockType string, rawProps json.RawMessage, offset int) (leftRaw json.RawMessage, rightType string, rightRaw json.RawMessage, err error) {
	if blockType == block.TypeCode {
		var p block.CodeProps
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, "", nil, err
		}
		leftStr, rightStr, err := splitStringAtUTF16(p.Code, offset)
		if err != nil {
			return nil, "", nil, err
		}
		p.Code = leftStr
		lRaw, _ := json.Marshal(p)
		rProps := block.CodeProps{Language: p.Language, Code: rightStr, PropsSchemaVersion: block.CurrentPropsSchemaVersion}
		rRaw, _ := json.Marshal(rProps)
		return lRaw, block.TypeCode, rRaw, nil
	}

	var spans []block.Span
	switch blockType {
	case block.TypeParagraph:
		var p block.ParagraphProps
		_ = json.Unmarshal(rawProps, &p)
		spans = p.Text
	case block.TypeHeading:
		var p block.HeadingProps
		_ = json.Unmarshal(rawProps, &p)
		spans = p.Text
	case block.TypeTodo:
		var p block.TodoProps
		_ = json.Unmarshal(rawProps, &p)
		spans = p.Text
	case block.TypeCallout:
		var p block.CalloutProps
		_ = json.Unmarshal(rawProps, &p)
		spans = p.Text
	case block.TypeToggle:
		var p block.ToggleProps
		_ = json.Unmarshal(rawProps, &p)
		spans = p.Text
	case block.TypeBlockquote:
		var p block.BlockquoteProps
		_ = json.Unmarshal(rawProps, &p)
		spans = p.Text
	default:
		return nil, "", nil, fmt.Errorf("block type %q cannot be split", blockType)
	}

	leftSpans, rightSpans, err := splitSpansAtUTF16(spans, offset)
	if err != nil {
		return nil, "", nil, err
	}
	lRaw, err := replaceBlockTextProps(blockType, rawProps, leftSpans)
	if err != nil {
		return nil, "", nil, err
	}

	switch blockType {
	case block.TypeTodo:
		rRaw, _ := json.Marshal(block.TodoProps{Checked: false, Text: rightSpans, PropsSchemaVersion: block.CurrentPropsSchemaVersion})
		return lRaw, block.TypeTodo, rRaw, nil
	case block.TypeCallout:
		var p block.CalloutProps
		_ = json.Unmarshal(rawProps, &p)
		rRaw, _ := json.Marshal(block.CalloutProps{Icon: p.Icon, Tone: p.Tone, Color: p.Color, BG: p.BG, Text: rightSpans, PropsSchemaVersion: block.CurrentPropsSchemaVersion})
		return lRaw, block.TypeCallout, rRaw, nil
	case block.TypeBlockquote:
		var p block.BlockquoteProps
		_ = json.Unmarshal(rawProps, &p)
		rRaw, _ := json.Marshal(block.BlockquoteProps{Color: p.Color, BG: p.BG, Text: rightSpans, PropsSchemaVersion: block.CurrentPropsSchemaVersion})
		return lRaw, block.TypeBlockquote, rRaw, nil
	default:
		rRaw, _ := json.Marshal(block.ParagraphProps{Text: rightSpans, PropsSchemaVersion: block.CurrentPropsSchemaVersion})
		return lRaw, block.TypeParagraph, rRaw, nil
	}
}

func mergeBlockProps(intoType string, intoProps json.RawMessage, srcType string, srcProps json.RawMessage) (json.RawMessage, error) {
	if intoType == block.TypeCode && srcType == block.TypeCode {
		var ip, sp block.CodeProps
		_ = json.Unmarshal(intoProps, &ip)
		_ = json.Unmarshal(srcProps, &sp)
		ip.Code += sp.Code
		return json.Marshal(ip)
	}
	if !block.CanConvert(srcType, intoType) {
		return nil, fmt.Errorf("cannot merge %s into %s", srcType, intoType)
	}
	intoSpans, err := extractBlockSpans(intoType, intoProps)
	if err != nil {
		return nil, err
	}
	srcSpans, err := extractBlockSpans(srcType, srcProps)
	if err != nil {
		return nil, err
	}
	combined := make([]block.Span, 0, len(intoSpans)+len(srcSpans))
	combined = append(combined, intoSpans...)
	combined = append(combined, srcSpans...)
	canon, err := block.CanonicalizeSpans(combined)
	if err != nil {
		return nil, err
	}
	return replaceBlockTextProps(intoType, intoProps, canon)
}

func extractBlockSpans(blockType string, rawProps json.RawMessage) ([]block.Span, error) {
	switch blockType {
	case block.TypeParagraph, block.TypeHeading, block.TypeTodo, block.TypeCallout, block.TypeToggle, block.TypeBlockquote:
		var p struct {
			Text []block.Span `json:"text"`
		}
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, err
		}
		return p.Text, nil
	case block.TypeBulletList, block.TypeNumberedList:
		var p struct {
			Items []block.ListItem `json:"items"`
		}
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, err
		}
		var out []block.Span
		for i, it := range p.Items {
			if i > 0 {
				out = append(out, block.Span{T: block.SpanText, V: "\n"})
			}
			out = append(out, it.Text...)
		}
		return out, nil
	case block.TypeCode:
		var p block.CodeProps
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, err
		}
		if p.Code == "" {
			return nil, nil
		}
		return []block.Span{{T: block.SpanText, V: p.Code}}, nil
	default:
		return nil, fmt.Errorf("block type %q has no mergeable text", blockType)
	}
}

func spanUTF16Len(s block.Span) int {
	if s.T == block.SpanMention || s.T == block.SpanMath {
		return 1
	}
	n := 0
	for _, r := range s.V {
		n += utf16.RuneLen(r)
	}
	return n
}

func splitSpansAtUTF16(spans []block.Span, offset int) ([]block.Span, []block.Span, error) {
	total := 0
	for _, s := range spans {
		total += spanUTF16Len(s)
	}
	if offset < 0 || offset > total {
		return nil, nil, fmt.Errorf("split offset %d out of range [0, %d]", offset, total)
	}
	if offset == 0 {
		return []block.Span{}, append([]block.Span(nil), spans...), nil
	}
	if offset == total {
		return append([]block.Span(nil), spans...), []block.Span{}, nil
	}

	var left, right []block.Span
	pos := 0
	splitDone := false
	for _, s := range spans {
		if splitDone {
			right = append(right, s)
			continue
		}
		slen := spanUTF16Len(s)
		if pos+slen <= offset {
			left = append(left, s)
			pos += slen
			if pos == offset {
				splitDone = true
			}
			continue
		}
		// Split occurs inside this span.
		if s.T == block.SpanMention {
			return nil, nil, errors.New("cannot split inside atomic mention span")
		}
		if s.T == block.SpanMath {
			return nil, nil, errors.New("cannot split inside atomic math span")
		}
		lStr, rStr, err := splitStringAtUTF16(s.V, offset-pos)
		if err != nil {
			return nil, nil, err
		}
		if lStr != "" {
			ls := s
			ls.V = lStr
			left = append(left, ls)
		}
		if rStr != "" {
			rs := s
			rs.V = rStr
			right = append(right, rs)
		}
		splitDone = true
	}
	canonLeft, err := block.CanonicalizeSpans(left)
	if err != nil {
		return nil, nil, err
	}
	canonRight, err := block.CanonicalizeSpans(right)
	if err != nil {
		return nil, nil, err
	}
	return canonLeft, canonRight, nil
}

func splitStringAtUTF16(s string, utf16Offset int) (string, string, error) {
	if utf16Offset < 0 {
		return "", "", errors.New("negative UTF-16 offset")
	}
	if utf16Offset == 0 {
		return "", s, nil
	}
	cur := 0
	for byteIdx, r := range s {
		if cur == utf16Offset {
			return s[:byteIdx], s[byteIdx:], nil
		}
		rl := utf16.RuneLen(r)
		if cur+rl > utf16Offset {
			return "", "", errors.New("split offset lands inside UTF-16 surrogate pair")
		}
		cur += rl
	}
	if cur == utf16Offset {
		return s, "", nil
	}
	return "", "", fmt.Errorf("split offset %d exceeds string length %d", utf16Offset, cur)
}

func (s *Service) softDeleteDroppedFilesTx(ctx context.Context, tx *sql.Tx, workspaceID string, oldIDs, newIDs []string, now time.Time) error {
	if len(oldIDs) == 0 {
		return nil
	}
	kept := make(map[string]bool, len(newIDs))
	for _, id := range newIDs {
		kept[id] = true
	}
	for _, id := range oldIDs {
		if !kept[id] {
			if err := s.softDeleteUnreferencedFileTx(ctx, tx, workspaceID, id, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) softDeleteUnreferencedFileTx(ctx context.Context, tx *sql.Tx, workspaceID, fileID string, now time.Time) error {
	return s.store.SoftDeleteUnreferencedFileTx(ctx, tx, workspaceID, fileID, now)
}
