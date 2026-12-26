package dbview

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

// Service coordinates collection schemas, typed cell validation, row projections, templates, CSV, and My Tasks.
type Service struct {
	store *store.Store
	Now   func() time.Time
}

// NewService constructs a dbview Service backed by store.
func NewService(st *store.Store) *Service {
	return &Service{
		store: st,
		Now:   func() time.Time { return time.Now().UTC() },
	}
}

var ErrDuplicateProperty = errors.New("a property with this name already exists")

func (s *Service) nowUTC() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func mapStoreErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if errors.Is(err, store.ErrDuplicateProperty) {
		return ErrDuplicateProperty
	}
	if errors.Is(err, store.ErrConflict) {
		return ErrConflict
	}
	if errors.Is(err, store.ErrInvalidPropertyType) {
		return ErrInvalidPropertyType
	}
	return err
}

func (s *Service) CreateCollection(ctx context.Context, in store.CreateCollectionInput) (store.Collection, store.Page, error) {
	c, p, err := s.store.CreateCollection(ctx, in)
	return c, p, mapStoreErr(err)
}

func (s *Service) GetCollection(ctx context.Context, wsID, collectionID string) (store.Collection, error) {
	c, err := s.store.GetCollectionByID(ctx, wsID, collectionID)
	return c, mapStoreErr(err)
}

func (s *Service) GetCollectionByPageID(ctx context.Context, wsID, pageID string) (store.Collection, error) {
	c, err := s.store.GetCollectionByPageID(ctx, wsID, pageID)
	return c, mapStoreErr(err)
}

func (s *Service) GetCollectionBySlug(ctx context.Context, wsID, slug string) (store.Collection, store.Page, error) {
	c, p, err := s.store.GetCollectionBySlug(ctx, wsID, slug)
	return c, p, mapStoreErr(err)
}

// CreateRowInput defines inputs for creating a collection row with validated initial property values.
type CreateRowInput struct {
	WorkspaceID        string
	CollectionID       string
	Title              string
	ActorID            string
	InitialValues      map[string]json.RawMessage
	TemplateID         string
	UseDefaultTemplate bool
}

type templateBlockSpec struct {
	Type  string          `json:"type"`
	Props json.RawMessage `json:"props"`
	Depth int             `json:"depth"`
	Text  string          `json:"text"`
}

type validatedTemplateBlock struct {
	blockType string
	depth     int
	props     string
	plainText string
}

func parseAndValidateTemplateBlocks(blocksJSON string) ([]validatedTemplateBlock, error) {
	trimmed := strings.TrimSpace(blocksJSON)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return nil, nil
	}
	var specs []templateBlockSpec
	if err := json.Unmarshal([]byte(trimmed), &specs); err != nil {
		return nil, fmt.Errorf("%w: invalid blocks_json: %v", ErrInvalidView, err)
	}
	out := make([]validatedTemplateBlock, 0, len(specs))
	for i, sp := range specs {
		bt := strings.TrimSpace(sp.Type)
		if bt == "" {
			return nil, fmt.Errorf("%w: template block %d missing type", ErrInvalidView, i)
		}
		rawProps := sp.Props
		if len(bytes.TrimSpace(rawProps)) == 0 {
			if strings.TrimSpace(sp.Text) != "" {
				if bt == block.TypeHeading {
					rawProps, _ = json.Marshal(map[string]any{
						"level": 2,
						"text":  []map[string]any{{"t": "text", "v": sp.Text}},
					})
				} else {
					rawProps, _ = json.Marshal(map[string]any{
						"text": []map[string]any{{"t": "text", "v": sp.Text}},
					})
				}
			} else {
				rawProps = json.RawMessage(`{}`)
			}
		}
		norm, plain, err := block.Validate(bt, rawProps)
		if err != nil {
			return nil, fmt.Errorf("%w: template block %d invalid: %v", ErrInvalidView, i, err)
		}
		depth := sp.Depth
		if depth < 0 {
			depth = 0
		}
		if depth > 5 {
			depth = 5
		}
		out = append(out, validatedTemplateBlock{
			blockType: bt,
			depth:     depth,
			props:     string(norm),
			plainText: plain,
		})
	}
	return out, nil
}

// CreateRow validates all initial values (merging any selected/default template) and creates a row with sequential prefix-### ID.
func (s *Service) CreateRow(ctx context.Context, in CreateRowInput) (store.CollectionRow, error) {
	props, err := s.store.ListProperties(ctx, in.WorkspaceID, in.CollectionID)
	if err != nil {
		return store.CollectionRow{}, mapStoreErr(err)
	}
	propByID := make(map[string]store.Property, len(props))
	propByName := make(map[string]store.Property, len(props))
	for _, p := range props {
		propByID[p.ID] = p
		propByName[strings.ToLower(p.Name)] = p
	}

	var starterBlocks []validatedTemplateBlock
	mergedValues := make(map[string]json.RawMessage, len(in.InitialValues))

	var tpl *store.CollectionTemplate
	if strings.TrimSpace(in.TemplateID) != "" {
		loaded, terr := s.store.GetCollectionTemplateByID(ctx, in.WorkspaceID, strings.TrimSpace(in.TemplateID))
		if terr != nil {
			return store.CollectionRow{}, mapStoreErr(terr)
		}
		if loaded.CollectionID != in.CollectionID {
			return store.CollectionRow{}, ErrNotFound
		}
		tpl = &loaded
	} else if in.UseDefaultTemplate {
		loaded, terr := s.store.GetDefaultCollectionTemplate(ctx, in.WorkspaceID, in.CollectionID)
		if terr != nil && !errors.Is(terr, store.ErrNotFound) {
			return store.CollectionRow{}, mapStoreErr(terr)
		}
		if terr == nil {
			tpl = &loaded
		}
	}

	if tpl != nil {
		var errBlocks error
		starterBlocks, errBlocks = parseAndValidateTemplateBlocks(tpl.BlocksJSON)
		if errBlocks != nil {
			return store.CollectionRow{}, errBlocks
		}
		if strings.TrimSpace(tpl.DefaultValues) != "" && tpl.DefaultValues != "{}" {
			var defMap map[string]json.RawMessage
			if uerr := json.Unmarshal([]byte(tpl.DefaultValues), &defMap); uerr != nil {
				return store.CollectionRow{}, fmt.Errorf("%w: invalid template default_values: %v", ErrInvalidView, uerr)
			}
			for key, val := range defMap {
				p, ok := propByID[key]
				if !ok {
					p, ok = propByName[strings.ToLower(strings.TrimSpace(key))]
				}
				if !ok || IsReadOnlyPropertyType(p.Type) {
					continue
				}
				mergedValues[p.ID] = val
			}
		}
	}

	for pid, raw := range in.InitialValues {
		mergedValues[pid] = raw
	}

	normalized := make(map[string]string, len(mergedValues))
	for pid, raw := range mergedValues {
		prop, ok := propByID[pid]
		if !ok {
			return store.CollectionRow{}, fmt.Errorf("%w: unknown property %q", ErrNotFound, pid)
		}
		norm, _, verr := ValidateCellValue(prop, raw)
		if verr != nil {
			return store.CollectionRow{}, verr
		}
		normalized[pid] = norm
		if prop.Type == PropTitle && strings.TrimSpace(in.Title) == "" {
			var titleStr string
			if json.Unmarshal([]byte(norm), &titleStr) == nil && strings.TrimSpace(titleStr) != "" {
				in.Title = titleStr
			}
		}
	}

	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = "Untitled"
	}

	now := s.nowUTC()
	row, err := s.store.CreateCollectionRow(ctx, in.WorkspaceID, in.CollectionID, title, in.ActorID, normalized, now)
	if err != nil {
		return store.CollectionRow{}, mapStoreErr(err)
	}

	if len(starterBlocks) > 0 {
		if berr := s.store.WithTx(ctx, func(tx *sql.Tx) error {
			lastKey := ""
			for _, sb := range starterBlocks {
				okKey, kerr := block.KeyBetween(lastKey, "")
				if kerr != nil {
					return kerr
				}
				lastKey = okKey
				blk := store.Block{
					ID:          ids.New(),
					WorkspaceID: in.WorkspaceID,
					PageID:      row.Page.ID,
					Depth:       sb.depth,
					OrderKey:    okKey,
					Type:        sb.blockType,
					Props:       sb.props,
					PlainText:   sb.plainText,
					Version:     1,
					CreatedBy:   in.ActorID,
					UpdatedBy:   in.ActorID,
					CreatedAt:   now,
					UpdatedAt:   now,
				}
				if _, ierr := s.store.InsertBlockTx(ctx, tx, blk); ierr != nil {
					return ierr
				}
				if ferr := s.store.UpsertBlockFTSTx(ctx, tx, in.WorkspaceID, row.Page.ID, blk.ID, row.Page.Title, sb.plainText); ferr != nil {
					return ferr
				}
			}
			return nil
		}); berr != nil {
			return store.CollectionRow{}, mapStoreErr(berr)
		}
	}

	return row, nil
}

// CellPatch represents a validated cell update with optional per-property version expectation.
type CellPatch struct {
	PropertyID      string          `json:"property_id"`
	Value           json.RawMessage `json:"value"`
	ExpectedVersion *int64          `json:"version,omitempty"`
}

// SetRowValuesInput updates one or more cells on a row page.
type SetRowValuesInput struct {
	WorkspaceID string
	RowPageID   string
	ActorID     string
	Patches     []CellPatch
}

// SetRowValues validates every patch at the type boundary (rejecting read-only computed properties)
// and persists them atomically with per-property version checks.
func (s *Service) SetRowValues(ctx context.Context, in SetRowValuesInput) (int64, map[string]store.RowCellValue, error) {
	if len(in.Patches) == 0 {
		return 0, nil, fmt.Errorf("%w: at least one patch is required", ErrInvalidCellValue)
	}
	rowPage, err := s.store.GetPageByID(ctx, in.WorkspaceID, in.RowPageID)
	if err != nil {
		return 0, nil, mapStoreErr(err)
	}
	if rowPage.Kind != "row" || rowPage.CollectionID == nil || rowPage.DeletedAt != nil {
		return 0, nil, ErrNotFound
	}

	props, err := s.store.ListProperties(ctx, in.WorkspaceID, *rowPage.CollectionID)
	if err != nil {
		return 0, nil, mapStoreErr(err)
	}
	propByID := make(map[string]store.Property, len(props))
	for _, p := range props {
		propByID[p.ID] = p
	}

	storePatches := make([]store.RowValuePatch, len(in.Patches))
	for i, cp := range in.Patches {
		prop, ok := propByID[cp.PropertyID]
		if !ok {
			return 0, nil, fmt.Errorf("%w: unknown property %q", ErrNotFound, cp.PropertyID)
		}
		norm, _, verr := ValidateCellValue(prop, cp.Value)
		if verr != nil {
			return 0, nil, verr
		}
		storePatches[i] = store.RowValuePatch{
			PropertyID:      cp.PropertyID,
			Value:           norm,
			ExpectedVersion: cp.ExpectedVersion,
		}
	}

	ver, cells, err := s.store.SetRowValues(ctx, in.WorkspaceID, in.RowPageID, in.ActorID, storePatches, s.nowUTC())
	return ver, cells, mapStoreErr(err)
}

func (s *Service) ListProperties(ctx context.Context, wsID, collectionID string) ([]store.Property, error) {
	props, err := s.store.ListProperties(ctx, wsID, collectionID)
	return props, mapStoreErr(err)
}

func checkFormulaCycles(props []store.Property, propID, propName, expr string) error {
	ast, err := ParseFormula(expr)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPropertyConfig, err)
	}
	targetLower := strings.ToLower(strings.TrimSpace(propName))
	for _, ref := range ast.PropRefs {
		if strings.ToLower(strings.TrimSpace(ref)) == targetLower {
			return fmt.Errorf("%w: formula cannot reference itself (%q)", ErrInvalidPropertyConfig, propName)
		}
	}
	refsByName := make(map[string][]string, len(props)+1)
	for _, p := range props {
		if p.ID == propID || p.Type != PropFormula {
			continue
		}
		cfg, cerr := ParsePropertyConfig(p.Config)
		if cerr != nil || strings.TrimSpace(cfg.Expression) == "" {
			continue
		}
		if past, perr := ParseFormula(cfg.Expression); perr == nil {
			refsByName[strings.ToLower(strings.TrimSpace(p.Name))] = past.PropRefs
		}
	}
	refsByName[targetLower] = ast.PropRefs

	visiting := map[string]bool{targetLower: true}
	var dfs func(refs []string) error
	dfs = func(refs []string) error {
		for _, r := range refs {
			rl := strings.ToLower(strings.TrimSpace(r))
			if rl == "" {
				continue
			}
			if visiting[rl] {
				return fmt.Errorf("%w: circular formula reference via %q", ErrInvalidPropertyConfig, r)
			}
			nextRefs, isFormula := refsByName[rl]
			if !isFormula {
				continue
			}
			visiting[rl] = true
			if err := dfs(nextRefs); err != nil {
				return err
			}
			delete(visiting, rl)
		}
		return nil
	}
	return dfs(ast.PropRefs)
}

func uniqueReverseRelationName(existing []store.Property, baseName, fwdPropName string) string {
	taken := make(map[string]bool, len(existing))
	for _, p := range existing {
		taken[strings.ToLower(strings.TrimSpace(p.Name))] = true
	}
	candidates := []string{
		strings.TrimSpace(baseName),
		strings.TrimSpace(baseName) + " (" + strings.TrimSpace(fwdPropName) + ")",
	}
	for _, cand := range candidates {
		if cand != "" && !taken[strings.ToLower(cand)] {
			return cand
		}
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s %d", strings.TrimSpace(baseName), i)
		if !taken[strings.ToLower(cand)] {
			return cand
		}
	}
}

func (s *Service) CreateProperty(ctx context.Context, wsID, collectionID, name, propType, configJSON string) (store.Property, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return store.Property{}, fmt.Errorf("%w: property name is required", ErrInvalidPropertyConfig)
	}
	if len([]rune(trimmed)) > 120 {
		return store.Property{}, fmt.Errorf("%w: property name exceeds 120 characters", ErrInvalidPropertyConfig)
	}
	if !IsValidPropertyType(propType) {
		return store.Property{}, fmt.Errorf("%w: %q", ErrInvalidPropertyType, propType)
	}
	cfg, err := ParsePropertyConfig(configJSON)
	if err != nil {
		return store.Property{}, err
	}
	if err := ValidatePropertyConfig(propType, cfg); err != nil {
		return store.Property{}, err
	}

	existingProps, err := s.store.ListProperties(ctx, wsID, collectionID)
	if err != nil {
		return store.Property{}, mapStoreErr(err)
	}

	switch propType {
	case PropFormula:
		if err := checkFormulaCycles(existingProps, "", trimmed, cfg.Expression); err != nil {
			return store.Property{}, err
		}
	case PropRollup:
		if cfg.RelationPropertyID != "" {
			foundRel := false
			for _, ep := range existingProps {
				if ep.ID == cfg.RelationPropertyID && ep.Type == PropRelation {
					foundRel = true
					break
				}
			}
			if !foundRel {
				return store.Property{}, fmt.Errorf("%w: rollup relation_property_id %q not found", ErrInvalidPropertyConfig, cfg.RelationPropertyID)
			}
		}
		if cfg.Aggregation == "" {
			cfg.Aggregation = "count"
		}
	case PropRelation:
		if _, cerr := s.store.GetCollectionByID(ctx, wsID, cfg.TargetCollectionID); cerr != nil {
			if errors.Is(cerr, store.ErrNotFound) {
				return store.Property{}, fmt.Errorf("%w: target collection not found", ErrNotFound)
			}
			return store.Property{}, mapStoreErr(cerr)
		}
	}

	normCfgBytes, _ := json.Marshal(cfg)
	normCfgJSON := string(normCfgBytes)
	if strings.TrimSpace(configJSON) == "" || strings.TrimSpace(configJSON) == "{}" {
		if normCfgJSON == "{}" {
			normCfgJSON = "{}"
		}
	}

	p, err := s.store.CreateProperty(ctx, wsID, collectionID, trimmed, propType, normCfgJSON)
	if err != nil {
		return store.Property{}, mapStoreErr(err)
	}

	if propType == PropRelation && cfg.TwoWay && cfg.SyncedPropertyID == "" {
		srcColl, serr := s.store.GetCollectionByID(ctx, wsID, collectionID)
		if serr != nil {
			return p, mapStoreErr(serr)
		}
		targetProps, terr := s.store.ListProperties(ctx, wsID, cfg.TargetCollectionID)
		if terr != nil {
			return p, mapStoreErr(terr)
		}
		revName := uniqueReverseRelationName(targetProps, srcColl.Name, trimmed)
		if cfg.TargetCollectionID == collectionID {
			revName = uniqueReverseRelationName(append(targetProps, p), trimmed+" (Reverse)", trimmed)
		}
		revCfg := PropertyConfig{
			TargetCollectionID: collectionID,
			TwoWay:             true,
			SyncedPropertyID:   p.ID,
			RelationLimit:      cfg.RelationLimit,
		}
		revCfgBytes, _ := json.Marshal(revCfg)
		revProp, rerr := s.store.CreateProperty(ctx, wsID, cfg.TargetCollectionID, revName, PropRelation, string(revCfgBytes))
		if rerr != nil {
			return store.Property{}, mapStoreErr(rerr)
		}
		cfg.SyncedPropertyID = revProp.ID
		fwdCfgBytes, _ := json.Marshal(cfg)
		updatedFwd, uerr := s.store.UpdateProperty(ctx, wsID, p.ID, "", string(fwdCfgBytes), "")
		if uerr != nil {
			return store.Property{}, mapStoreErr(uerr)
		}
		p = updatedFwd
	}

	return p, nil
}

// UpdatePropertyInput describes changes to a property schema.
type UpdatePropertyInput struct {
	WorkspaceID  string
	PropertyID   string
	Name         string
	ConfigJSON   string
	Position     string
	NewType      string
	ConfirmLossy bool
}

// PropertyUpdateResult returns the updated property, type-conversion impact metadata, and rewritten formula count.
type PropertyUpdateResult struct {
	Property        store.Property
	Impact          TypeChangeImpact
	UpdatedFormulas int
}

// PropertyDependencyFormula identifies a sibling formula referencing a property.
type PropertyDependencyFormula struct {
	PropertyID   string `json:"property_id"`
	PropertyName string `json:"property_name"`
}

// PropertyDependencyRollup identifies a rollup referencing a property.
type PropertyDependencyRollup struct {
	CollectionID string `json:"collection_id,omitempty"`
	PropertyID   string `json:"property_id"`
	PropertyName string `json:"property_name"`
	Role         string `json:"role"` // "relation" | "target"
}

// PropertyDependencyRelation identifies a synced two-way relation property.
type PropertyDependencyRelation struct {
	CollectionID string `json:"collection_id"`
	PropertyID   string `json:"property_id"`
	PropertyName string `json:"property_name"`
}

// PropertyDependencyView identifies a view referencing a property.
type PropertyDependencyView struct {
	ViewID   string   `json:"view_id"`
	ViewName string   `json:"view_name"`
	Usages   []string `json:"usages"`
}

// PropertyDependencyTemplate identifies a collection template defaulting a property.
type PropertyDependencyTemplate struct {
	TemplateID   string `json:"template_id"`
	TemplateName string `json:"template_name"`
}

// PropertyDependencies summarizes all formulas, rollups, relations, views, and templates referencing a property.
type PropertyDependencies struct {
	PropertyID   string                       `json:"property_id"`
	PropertyName string                       `json:"property_name"`
	Formulas     []PropertyDependencyFormula  `json:"formulas,omitempty"`
	Rollups      []PropertyDependencyRollup   `json:"rollups,omitempty"`
	Relations    []PropertyDependencyRelation `json:"relations,omitempty"`
	Views        []PropertyDependencyView     `json:"views,omitempty"`
	Templates    []PropertyDependencyTemplate `json:"templates,omitempty"`
	HasImpact    bool                         `json:"has_impact"`
}

func filterGroupContainsProp(fg *FilterGroup, propID string) bool {
	if fg == nil {
		return false
	}
	for _, n := range fg.Rules {
		if n.Rule != nil && n.Rule.PropertyID == propID {
			return true
		}
		if n.Group != nil && filterGroupContainsProp(n.Group, propID) {
			return true
		}
	}
	return false
}

// InspectPropertyDependencies returns formulas, rollups, two-way relations, views, and templates referencing propertyID.
func (s *Service) InspectPropertyDependencies(ctx context.Context, wsID, collectionID, propertyID string) (PropertyDependencies, error) {
	if _, err := s.store.GetCollectionByID(ctx, wsID, collectionID); err != nil {
		return PropertyDependencies{}, mapStoreErr(err)
	}
	props, err := s.store.ListProperties(ctx, wsID, collectionID)
	if err != nil {
		return PropertyDependencies{}, mapStoreErr(err)
	}
	var target *store.Property
	propByID := make(map[string]store.Property, len(props))
	for i := range props {
		propByID[props[i].ID] = props[i]
		if props[i].ID == propertyID {
			target = &props[i]
		}
	}
	if target == nil {
		return PropertyDependencies{}, ErrNotFound
	}

	out := PropertyDependencies{
		PropertyID:   target.ID,
		PropertyName: target.Name,
	}
	targetCfg, _ := ParsePropertyConfig(target.Config)

	for _, p := range props {
		if p.ID == target.ID {
			continue
		}
		cfg, perr := ParsePropertyConfig(p.Config)
		if perr != nil {
			continue
		}
		if p.Type == PropFormula && strings.TrimSpace(cfg.Expression) != "" {
			if ast, ferr := ParseFormula(cfg.Expression); ferr == nil {
				for _, ref := range ast.PropRefs {
					if strings.EqualFold(strings.TrimSpace(ref), strings.TrimSpace(target.Name)) {
						out.Formulas = append(out.Formulas, PropertyDependencyFormula{
							PropertyID:   p.ID,
							PropertyName: p.Name,
						})
						break
					}
				}
			}
		} else if p.Type == PropRollup {
			if cfg.RelationPropertyID == target.ID {
				out.Rollups = append(out.Rollups, PropertyDependencyRollup{
					CollectionID: collectionID,
					PropertyID:   p.ID,
					PropertyName: p.Name,
					Role:         "relation",
				})
			} else if cfg.TargetPropertyID == target.ID {
				if relProp, ok := propByID[cfg.RelationPropertyID]; ok {
					if relCfg, rerr := ParsePropertyConfig(relProp.Config); rerr == nil && relCfg.TargetCollectionID == collectionID {
						out.Rollups = append(out.Rollups, PropertyDependencyRollup{
							CollectionID: collectionID,
							PropertyID:   p.ID,
							PropertyName: p.Name,
							Role:         "target",
						})
					}
				}
			}
		}
	}

	if allColls, cerr := s.store.ListCollections(ctx, wsID); cerr == nil {
		for _, c := range allColls {
			if c.ID == collectionID {
				continue
			}
			cProps, lerr := s.store.ListProperties(ctx, wsID, c.ID)
			if lerr != nil {
				continue
			}
			cPropMap := make(map[string]store.Property, len(cProps))
			for _, cp := range cProps {
				cPropMap[cp.ID] = cp
			}
			for _, cp := range cProps {
				cfg, perr := ParsePropertyConfig(cp.Config)
				if perr != nil {
					continue
				}
				if cp.Type == PropRelation && (cfg.SyncedPropertyID == target.ID || (target.Type == PropRelation && targetCfg.TwoWay && targetCfg.SyncedPropertyID == cp.ID)) {
					out.Relations = append(out.Relations, PropertyDependencyRelation{
						CollectionID: c.ID,
						PropertyID:   cp.ID,
						PropertyName: cp.Name,
					})
				} else if cp.Type == PropRollup && cfg.TargetPropertyID == target.ID {
					if relProp, ok := cPropMap[cfg.RelationPropertyID]; ok {
						if relCfg, rerr := ParsePropertyConfig(relProp.Config); rerr == nil && relCfg.TargetCollectionID == collectionID {
							out.Rollups = append(out.Rollups, PropertyDependencyRollup{
								CollectionID: c.ID,
								PropertyID:   cp.ID,
								PropertyName: cp.Name,
								Role:         "target",
							})
						}
					}
				}
			}
		}
	}

	if target.Type == PropRelation && targetCfg.TwoWay && targetCfg.SyncedPropertyID != "" && targetCfg.TargetCollectionID == collectionID {
		if sp, ok := propByID[targetCfg.SyncedPropertyID]; ok {
			out.Relations = append(out.Relations, PropertyDependencyRelation{
				CollectionID: collectionID,
				PropertyID:   sp.ID,
				PropertyName: sp.Name,
			})
		}
	}

	if views, verr := s.store.ListViews(ctx, wsID, collectionID); verr == nil {
		for _, v := range views {
			var usages []string
			if fg, ferr := parseViewFilterGroup(v.Filters); ferr == nil && filterGroupContainsProp(fg, target.ID) {
				usages = append(usages, "filter")
			}
			var sortRules []SortRule
			if json.Unmarshal([]byte(v.Sorts), &sortRules) == nil {
				for _, sr := range sortRules {
					if sr.PropertyID == target.ID {
						usages = append(usages, "sort")
						break
					}
				}
			}
			if v.GroupByPropertyID != nil && *v.GroupByPropertyID == target.ID {
				usages = append(usages, "group_by")
			}
			if v.CoverPropertyID != nil && *v.CoverPropertyID == target.ID {
				usages = append(usages, "cover")
			}
			var aggs map[string]string
			if json.Unmarshal([]byte(v.Aggregations), &aggs) == nil {
				if fn := strings.TrimSpace(aggs[target.ID]); fn != "" && fn != "none" {
					usages = append(usages, "aggregation")
				}
			}
			var vOpts map[string]any
			if json.Unmarshal([]byte(v.ViewOptions), &vOpts) == nil {
				if dp, _ := vOpts["date_property_id"].(string); dp == target.ID {
					usages = append(usages, "date")
				}
				if cs, _ := vOpts["cover_source"].(string); cs == target.ID {
					usages = append(usages, "cover")
				}
			}
			if len(usages) > 0 {
				out.Views = append(out.Views, PropertyDependencyView{
					ViewID:   v.ID,
					ViewName: v.Name,
					Usages:   usages,
				})
			}
		}
	}

	if tpls, terr := s.store.ListCollectionTemplates(ctx, wsID, collectionID); terr == nil {
		for _, tpl := range tpls {
			var defMap map[string]json.RawMessage
			if json.Unmarshal([]byte(tpl.DefaultValues), &defMap) != nil || len(defMap) == 0 {
				continue
			}
			matched := false
			if _, ok := defMap[target.ID]; ok {
				matched = true
			} else {
				for k := range defMap {
					if strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(target.Name)) {
						matched = true
						break
					}
				}
			}
			if matched {
				out.Templates = append(out.Templates, PropertyDependencyTemplate{
					TemplateID:   tpl.ID,
					TemplateName: tpl.Name,
				})
			}
		}
	}

	out.HasImpact = len(out.Formulas)+len(out.Rollups)+len(out.Relations)+len(out.Views)+len(out.Templates) > 0
	return out, nil
}

// UpdateProperty atomically validates config, rewrites sibling formula references on rename,
// and optionally converts property type + re-projects row_values in a single transaction (FR-050).
func (s *Service) UpdateProperty(ctx context.Context, in UpdatePropertyInput) (PropertyUpdateResult, error) {
	if strings.TrimSpace(in.Name) != "" && len([]rune(strings.TrimSpace(in.Name))) > 120 {
		return PropertyUpdateResult{}, fmt.Errorf("%w: property name exceeds 120 characters", ErrInvalidPropertyConfig)
	}

	now := s.nowUTC()
	var updated store.Property
	impact := TypeChangeImpact{Allowed: true, Lossy: false}
	updatedFormulas := 0

	err := s.store.WithTx(ctx, func(tx *sql.Tx) error {
		curProp, err := s.store.GetPropertyTx(ctx, tx, in.WorkspaceID, in.PropertyID)
		if err != nil {
			return err
		}

		targetType := curProp.Type
		if in.NewType != "" && in.NewType != curProp.Type {
			var terr error
			impact, terr = CheckPropertyTypeChange(curProp.Type, in.NewType)
			if terr != nil {
				return terr
			}
			if impact.Lossy && !in.ConfirmLossy {
				return fmt.Errorf("%w: %s", ErrLossyTypeChange, impact.Warning)
			}
			targetType = in.NewType
		}

		targetName := curProp.Name
		if strings.TrimSpace(in.Name) != "" {
			targetName = strings.TrimSpace(in.Name)
		}

		props, err := s.store.ListPropertiesTx(ctx, tx, in.WorkspaceID, curProp.CollectionID)
		if err != nil {
			return err
		}

		cfgStr := in.ConfigJSON
		if strings.TrimSpace(cfgStr) != "" {
			cfg, perr := ParsePropertyConfig(cfgStr)
			if perr != nil {
				return perr
			}
			if verr := ValidatePropertyConfig(targetType, cfg); verr != nil {
				return verr
			}
			if targetType == PropFormula {
				if cerr := checkFormulaCycles(props, curProp.ID, targetName, cfg.Expression); cerr != nil {
					return cerr
				}
			} else if targetType == PropRelation {
				if _, cerr := s.store.GetCollectionByID(ctx, in.WorkspaceID, cfg.TargetCollectionID); cerr != nil {
					return cerr
				}
			}
			normB, _ := json.Marshal(cfg)
			cfgStr = string(normB)
		}

		updated, err = s.store.UpdatePropertyTx(ctx, tx, in.WorkspaceID, in.PropertyID, in.Name, cfgStr, in.Position, now)
		if err != nil {
			return err
		}

		if in.NewType != "" && in.NewType != curProp.Type {
			if err := s.store.UpdatePropertyTypeTx(ctx, tx, in.WorkspaceID, updated.CollectionID, in.PropertyID, in.NewType, now); err != nil {
				return err
			}
			updated.Type = in.NewType
		}

		if targetName != curProp.Name {
			for _, p := range props {
				if p.ID == curProp.ID || p.Type != PropFormula {
					continue
				}
				pcfg, perr := ParsePropertyConfig(p.Config)
				if perr != nil || strings.TrimSpace(pcfg.Expression) == "" {
					continue
				}
				if nextExpr, changed := RenameFormulaPropertyRefs(pcfg.Expression, curProp.Name, targetName); changed {
					pcfg.Expression = nextExpr
					nb, _ := json.Marshal(pcfg)
					if _, uerr := s.store.UpdatePropertyTx(ctx, tx, in.WorkspaceID, p.ID, "", string(nb), "", now); uerr != nil {
						return uerr
					}
					updatedFormulas++
				}
			}
		}

		return nil
	})
	if err != nil {
		return PropertyUpdateResult{Impact: impact}, mapStoreErr(err)
	}

	return PropertyUpdateResult{Property: updated, Impact: impact, UpdatedFormulas: updatedFormulas}, nil
}

func (s *Service) DeleteProperty(ctx context.Context, wsID, propertyID string) error {
	return mapStoreErr(s.store.DeletePropertySoft(ctx, wsID, propertyID, s.nowUTC()))
}

func (s *Service) ListViews(ctx context.Context, wsID, collectionID string) ([]store.View, error) {
	views, err := s.store.ListViews(ctx, wsID, collectionID)
	return views, mapStoreErr(err)
}

func (s *Service) CreateView(ctx context.Context, wsID, collectionID, name, kind, createdBy string) (store.View, error) {
	if !IsValidViewKind(kind) {
		return store.View{}, fmt.Errorf("%w: unsupported view kind %q", ErrInvalidView, kind)
	}
	v, err := s.store.CreateView(ctx, wsID, collectionID, name, kind, createdBy)
	return v, mapStoreErr(err)
}

// UpdateViewConfig validates JSON fields on view_config and persists the update.
func (s *Service) UpdateViewConfig(ctx context.Context, wsID, viewID string, in store.UpdateViewConfigInput) (store.View, error) {
	if in.Filters != nil {
		if _, err := parseViewFilterGroup(*in.Filters); err != nil {
			return store.View{}, err
		}
	}
	if in.Sorts != nil {
		if !json.Valid([]byte(*in.Sorts)) {
			return store.View{}, fmt.Errorf("%w: invalid sorts JSON", ErrInvalidView)
		}
		var sortRules []SortRule
		if err := json.Unmarshal([]byte(*in.Sorts), &sortRules); err != nil {
			return store.View{}, fmt.Errorf("%w: sorts must be a JSON array", ErrInvalidView)
		}
		if len(sortRules) > 5 {
			return store.View{}, fmt.Errorf("%w: sorts exceeds maximum of 5 keys", ErrInvalidView)
		}
	}
	if in.VisiblePropertyIDs != nil && !json.Valid([]byte(*in.VisiblePropertyIDs)) {
		return store.View{}, fmt.Errorf("%w: invalid visible_property_ids JSON", ErrInvalidView)
	}
	if in.Aggregations != nil {
		raw := strings.TrimSpace(*in.Aggregations)
		if raw != "" {
			var aggs map[string]string
			if err := json.Unmarshal([]byte(raw), &aggs); err != nil {
				return store.View{}, fmt.Errorf("%w: invalid aggregations JSON", ErrInvalidView)
			}
			for _, fn := range aggs {
				normFn := strings.ToLower(strings.TrimSpace(fn))
				if normFn != "" && !validViewAggregations[normFn] {
					return store.View{}, fmt.Errorf("%w: unsupported aggregation %q", ErrInvalidView, fn)
				}
			}
		}
	}
	if in.ViewOptions != nil {
		raw := strings.TrimSpace(*in.ViewOptions)
		if raw != "" {
			var opts map[string]any
			if err := json.Unmarshal([]byte(raw), &opts); err != nil {
				return store.View{}, fmt.Errorf("%w: invalid view_options JSON", ErrInvalidView)
			}
		}
	}
	if in.RowHeight != nil && *in.RowHeight != "" && *in.RowHeight != "compact" && *in.RowHeight != "comfortable" {
		return store.View{}, fmt.Errorf("%w: invalid row_height %q", ErrInvalidView, *in.RowHeight)
	}
	v, err := s.store.UpdateViewConfig(ctx, wsID, viewID, in, s.nowUTC())
	return v, mapStoreErr(err)
}

// FilterRule represents a saved view_config filter predicate.
type FilterRule struct {
	PropertyID string   `json:"property_id"`
	Op         string   `json:"op"` // "eq"|"neq"|"contains"|"not_contains"|"is_empty"|"is_not_empty"|"gt"|"gte"|"lt"|"lte"
	Value      string   `json:"value"`
	Values     []string `json:"values,omitempty"`
}

// FilterNode holds either a leaf rule or a nested filter group.
type FilterNode struct {
	Rule  *FilterRule  `json:"rule,omitempty"`
	Group *FilterGroup `json:"group,omitempty"`
}

// FilterGroup combines rules or nested groups with "and" or "or" (max depth 3).
type FilterGroup struct {
	Op    string       `json:"op"`
	Rules []FilterNode `json:"rules"`
}

// SortRule represents a saved view_config sort rule.
type SortRule struct {
	PropertyID string `json:"property_id"`
	Dir        string `json:"dir"` // "asc" | "desc"
}

// AggregationResult holds a computed footer aggregation value for one property column.
type AggregationResult struct {
	Fn      string   `json:"fn"`
	Value   *float64 `json:"value,omitempty"`
	Display string   `json:"display"`
}

// ProjectViewInput configures a collection view projection.
type ProjectViewInput struct {
	WorkspaceID  string
	CollectionID string
	ViewID       string // optional; overrides ViewSlug
	ViewSlug     string // optional; defaults to first view (usually "table")
	QuickFilter  string // "all" | "active" | "done"
	SortBy       string // "id" | "status" | "priority" | <property_id>
	SortDir      string // "asc" | "desc"
	Limit        int
	Cursor       string
	SearchQuery  string // optional case-insensitive substring filter
	ViewerUserID string
	Now          time.Time
	CanViewRow   func(rowPage store.Page) bool
}

// ProjectedCell represents one formatted cell within a ProjectedRow.
type ProjectedCell struct {
	PropertyID   string         `json:"property_id"`
	PropertyName string         `json:"property_name"`
	Type         string         `json:"type"`
	RawValue     string         `json:"raw_value"`
	Display      string         `json:"display"`
	Version      int64          `json:"version"`
	ReadOnly     bool           `json:"read_only,omitempty"`
	Links        []RelationLink `json:"links,omitempty"`
	SortText     *string        `json:"sort_text,omitempty"`
	SortNum      *float64       `json:"sort_num,omitempty"`
	SortTS       *string        `json:"sort_ts,omitempty"`
}

// ProjectedRow is the shared canonical row projection consumed by all 6 view kinds.
type ProjectedRow struct {
	PageID       string                   `json:"page_id"`
	RowCode      string                   `json:"row_code"`
	RowNumber    int                      `json:"row_number"`
	Slug         string                   `json:"slug"`
	Title        string                   `json:"title"`
	OrderKey     string                   `json:"order_key"`
	PageVersion  int                      `json:"page_version"`
	CreatedAt    time.Time                `json:"created_at"`
	UpdatedAt    time.Time                `json:"updated_at"`
	CreatedBy    string                   `json:"created_by"`
	UpdatedBy    string                   `json:"updated_by"`
	StatusID     string                   `json:"status_id"`
	StatusLabel  string                   `json:"status_label"`
	StatusTone   string                   `json:"status_tone"`
	Priority     string                   `json:"priority"`
	OwnerID      string                   `json:"owner_id"`
	DueDate      string                   `json:"due_date"`
	Cells        map[string]ProjectedCell `json:"cells"`
	VisibleCells []ProjectedCell          `json:"visible_cells"`
}

// BoardColumn represents a grouped column in Board view with count and empty placeholder.
type BoardColumn struct {
	Key        string         `json:"key"`
	Label      string         `json:"label"`
	Color      string         `json:"color,omitempty"`
	Count      int            `json:"count"`
	EmptyLabel string         `json:"empty_label,omitempty"`
	Rows       []ProjectedRow `json:"rows"`
}

// ProjectedView is the unified output of ProjectView for Table, Board, List, Calendar, Gallery, and Timeline rendering.
type ProjectedView struct {
	Collection        store.Collection             `json:"collection"`
	View              store.View                   `json:"view"`
	Views             []store.View                 `json:"views"`
	Properties        []store.Property             `json:"properties"`
	VisibleProperties []store.Property             `json:"visible_properties"`
	QuickFilter       string                       `json:"quick_filter"`
	SortBy            string                       `json:"sort_by"`
	SortDir           string                       `json:"sort_dir"`
	FilterGroup       *FilterGroup                 `json:"filter_group,omitempty"`
	Aggregations      map[string]AggregationResult `json:"aggregations,omitempty"`
	ViewOptions       map[string]any               `json:"view_options,omitempty"`
	Templates         []store.CollectionTemplate   `json:"templates,omitempty"`
	TotalCount        int                          `json:"total_count"`
	Rows              []ProjectedRow               `json:"rows"`
	BoardColumns      []BoardColumn                `json:"board_columns,omitempty"`
	HasMore           bool                         `json:"has_more"`
	NextCursor        string                       `json:"next_cursor,omitempty"`
}

func parseViewFilterGroup(raw string) (*FilterGroup, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "{}" || trimmed == "null" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var rules []FilterRule
		if err := json.Unmarshal([]byte(trimmed), &rules); err != nil {
			return nil, fmt.Errorf("%w: invalid filters array JSON", ErrInvalidView)
		}
		if len(rules) == 0 {
			return nil, nil
		}
		nodes := make([]FilterNode, 0, len(rules))
		for i := range rules {
			r := rules[i]
			nodes = append(nodes, FilterNode{Rule: &r})
		}
		return &FilterGroup{Op: "and", Rules: nodes}, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var grp FilterGroup
		if err := json.Unmarshal([]byte(trimmed), &grp); err != nil {
			return nil, fmt.Errorf("%w: invalid filter group JSON", ErrInvalidView)
		}
		if grp.Op == "" {
			grp.Op = "and"
		}
		op := strings.ToLower(strings.TrimSpace(grp.Op))
		if op != "and" && op != "or" {
			return nil, fmt.Errorf("%w: invalid filter group op %q", ErrInvalidView, grp.Op)
		}
		grp.Op = op
		if err := validateFilterGroupDepth(&grp, 1); err != nil {
			return nil, err
		}
		return &grp, nil
	}
	return nil, fmt.Errorf("%w: filters must be a JSON array or filter group object", ErrInvalidView)
}

func validateFilterGroupDepth(grp *FilterGroup, depth int) error {
	if grp == nil {
		return nil
	}
	if depth > 3 {
		return fmt.Errorf("%w: filter nesting exceeds max depth 3", ErrInvalidView)
	}
	for _, n := range grp.Rules {
		if n.Group != nil {
			op := strings.ToLower(strings.TrimSpace(n.Group.Op))
			if op == "" {
				n.Group.Op = "and"
			} else if op != "and" && op != "or" {
				return fmt.Errorf("%w: invalid filter group op %q", ErrInvalidView, n.Group.Op)
			}
			if err := validateFilterGroupDepth(n.Group, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolveRelativeDateRange(token string, now time.Time) (start time.Time, end time.Time, ok bool) {
	u := now.UTC()
	today := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "today":
		return today, today.AddDate(0, 0, 1), true
	case "yesterday":
		return today.AddDate(0, 0, -1), today, true
	case "tomorrow":
		return today.AddDate(0, 0, 1), today.AddDate(0, 0, 2), true
	case "this_week":
		offset := (int(today.Weekday()) + 6) % 7 // Monday = 0
		ws := today.AddDate(0, 0, -offset)
		return ws, ws.AddDate(0, 0, 7), true
	case "last_7_days":
		return today.AddDate(0, 0, -7), today.AddDate(0, 0, 1), true
	case "next_7_days":
		return today, today.AddDate(0, 0, 8), true
	case "last_30_days":
		return today.AddDate(0, 0, -30), today.AddDate(0, 0, 1), true
	case "next_30_days":
		return today, today.AddDate(0, 0, 31), true
	case "this_month":
		ms := time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
		return ms, ms.AddDate(0, 1, 0), true
	default:
		return time.Time{}, time.Time{}, false
	}
}

func resolveStoreFilterGroup(
	fg *FilterGroup,
	propByID map[string]store.Property,
	viewerUserID string,
	now time.Time,
) *store.CollectionFilterGroup {
	if fg == nil || len(fg.Rules) == 0 {
		return nil
	}
	out := &store.CollectionFilterGroup{
		Op:    strings.ToLower(strings.TrimSpace(fg.Op)),
		Rules: make([]store.CollectionFilterNode, 0, len(fg.Rules)),
	}
	if out.Op != "or" {
		out.Op = "and"
	}
	for _, node := range fg.Rules {
		if node.Group != nil {
			sub := resolveStoreFilterGroup(node.Group, propByID, viewerUserID, now)
			if sub != nil && len(sub.Rules) > 0 {
				out.Rules = append(out.Rules, store.CollectionFilterNode{Group: sub})
			}
			continue
		}
		if node.Rule == nil {
			continue
		}
		p, ok := propByID[node.Rule.PropertyID]
		if !ok {
			continue
		}
		sr := buildStoreFilterRule(*node.Rule, p, viewerUserID, now)
		out.Rules = append(out.Rules, store.CollectionFilterNode{Rule: &sr})
	}
	if len(out.Rules) == 0 {
		return nil
	}
	return out
}

func buildStoreFilterRule(f FilterRule, p store.Property, viewerUserID string, now time.Time) store.CollectionFilterRule {
	val := strings.TrimSpace(f.Value)
	multi := make([]string, 0, len(f.Values))
	for _, mv := range f.Values {
		mvt := strings.TrimSpace(mv)
		if strings.EqualFold(mvt, "$me") {
			mvt = viewerUserID
		}
		if mvt != "" {
			multi = append(multi, mvt)
		}
	}
	if (p.Type == PropPerson || p.Type == PropCreatedBy || p.Type == PropLastEditedBy) && strings.EqualFold(val, "$me") {
		val = viewerUserID
	}

	alt := ""
	if p.Type == PropStatus || p.Type == PropSelect || p.Type == PropMultiSelect {
		if cfg, cerr := ParsePropertyConfig(p.Config); cerr == nil {
			for _, o := range cfg.Options {
				if strings.EqualFold(o.ID, val) || strings.EqualFold(o.Label, val) {
					alt = o.ID
					break
				}
			}
			for i, mv := range multi {
				for _, o := range cfg.Options {
					if strings.EqualFold(o.ID, mv) || strings.EqualFold(o.Label, mv) {
						multi[i] = o.ID
						break
					}
				}
			}
		}
	}

	sr := store.CollectionFilterRule{
		PropertyID:   f.PropertyID,
		PropertyType: p.Type,
		Op:           strings.ToLower(strings.TrimSpace(f.Op)),
		Value:        val,
		AltValue:     alt,
		MultiValues:  multi,
	}
	if sr.Op == "" {
		sr.Op = "eq"
	}

	if p.Type == PropNumber {
		if n, err := strconv.ParseFloat(val, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			sr.NumValue = &n
		}
	}
	if p.Type == PropCheckbox && (val == "true" || val == "false" || val == "1" || val == "0") {
		n := 0.0
		if val == "true" || val == "1" {
			n = 1.0
		}
		sr.NumValue = &n
	}
	if p.Type == PropDate || p.Type == PropCreatedTime || p.Type == PropLastEditedTime {
		if start, end, ok := resolveRelativeDateRange(val, now); ok {
			switch sr.Op {
			case "gt":
				sr.TSValue = &end
				sr.Op = "gte"
			case "gte":
				sr.TSValue = &start
			case "lt":
				sr.TSValue = &start
			case "lte":
				endMinus := end.Add(-time.Second)
				sr.TSValue = &endMinus
			default: // "eq", "neq"
				sr.TSValue = &start
				sr.TSUpper = &end
			}
		} else if len(val) == 10 {
			if t, err := time.Parse("2006-01-02", val); err == nil {
				dayStart := t.UTC()
				dayEnd := dayStart.AddDate(0, 0, 1)
				if sr.Op == "eq" || sr.Op == "neq" {
					sr.TSValue = &dayStart
					sr.TSUpper = &dayEnd
				} else if sr.Op == "lte" {
					endMinus := dayEnd.Add(-time.Second)
					sr.TSValue = &endMinus
				} else if sr.Op == "gt" {
					sr.TSValue = &dayEnd
					sr.Op = "gte"
				} else {
					sr.TSValue = &dayStart
				}
			}
		} else if t, ok := parseCellTime(val); ok {
			sr.TSValue = &t
		}
	}
	return sr
}

func sortKindForProperty(p store.Property) string {
	switch p.Type {
	case PropStatus:
		return "status"
	case PropNumber:
		return "number"
	case PropCheckbox:
		return "checkbox"
	case PropDate:
		return "date"
	case PropTitle:
		return "title"
	case PropCreatedTime:
		return "created_time"
	case PropLastEditedTime:
		return "last_edited_time"
	case PropCreatedBy:
		return "created_by"
	case PropLastEditedBy:
		return "last_edited_by"
	default:
		return "text"
	}
}

func resolveSortRule(rawSortBy, rawDir string, props []store.Property, propByID map[string]store.Property, statusProp *store.Property, priorityProp *store.Property) (sortKind, propID, dir string) {
	dir = SortAsc
	if strings.EqualFold(strings.TrimSpace(rawDir), SortDesc) {
		dir = SortDesc
	}
	sb := strings.TrimSpace(rawSortBy)
	switch strings.ToLower(sb) {
	case "id", "":
		return "id", "", dir
	case "status":
		if statusProp != nil {
			return "status", statusProp.ID, dir
		}
		return "id", "", dir
	case "priority":
		if priorityProp != nil {
			return "text", priorityProp.ID, dir
		}
		return "id", "", dir
	}
	if p, ok := propByID[sb]; ok {
		return sortKindForProperty(p), p.ID, dir
	}
	for _, p := range props {
		if strings.EqualFold(p.Name, sb) {
			return sortKindForProperty(p), p.ID, dir
		}
	}
	return "id", "", dir
}

func filterGroupUsesInMemory(fg *FilterGroup, propByID map[string]store.Property, hasACL bool) bool {
	if fg == nil {
		return false
	}
	for _, n := range fg.Rules {
		if n.Group != nil && filterGroupUsesInMemory(n.Group, propByID, hasACL) {
			return true
		}
		if n.Rule != nil {
			if p, ok := propByID[n.Rule.PropertyID]; ok {
				if p.Type == PropRollup || p.Type == PropFormula || (p.Type == PropRelation && hasACL) {
					return true
				}
			}
		}
	}
	return false
}

func sortsUseInMemory(sorts []store.CollectionSortRule, propByID map[string]store.Property, hasACL bool) bool {
	for _, sr := range sorts {
		if sr.PropertyID == "" {
			continue
		}
		if p, ok := propByID[sr.PropertyID]; ok {
			if p.Type == PropRollup || p.Type == PropFormula || (p.Type == PropRelation && hasACL) {
				return true
			}
		}
	}
	return false
}

// ProjectView builds a unified row projection serving Table, Board, List, Calendar, Gallery, and Timeline views.
func (s *Service) ProjectView(ctx context.Context, in ProjectViewInput) (ProjectedView, error) {
	now := in.Now.UTC()
	if now.IsZero() {
		now = s.nowUTC()
	}

	coll, err := s.store.GetCollectionByID(ctx, in.WorkspaceID, in.CollectionID)
	if err != nil {
		return ProjectedView{}, mapStoreErr(err)
	}
	props, err := s.store.ListProperties(ctx, in.WorkspaceID, in.CollectionID)
	if err != nil {
		return ProjectedView{}, mapStoreErr(err)
	}
	views, err := s.store.ListViews(ctx, in.WorkspaceID, in.CollectionID)
	if err != nil {
		return ProjectedView{}, mapStoreErr(err)
	}
	if len(views) == 0 {
		return ProjectedView{}, ErrNotFound
	}

	activeView := views[0]
	foundView := in.ViewID == "" && in.ViewSlug == ""
	for _, v := range views {
		if in.ViewID != "" && v.ID == in.ViewID {
			activeView = v
			foundView = true
			break
		}
		if in.ViewID == "" && in.ViewSlug != "" && v.Slug == in.ViewSlug {
			activeView = v
			foundView = true
			break
		}
	}
	if !foundView {
		return ProjectedView{}, ErrNotFound
	}

	quickFilter := strings.ToLower(strings.TrimSpace(in.QuickFilter))
	switch quickFilter {
	case "", FilterAll:
		quickFilter = FilterAll
	case FilterActive, FilterDone:
	default:
		return ProjectedView{}, fmt.Errorf("%w: invalid quick_filter %q", ErrInvalidView, in.QuickFilter)
	}

	filterGroup, ferr := parseViewFilterGroup(activeView.Filters)
	if ferr != nil {
		return ProjectedView{}, ferr
	}
	var savedSorts []SortRule
	_ = json.Unmarshal([]byte(activeView.Sorts), &savedSorts)

	var aggSpecs map[string]string
	if strings.TrimSpace(activeView.Aggregations) != "" && activeView.Aggregations != "{}" {
		_ = json.Unmarshal([]byte(activeView.Aggregations), &aggSpecs)
	}
	var viewOpts map[string]any
	if strings.TrimSpace(activeView.ViewOptions) != "" && activeView.ViewOptions != "{}" {
		_ = json.Unmarshal([]byte(activeView.ViewOptions), &viewOpts)
	}
	templates, _ := s.store.ListCollectionTemplates(ctx, in.WorkspaceID, in.CollectionID)

	propByID := make(map[string]store.Property, len(props))
	var statusProp, priorityProp, ownerProp, dueProp *store.Property
	for i := range props {
		p := props[i]
		propByID[p.ID] = p
		if p.Type == PropStatus && statusProp == nil {
			statusProp = &props[i]
		}
		if p.Type == PropSelect && strings.EqualFold(p.Name, "priority") && priorityProp == nil {
			priorityProp = &props[i]
		}
		if p.Type == PropPerson && ownerProp == nil {
			ownerProp = &props[i]
		}
		if p.Type == PropDate && dueProp == nil {
			dueProp = &props[i]
		}
	}

	visibleProps := resolveVisibleProperties(activeView.VisiblePropertyIDs, props, propByID)
	statusCfg := PropertyConfig{}
	if statusProp != nil {
		statusCfg, _ = ParsePropertyConfig(statusProp.Config)
	}

	sortBy := strings.TrimSpace(in.SortBy)
	sortDir := strings.ToLower(strings.TrimSpace(in.SortDir))
	var storeSorts []store.CollectionSortRule
	var sortKind, sortPropID string

	if sortBy != "" {
		sortKind, sortPropID, sortDir = resolveSortRule(sortBy, sortDir, props, propByID, statusProp, priorityProp)
		storeSorts = []store.CollectionSortRule{{Kind: sortKind, PropertyID: sortPropID, Dir: sortDir}}
	} else if len(savedSorts) > 0 {
		if strings.TrimSpace(savedSorts[0].PropertyID) != "" {
			sortBy = strings.TrimSpace(savedSorts[0].PropertyID)
		} else {
			sortBy = "id"
		}
		if strings.EqualFold(savedSorts[0].Dir, SortDesc) {
			sortDir = SortDesc
		} else {
			sortDir = SortAsc
		}
		for i, sr := range savedSorts {
			if i >= 5 {
				break
			}
			sk, pid, sd := resolveSortRule(sr.PropertyID, sr.Dir, props, propByID, statusProp, priorityProp)
			if i == 0 {
				sortKind, sortPropID = sk, pid
			}
			storeSorts = append(storeSorts, store.CollectionSortRule{Kind: sk, PropertyID: pid, Dir: sd})
		}
	} else {
		sortBy = "id"
		if sortDir != SortDesc {
			sortDir = SortAsc
		}
		sortKind = "id"
	}

	var statusOptionIDs []string
	statusTargetPropID := sortPropID
	if sortKind != "status" && len(storeSorts) > 0 {
		for _, sr := range storeSorts {
			if sr.Kind == "status" {
				statusTargetPropID = sr.PropertyID
				break
			}
		}
	}
	if statusTargetPropID != "" {
		cfg := statusCfg
		if sp, ok := propByID[statusTargetPropID]; ok && (statusProp == nil || sp.ID != statusProp.ID) {
			cfg, _ = ParsePropertyConfig(sp.Config)
		}
		for _, o := range cfg.Options {
			statusOptionIDs = append(statusOptionIDs, o.ID)
		}
	}

	var groupProp *store.Property
	if activeView.Kind == ViewBoard || activeView.GroupByPropertyID != nil {
		groupProp = statusProp
		if activeView.GroupByPropertyID != nil {
			if gp, ok := propByID[*activeView.GroupByPropertyID]; ok {
				groupProp = &gp
			}
		}
		if groupProp == nil {
			for i := range props {
				if props[i].Type == PropSelect {
					groupProp = &props[i]
					break
				}
			}
		}
	}

	storeFilterGroup := resolveStoreFilterGroup(filterGroup, propByID, in.ViewerUserID, now)
	statusPropID := ""
	if statusProp != nil {
		statusPropID = statusProp.ID
	}
	groupPropID := ""
	if groupProp != nil {
		groupPropID = groupProp.ID
	}

	limit := in.Limit
	if limit <= 0 || limit > 200 {
		limit = 200
	}

	memberNameByID := s.loadMemberNames(ctx, in.WorkspaceID)
	needsInMemory := strings.TrimSpace(in.SearchQuery) != "" ||
		filterGroupUsesInMemory(filterGroup, propByID, in.CanViewRow != nil) ||
		sortsUseInMemory(storeSorts, propByID, in.CanViewRow != nil)

	if needsInMemory {
		return s.projectViewInMemory(ctx, in, now, coll, activeView, views, props, visibleProps, propByID,
			statusProp, statusCfg, priorityProp, ownerProp, dueProp, groupProp,
			filterGroup, storeSorts, statusOptionIDs, aggSpecs, viewOpts, templates,
			quickFilter, sortBy, sortDir, limit, memberNameByID)
	}

	qIn := store.QueryCollectionRowsInput{
		WorkspaceID:      in.WorkspaceID,
		CollectionID:     in.CollectionID,
		FilterGroup:      storeFilterGroup,
		QuickFilter:      quickFilter,
		StatusPropertyID: statusPropID,
		StatusOptionIDs:  statusOptionIDs,
		SortKind:         sortKind,
		SortPropertyID:   sortPropID,
		SortDir:          sortDir,
		Sorts:            storeSorts,
		GroupPropertyID:  groupPropID,
		Limit:            limit,
		Cursor:           in.Cursor,
	}

	var qRes store.QueryCollectionRowsResult
	if in.CanViewRow != nil {
		qRes, err = s.queryCollectionRowsACLFiltered(ctx, qIn, in.CanViewRow)
	} else {
		qRes, err = s.store.QueryCollectionRows(ctx, qIn)
	}
	if err != nil {
		if strings.Contains(err.Error(), "invalid cursor") {
			return ProjectedView{}, fmt.Errorf("%w: invalid cursor", ErrInvalidView)
		}
		return ProjectedView{}, mapStoreErr(err)
	}

	filtered := s.hydrateAndProjectRows(ctx, in.WorkspaceID, coll, qRes.Rows, props, visibleProps,
		statusProp, statusCfg, priorityProp, ownerProp, dueProp, in.CanViewRow, memberNameByID, now)

	var boardCols []BoardColumn
	if activeView.Kind == ViewBoard || activeView.GroupByPropertyID != nil {
		boardCols = buildBoardColumnsWithGlobalCounts(filtered, groupProp, qRes.BoardCounts, qRes.FilteredTotal)
	}

	var aggResults map[string]AggregationResult
	if len(aggSpecs) > 0 {
		allFilteredRows := filtered
		if qRes.HasMore || strings.TrimSpace(in.Cursor) != "" {
			allRaw := s.collectAllFilteredRows(ctx, qIn, in.CanViewRow)
			allFilteredRows = s.hydrateAndProjectRows(ctx, in.WorkspaceID, coll, allRaw, props, visibleProps,
				statusProp, statusCfg, priorityProp, ownerProp, dueProp, in.CanViewRow, memberNameByID, now)
		}
		aggResults = computeViewAggregations(aggSpecs, props, allFilteredRows)
	}

	return ProjectedView{
		Collection:        coll,
		View:              activeView,
		Views:             views,
		Properties:        props,
		VisibleProperties: visibleProps,
		QuickFilter:       quickFilter,
		SortBy:            sortBy,
		SortDir:           sortDir,
		FilterGroup:       filterGroup,
		Aggregations:      aggResults,
		ViewOptions:       viewOpts,
		Templates:         templates,
		TotalCount:        qRes.TotalBeforeQF,
		Rows:              filtered,
		BoardColumns:      boardCols,
		HasMore:           qRes.HasMore,
		NextCursor:        qRes.NextCursor,
	}, nil
}

func (s *Service) collectAllFilteredRows(ctx context.Context, baseQ store.QueryCollectionRowsInput, canViewRow func(store.Page) bool) []store.CollectionRow {
	const maxBatches = 100
	var out []store.CollectionRow
	cur := ""
	for b := 0; b < maxBatches; b++ {
		q := baseQ
		q.GroupPropertyID = ""
		q.Limit = 200
		q.Cursor = cur
		res, err := s.store.QueryCollectionRows(ctx, q)
		if err != nil {
			break
		}
		for _, r := range res.Rows {
			if canViewRow != nil && !canViewRow(r.Page) {
				continue
			}
			out = append(out, r)
		}
		if !res.HasMore || res.NextCursor == "" {
			break
		}
		cur = res.NextCursor
	}
	return out
}

func (s *Service) projectViewInMemory(
	ctx context.Context,
	in ProjectViewInput,
	now time.Time,
	coll store.Collection,
	activeView store.View,
	views []store.View,
	props []store.Property,
	visibleProps []store.Property,
	propByID map[string]store.Property,
	statusProp *store.Property,
	statusCfg PropertyConfig,
	priorityProp, ownerProp, dueProp, groupProp *store.Property,
	filterGroup *FilterGroup,
	sortRules []store.CollectionSortRule,
	statusOptionIDs []string,
	aggSpecs map[string]string,
	viewOpts map[string]any,
	templates []store.CollectionTemplate,
	quickFilter, sortBy, sortDir string,
	limit int,
	memberNameByID map[string]string,
) (ProjectedView, error) {
	const maxScanBatches = 100
	var allRaw []store.CollectionRow
	afterOK, afterID := "", ""
	for b := 0; b < maxScanBatches; b++ {
		batch, more, nextCur, err := s.store.ListCollectionRows(ctx, in.WorkspaceID, in.CollectionID, afterOK, afterID, 200)
		if err != nil {
			return ProjectedView{}, mapStoreErr(err)
		}
		for _, r := range batch {
			if in.CanViewRow != nil && !in.CanViewRow(r.Page) {
				continue
			}
			allRaw = append(allRaw, r)
		}
		if !more || nextCur == "" {
			break
		}
		ok, pid, derr := ids.DecodeCursor(nextCur)
		if derr != nil {
			break
		}
		afterOK, afterID = ok, pid
	}

	allProjected := s.hydrateAndProjectRows(ctx, in.WorkspaceID, coll, allRaw, props, visibleProps,
		statusProp, statusCfg, priorityProp, ownerProp, dueProp, in.CanViewRow, memberNameByID, now)

	// 1. Saved compound filter
	afterFilter := make([]ProjectedRow, 0, len(allProjected))
	for _, row := range allProjected {
		if filterGroup == nil || evalFilterGroupInMemory(filterGroup, propByID, row, in.ViewerUserID, now) {
			afterFilter = append(afterFilter, row)
		}
	}

	// 2. Optional search query (?q=)
	searchNeedle := strings.ToLower(strings.TrimSpace(in.SearchQuery))
	if searchNeedle != "" {
		matched := make([]ProjectedRow, 0, len(afterFilter))
		for _, row := range afterFilter {
			if projectedRowMatchesQuery(row, searchNeedle) {
				matched = append(matched, row)
			}
		}
		afterFilter = matched
	}
	totalBeforeQF := len(afterFilter)

	// 3. Quick filter
	statusPropID := ""
	if statusProp != nil {
		statusPropID = statusProp.ID
	}
	filtered := make([]ProjectedRow, 0, len(afterFilter))
	for _, row := range afterFilter {
		if quickFilterMatchesProjectedRow(row, quickFilter, statusPropID) {
			filtered = append(filtered, row)
		}
	}

	// 4. Board counts across all filtered rows
	var boardCounts map[string]int
	if groupProp != nil {
		boardCounts = make(map[string]int)
		for _, row := range filtered {
			gKey := ""
			if c, ok := row.Cells[groupProp.ID]; ok && c.SortText != nil {
				gKey = strings.ToLower(*c.SortText)
			}
			boardCounts[gKey]++
		}
	}

	// 5. Aggregations across all filtered rows
	var aggResults map[string]AggregationResult
	if len(aggSpecs) > 0 {
		aggResults = computeViewAggregations(aggSpecs, props, filtered)
	}

	// 6. Multi-column sort
	if len(sortRules) == 0 {
		sortRules = []store.CollectionSortRule{{Kind: "id", Dir: sortDir}}
	}
	sortProjectedRows(filtered, sortRules, propByID, statusOptionIDs)

	// 7. Cursor pagination
	startIdx := 0
	if strings.TrimSpace(in.Cursor) != "" {
		tag, lastID, cerr := ids.DecodeCursor(in.Cursor)
		if cerr != nil || tag != "mem" || lastID == "" {
			return ProjectedView{}, fmt.Errorf("%w: invalid cursor", ErrInvalidView)
		}
		found := false
		for i, r := range filtered {
			if r.PageID == lastID {
				startIdx = i + 1
				found = true
				break
			}
		}
		if !found {
			startIdx = len(filtered)
		}
	}
	endIdx := startIdx + limit
	if endIdx > len(filtered) {
		endIdx = len(filtered)
	}
	pageRows := filtered[startIdx:endIdx]
	hasMore := endIdx < len(filtered)
	nextCursor := ""
	if hasMore && len(pageRows) > 0 {
		nextCursor = ids.EncodeCursor("mem", pageRows[len(pageRows)-1].PageID)
	}

	var boardCols []BoardColumn
	if activeView.Kind == ViewBoard || activeView.GroupByPropertyID != nil {
		boardCols = buildBoardColumnsWithGlobalCounts(pageRows, groupProp, boardCounts, len(filtered))
	}

	return ProjectedView{
		Collection:        coll,
		View:              activeView,
		Views:             views,
		Properties:        props,
		VisibleProperties: visibleProps,
		QuickFilter:       quickFilter,
		SortBy:            sortBy,
		SortDir:           sortDir,
		FilterGroup:       filterGroup,
		Aggregations:      aggResults,
		ViewOptions:       viewOpts,
		Templates:         templates,
		TotalCount:        totalBeforeQF,
		Rows:              pageRows,
		BoardColumns:      boardCols,
		HasMore:           hasMore,
		NextCursor:        nextCursor,
	}, nil
}

func projectedRowMatchesQuery(r ProjectedRow, needle string) bool {
	if strings.Contains(strings.ToLower(r.RowCode), needle) || strings.Contains(strings.ToLower(r.Title), needle) {
		return true
	}
	for _, c := range r.Cells {
		if c.Display != "" && strings.Contains(strings.ToLower(c.Display), needle) {
			return true
		}
	}
	return false
}

func quickFilterMatchesProjectedRow(r ProjectedRow, quickFilter, statusPropID string) bool {
	if statusPropID == "" || (quickFilter != FilterDone && quickFilter != FilterActive) {
		return true
	}
	isDone := strings.EqualFold(r.StatusID, "done") || strings.EqualFold(r.StatusLabel, "done")
	if quickFilter == FilterDone {
		return isDone
	}
	return !isDone
}

func evalFilterGroupInMemory(fg *FilterGroup, propByID map[string]store.Property, row ProjectedRow, viewerUserID string, now time.Time) bool {
	if fg == nil || len(fg.Rules) == 0 {
		return true
	}
	isOR := strings.EqualFold(strings.TrimSpace(fg.Op), "or")
	evaluated := 0
	for _, node := range fg.Rules {
		var match bool
		if node.Group != nil {
			match = evalFilterGroupInMemory(node.Group, propByID, row, viewerUserID, now)
			evaluated++
		} else if node.Rule != nil {
			p, ok := propByID[node.Rule.PropertyID]
			if !ok {
				continue
			}
			match = evalFilterRuleInMemory(*node.Rule, p, row.Cells[p.ID], viewerUserID, now)
			evaluated++
		} else {
			continue
		}
		if isOR && match {
			return true
		}
		if !isOR && !match {
			return false
		}
	}
	if evaluated == 0 {
		return true
	}
	return !isOR
}

func evalFilterRuleInMemory(f FilterRule, p store.Property, cell ProjectedCell, viewerUserID string, now time.Time) bool {
	op := strings.ToLower(strings.TrimSpace(f.Op))
	if op == "" {
		op = "eq"
	}
	raw := strings.TrimSpace(cell.RawValue)
	isEmpty := raw == "" || raw == "null" || raw == `""` || raw == "[]" || raw == "{}"
	switch op {
	case "is_empty":
		return isEmpty
	case "is_not_empty":
		return !isEmpty
	}

	sr := buildStoreFilterRule(f, p, viewerUserID, now)
	target := strings.ToLower(strings.TrimSpace(sr.Value))
	alt := strings.ToLower(strings.TrimSpace(sr.AltValue))
	if alt == "" {
		alt = target
	}

	numCmp := sr.NumValue
	if numCmp == nil && (p.Type == PropNumber || p.Type == PropRollup || p.Type == PropFormula || cell.SortNum != nil) {
		if n, err := strconv.ParseFloat(strings.TrimSpace(sr.Value), 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			numCmp = &n
		}
	}
	if numCmp != nil && (op == "eq" || op == "neq" || op == "gt" || op == "gte" || op == "lt" || op == "lte") {
		if cell.SortNum == nil {
			return op == "neq"
		}
		num := *cell.SortNum
		cmp := *numCmp
		switch op {
		case "eq":
			return num == cmp
		case "neq":
			return num != cmp
		case "gt":
			return num > cmp
		case "gte":
			return num >= cmp
		case "lt":
			return num < cmp
		case "lte":
			return num <= cmp
		}
	}

	if sr.TSValue != nil {
		var cellT time.Time
		var hasT bool
		if cell.SortTS != nil {
			cellT, hasT = parseCellTime(*cell.SortTS)
		}
		if !hasT {
			cellT, hasT = parseCellTime(cell.Display)
		}
		if !hasT {
			return op == "neq"
		}
		if sr.TSUpper != nil && (op == "eq" || op == "neq") {
			inRange := !cellT.Before(*sr.TSValue) && cellT.Before(*sr.TSUpper)
			if op == "neq" {
				return !inRange
			}
			return inRange
		}
		switch op {
		case "eq":
			return cellT.Equal(*sr.TSValue)
		case "neq":
			return !cellT.Equal(*sr.TSValue)
		case "gt":
			return cellT.After(*sr.TSValue)
		case "gte":
			return !cellT.Before(*sr.TSValue)
		case "lt":
			return cellT.Before(*sr.TSValue)
		case "lte":
			return !cellT.After(*sr.TSValue)
		}
	}

	if len(sr.MultiValues) > 0 {
		cellVals := extractCellMatchTokens(cell)
		matched := false
		for _, mv := range sr.MultiValues {
			mvl := strings.ToLower(mv)
			for _, cv := range cellVals {
				if strings.ToLower(cv) == mvl {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if op == "neq" || op == "not_contains" {
			return !matched
		}
		return matched
	}

	cellTokens := extractCellMatchTokens(cell)
	dispLower := strings.ToLower(cell.Display)
	sortTextLower := ""
	if cell.SortText != nil {
		sortTextLower = strings.ToLower(*cell.SortText)
	}

	switch op {
	case "neq":
		for _, tok := range cellTokens {
			tl := strings.ToLower(tok)
			if tl == target || tl == alt {
				return false
			}
		}
		return dispLower != target && dispLower != alt && sortTextLower != target && sortTextLower != alt
	case "contains":
		return strings.Contains(dispLower, target) || strings.Contains(sortTextLower, target)
	case "not_contains":
		return !strings.Contains(dispLower, target) && !strings.Contains(sortTextLower, target)
	case "gt", "gte", "lt", "lte":
		lhs := sortTextLower
		if lhs == "" {
			lhs = dispLower
		}
		if lhs == "" {
			return false
		}
		switch op {
		case "gt":
			return lhs > target
		case "gte":
			return lhs >= target
		case "lt":
			return lhs < target
		case "lte":
			return lhs <= target
		}
	default: // "eq"
		for _, tok := range cellTokens {
			tl := strings.ToLower(tok)
			if tl == target || tl == alt {
				return true
			}
		}
		return dispLower == target || dispLower == alt || (sortTextLower != "" && (sortTextLower == target || sortTextLower == alt))
	}
	return false
}

func extractCellMatchTokens(cell ProjectedCell) []string {
	var out []string
	if cell.Display != "" {
		out = append(out, cell.Display)
	}
	if cell.SortText != nil && *cell.SortText != "" {
		out = append(out, *cell.SortText)
	}
	for _, l := range cell.Links {
		if l.PageID != "" {
			out = append(out, l.PageID)
		}
		if l.Title != "" {
			out = append(out, l.Title)
		}
	}
	var arr []string
	if json.Unmarshal([]byte(cell.RawValue), &arr) == nil {
		out = append(out, arr...)
	}
	var s string
	if json.Unmarshal([]byte(cell.RawValue), &s) == nil && s != "" {
		out = append(out, s)
	}
	return out
}

func sortProjectedRows(rows []ProjectedRow, sorts []store.CollectionSortRule, propByID map[string]store.Property, statusOptionIDs []string) {
	statusRank := make(map[string]int, len(statusOptionIDs))
	for i, oid := range statusOptionIDs {
		statusRank[strings.ToLower(oid)] = i
	}
	if len(statusRank) == 0 {
		statusRank["todo"] = 0
		statusRank["doing"] = 1
		statusRank["done"] = 2
	}

	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		for _, sr := range sorts {
			desc := strings.EqualFold(sr.Dir, SortDesc)
			var cmp int
			switch sr.Kind {
			case "id":
				if a.RowNumber != b.RowNumber {
					if a.RowNumber < b.RowNumber {
						cmp = -1
					} else {
						cmp = 1
					}
					if desc {
						cmp = -cmp
					}
					return cmp < 0
				}
			case "status":
				ca, cb := a.Cells[sr.PropertyID], b.Cells[sr.PropertyID]
				ra, oka := statusRankValue(ca, statusRank)
				rb, okb := statusRankValue(cb, statusRank)
				if !oka && !okb {
					continue
				}
				if !oka {
					return false
				}
				if !okb {
					return true
				}
				if ra != rb {
					if ra < rb {
						cmp = -1
					} else {
						cmp = 1
					}
					if desc {
						cmp = -cmp
					}
					return cmp < 0
				}
			case "number":
				ca, cb := a.Cells[sr.PropertyID], b.Cells[sr.PropertyID]
				if ca.SortNum == nil && cb.SortNum == nil {
					continue
				}
				if ca.SortNum == nil {
					return false
				}
				if cb.SortNum == nil {
					return true
				}
				if *ca.SortNum != *cb.SortNum {
					if *ca.SortNum < *cb.SortNum {
						cmp = -1
					} else {
						cmp = 1
					}
					if desc {
						cmp = -cmp
					}
					return cmp < 0
				}
			case "checkbox":
				ca, cb := a.Cells[sr.PropertyID], b.Cells[sr.PropertyID]
				va, vb := 0.0, 0.0
				if ca.SortNum != nil {
					va = *ca.SortNum
				}
				if cb.SortNum != nil {
					vb = *cb.SortNum
				}
				if va != vb {
					if va < vb {
						cmp = -1
					} else {
						cmp = 1
					}
					if desc {
						cmp = -cmp
					}
					return cmp < 0
				}
			case "date", "created_time", "last_edited_time":
				ca, cb := a.Cells[sr.PropertyID], b.Cells[sr.PropertyID]
				sa, sb := cellSortTS(ca), cellSortTS(cb)
				if sa == "" && sb == "" {
					continue
				}
				if sa == "" {
					return false
				}
				if sb == "" {
					return true
				}
				if sa != sb {
					cmp = strings.Compare(sa, sb)
					if desc {
						cmp = -cmp
					}
					return cmp < 0
				}
			case "title":
				ta, tb := strings.ToLower(a.Title), strings.ToLower(b.Title)
				if ta == "" && tb == "" {
					continue
				}
				if ta == "" {
					return false
				}
				if tb == "" {
					return true
				}
				if ta != tb {
					cmp = strings.Compare(ta, tb)
					if desc {
						cmp = -cmp
					}
					return cmp < 0
				}
			default:
				ca, cb := a.Cells[sr.PropertyID], b.Cells[sr.PropertyID]
				if ca.SortNum != nil && cb.SortNum != nil {
					if *ca.SortNum != *cb.SortNum {
						if *ca.SortNum < *cb.SortNum {
							cmp = -1
						} else {
							cmp = 1
						}
						if desc {
							cmp = -cmp
						}
						return cmp < 0
					}
					continue
				}
				sa, sb := cellSortText(ca), cellSortText(cb)
				if sa == "" && sb == "" {
					continue
				}
				if sa == "" {
					return false
				}
				if sb == "" {
					return true
				}
				if sa != sb {
					cmp = strings.Compare(sa, sb)
					if desc {
						cmp = -cmp
					}
					return cmp < 0
				}
			}
		}
		if a.OrderKey != b.OrderKey {
			return a.OrderKey < b.OrderKey
		}
		return a.PageID < b.PageID
	})
}

func statusRankValue(c ProjectedCell, ranks map[string]int) (int, bool) {
	if c.SortText == nil || *c.SortText == "" {
		return 0, false
	}
	r, ok := ranks[strings.ToLower(*c.SortText)]
	return r, ok
}

func cellSortTS(c ProjectedCell) string {
	if c.SortTS != nil && *c.SortTS != "" {
		return *c.SortTS
	}
	return ""
}

func cellSortText(c ProjectedCell) string {
	if c.SortText != nil && *c.SortText != "" {
		return strings.ToLower(*c.SortText)
	}
	return strings.ToLower(c.Display)
}

func resolveVisibleProperties(rawJSON string, allProps []store.Property, propByID map[string]store.Property) []store.Property {
	var idsList []string
	if err := json.Unmarshal([]byte(rawJSON), &idsList); err != nil || len(idsList) == 0 {
		out := make([]store.Property, len(allProps))
		copy(out, allProps)
		return out
	}
	seen := make(map[string]bool, len(idsList))
	out := make([]store.Property, 0, len(idsList))
	for _, id := range idsList {
		if p, ok := propByID[id]; ok && !seen[id] {
			seen[id] = true
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		out = append(out, allProps...)
	}
	return out
}

func (s *Service) loadMemberNames(ctx context.Context, wsID string) map[string]string {
	members, err := s.store.ListWorkspaceMembers(ctx, wsID)
	if err != nil {
		return nil
	}
	out := make(map[string]string, len(members))
	for _, m := range members {
		out[strings.ToLower(m.UserID)] = m.DisplayName
	}
	return out
}

type targetRowInfo struct {
	page    store.Page
	rowCode string
	cells   map[string]store.RowCellValue
}

func (s *Service) hydrateAndProjectRows(
	ctx context.Context,
	wsID string,
	coll store.Collection,
	rawRows []store.CollectionRow,
	allProps []store.Property,
	visibleProps []store.Property,
	statusProp *store.Property,
	statusCfg PropertyConfig,
	priorityProp, ownerProp, dueProp *store.Property,
	canViewRow func(store.Page) bool,
	memberNameByID map[string]string,
	now time.Time,
) []ProjectedRow {
	if len(rawRows) == 0 {
		return []ProjectedRow{}
	}

	propCfgs := make(map[string]PropertyConfig, len(allProps))
	propByID := make(map[string]store.Property, len(allProps))
	propByName := make(map[string]store.Property, len(allProps))
	formulaASTs := make(map[string]*FormulaAST)
	hasRelationOrRollup := false
	for _, p := range allProps {
		propByID[p.ID] = p
		propByName[strings.ToLower(strings.TrimSpace(p.Name))] = p
		cfg, _ := ParsePropertyConfig(p.Config)
		propCfgs[p.ID] = cfg
		if p.Type == PropRelation || p.Type == PropRollup {
			hasRelationOrRollup = true
		}
		if p.Type == PropFormula && strings.TrimSpace(cfg.Expression) != "" {
			if ast, err := ParseFormula(cfg.Expression); err == nil {
				formulaASTs[p.ID] = ast
			}
		}
	}

	// Batch-load relations and visible target rows/values when collection has relation or rollup properties.
	relsBySourceProp := make(map[string]map[string][]string) // rowPageID -> propID -> []targetPageID
	targetInfos := make(map[string]targetRowInfo)
	targetCollProps := make(map[string]map[string]store.Property) // collID -> propID -> Property

	if hasRelationOrRollup {
		rowIDs := make([]string, len(rawRows))
		for i, r := range rawRows {
			rowIDs[i] = r.Page.ID
		}
		rels, err := s.store.ListRowRelationsBySources(ctx, wsID, rowIDs)
		if err == nil && len(rels) > 0 {
			uniqueTargetSet := make(map[string]bool)
			uniqueTargets := make([]string, 0)
			for _, rr := range rels {
				if relsBySourceProp[rr.SourceRowPageID] == nil {
					relsBySourceProp[rr.SourceRowPageID] = make(map[string][]string)
				}
				relsBySourceProp[rr.SourceRowPageID][rr.PropertyID] = append(relsBySourceProp[rr.SourceRowPageID][rr.PropertyID], rr.TargetRowPageID)
				if !uniqueTargetSet[rr.TargetRowPageID] {
					uniqueTargetSet[rr.TargetRowPageID] = true
					uniqueTargets = append(uniqueTargets, rr.TargetRowPageID)
				}
			}

			collCache := map[string]store.Collection{coll.ID: coll}
			targetCollProps[coll.ID] = propByID
			visibleTargetIDs := make([]string, 0, len(uniqueTargets))
			for _, tid := range uniqueTargets {
				tp, perr := s.store.GetPageByID(ctx, wsID, tid)
				if perr != nil || tp.DeletedAt != nil || tp.Kind != "row" {
					continue
				}
				if canViewRow != nil && !canViewRow(tp) {
					continue
				}
				rowCode := ""
				if tp.CollectionID != nil && *tp.CollectionID != "" {
					tc, ok := collCache[*tp.CollectionID]
					if !ok {
						if loadedC, cerr := s.store.GetCollectionByID(ctx, wsID, *tp.CollectionID); cerr == nil {
							tc = loadedC
							collCache[*tp.CollectionID] = tc
						}
					}
					if tc.RowIDPrefix != "" && tp.RowNumber != nil {
						rowCode = fmt.Sprintf("%s-%03d", tc.RowIDPrefix, *tp.RowNumber)
					}
					if _, ok := targetCollProps[*tp.CollectionID]; !ok {
						if tps, lerr := s.store.ListProperties(ctx, wsID, *tp.CollectionID); lerr == nil {
							pm := make(map[string]store.Property, len(tps))
							for _, p := range tps {
								pm[p.ID] = p
							}
							targetCollProps[*tp.CollectionID] = pm
						}
					}
				}
				targetInfos[tid] = targetRowInfo{page: tp, rowCode: rowCode}
				visibleTargetIDs = append(visibleTargetIDs, tid)
			}

			if len(visibleTargetIDs) > 0 {
				if batchVals, berr := s.store.ListRowCellValuesForPages(ctx, wsID, visibleTargetIDs); berr == nil {
					for tid, vals := range batchVals {
						ti := targetInfos[tid]
						cm := make(map[string]store.RowCellValue, len(vals))
						for _, cv := range vals {
							cm[cv.PropertyID] = cv
						}
						ti.cells = cm
						targetInfos[tid] = ti
					}
				}
			}
		}
	}

	out := make([]ProjectedRow, 0, len(rawRows))
	for _, r := range rawRows {
		pr := buildProjectedRow(r, allProps, visibleProps, statusProp, statusCfg, priorityProp, ownerProp, dueProp, memberNameByID)

		// Compute system properties, relations, rollups, and formulas.
		// Pass 1: system + relation
		for _, prop := range allProps {
			switch prop.Type {
			case PropCreatedTime:
				iso := r.Page.CreatedAt.UTC().Format("2006-01-02T15:04:05.000Z")
				raw, _ := json.Marshal(iso)
				pr.Cells[prop.ID] = ProjectedCell{
					PropertyID:   prop.ID,
					PropertyName: prop.Name,
					Type:         prop.Type,
					RawValue:     string(raw),
					Display:      r.Page.CreatedAt.UTC().Format("2006-01-02 15:04"),
					ReadOnly:     true,
					SortTS:       &iso,
				}
			case PropLastEditedTime:
				iso := r.Page.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z")
				raw, _ := json.Marshal(iso)
				pr.Cells[prop.ID] = ProjectedCell{
					PropertyID:   prop.ID,
					PropertyName: prop.Name,
					Type:         prop.Type,
					RawValue:     string(raw),
					Display:      r.Page.UpdatedAt.UTC().Format("2006-01-02 15:04"),
					ReadOnly:     true,
					SortTS:       &iso,
				}
			case PropCreatedBy:
				uid := r.Page.CreatedBy
				raw, _ := json.Marshal(uid)
				disp := uid
				if name := memberNameByID[strings.ToLower(uid)]; name != "" {
					disp = name
				}
				st := strings.ToLower(disp)
				pr.Cells[prop.ID] = ProjectedCell{
					PropertyID:   prop.ID,
					PropertyName: prop.Name,
					Type:         prop.Type,
					RawValue:     string(raw),
					Display:      disp,
					ReadOnly:     true,
					SortText:     &st,
				}
			case PropLastEditedBy:
				uid := r.Page.UpdatedBy
				raw, _ := json.Marshal(uid)
				disp := uid
				if name := memberNameByID[strings.ToLower(uid)]; name != "" {
					disp = name
				}
				st := strings.ToLower(disp)
				pr.Cells[prop.ID] = ProjectedCell{
					PropertyID:   prop.ID,
					PropertyName: prop.Name,
					Type:         prop.Type,
					RawValue:     string(raw),
					Display:      disp,
					ReadOnly:     true,
					SortText:     &st,
				}
			case PropRelation:
				var links []RelationLink
				var visibleIDs []string
				var titles []string
				tids := relsBySourceProp[r.Page.ID][prop.ID]
				for _, tid := range tids {
					ti, ok := targetInfos[tid]
					if !ok {
						continue
					}
					links = append(links, RelationLink{
						PageID:  ti.page.ID,
						Title:   ti.page.Title,
						RowCode: ti.rowCode,
					})
					visibleIDs = append(visibleIDs, ti.page.ID)
					titles = append(titles, ti.page.Title)
				}
				rawBytes, _ := json.Marshal(visibleIDs)
				if visibleIDs == nil {
					rawBytes = []byte("[]")
				}
				disp := strings.Join(titles, ", ")
				var stPtr *string
				if disp != "" {
					st := strings.ToLower(disp)
					stPtr = &st
				}
				existing := pr.Cells[prop.ID]
				pr.Cells[prop.ID] = ProjectedCell{
					PropertyID:   prop.ID,
					PropertyName: prop.Name,
					Type:         prop.Type,
					RawValue:     string(rawBytes),
					Display:      disp,
					Version:      existing.Version,
					Links:        links,
					SortText:     stPtr,
				}
			}
		}

		// Pass 2: rollups
		rollupVals := make(map[string]FormulaValue)
		for _, prop := range allProps {
			if prop.Type != PropRollup {
				continue
			}
			cfg := propCfgs[prop.ID]
			rcell, rfv := evaluateRollupCell(prop, cfg, relsBySourceProp[r.Page.ID][cfg.RelationPropertyID], targetInfos, targetCollProps, memberNameByID)
			pr.Cells[prop.ID] = rcell
			rollupVals[prop.ID] = rfv
		}

		// Pass 3: formulas (memoized with cycle/depth protection)
		formulaCache := make(map[string]FormulaValue)
		visiting := make(map[string]bool)
		var resolvePropByName func(name string, depth int) (FormulaValue, error)
		evalFormulaByProp := func(fp store.Property, depth int) (FormulaValue, error) {
			if cached, ok := formulaCache[fp.ID]; ok {
				return cached, nil
			}
			if visiting[fp.ID] || depth > 8 {
				return EmptyValue(), fmt.Errorf("%w: formula depth/cycle limit", ErrFormulaEval)
			}
			ast := formulaASTs[fp.ID]
			if ast == nil {
				return EmptyValue(), fmt.Errorf("%w: invalid formula", ErrFormulaSyntax)
			}
			visiting[fp.ID] = true
			defer delete(visiting, fp.ID)
			fv, err := ast.Eval(FormulaContext{
				Now: now,
				ResolveProp: func(refName string) (FormulaValue, error) {
					return resolvePropByName(refName, depth+1)
				},
			})
			if err != nil {
				return EmptyValue(), err
			}
			formulaCache[fp.ID] = fv
			return fv, nil
		}
		resolvePropByName = func(refName string, depth int) (FormulaValue, error) {
			p, ok := propByName[strings.ToLower(strings.TrimSpace(refName))]
			if !ok {
				return EmptyValue(), nil
			}
			if p.Type == PropFormula {
				return evalFormulaByProp(p, depth)
			}
			if p.Type == PropRollup {
				if rv, ok := rollupVals[p.ID]; ok {
					return rv, nil
				}
				return EmptyValue(), nil
			}
			return cellToFormulaValue(p, pr.Cells[p.ID]), nil
		}

		for _, prop := range allProps {
			if prop.Type != PropFormula {
				continue
			}
			cfg := propCfgs[prop.ID]
			fv, err := evalFormulaByProp(prop, 0)
			if err != nil {
				pr.Cells[prop.ID] = ProjectedCell{
					PropertyID:   prop.ID,
					PropertyName: prop.Name,
					Type:         prop.Type,
					RawValue:     "null",
					Display:      "",
					ReadOnly:     true,
				}
				continue
			}
			pr.Cells[prop.ID] = formulaValueToProjectedCell(prop, cfg, fv)
		}

		// Sync VisibleCells slice after all computed fields are populated.
		visCells := make([]ProjectedCell, len(visibleProps))
		for i, vp := range visibleProps {
			visCells[i] = pr.Cells[vp.ID]
		}
		pr.VisibleCells = visCells
		out = append(out, pr)
	}
	return out
}

func evaluateRollupCell(
	prop store.Property,
	cfg PropertyConfig,
	targetIDs []string,
	targetInfos map[string]targetRowInfo,
	targetCollProps map[string]map[string]store.Property,
	memberNameByID map[string]string,
) (ProjectedCell, FormulaValue) {
	agg := strings.ToLower(strings.TrimSpace(cfg.Aggregation))
	if agg == "" {
		agg = "count"
	}

	var visibleTargets []targetRowInfo
	for _, tid := range targetIDs {
		if ti, ok := targetInfos[tid]; ok {
			visibleTargets = append(visibleTargets, ti)
		}
	}

	cell := ProjectedCell{
		PropertyID:   prop.ID,
		PropertyName: prop.Name,
		Type:         prop.Type,
		RawValue:     "null",
		ReadOnly:     true,
	}

	setNum := func(n float64, disp string) (ProjectedCell, FormulaValue) {
		raw, _ := json.Marshal(n)
		cell.RawValue = string(raw)
		cell.SortNum = &n
		if disp != "" {
			cell.Display = disp
		} else {
			cell.Display = NumberValue(n).Format(cfg.NumberFormat, cfg.Currency)
		}
		return cell, NumberValue(n)
	}

	total := len(visibleTargets)
	if agg == "count" {
		return setNum(float64(total), strconv.Itoa(total))
	}

	var targetProp store.Property
	var hasTargetProp bool
	for _, ti := range visibleTargets {
		if ti.page.CollectionID != nil {
			if pm, ok := targetCollProps[*ti.page.CollectionID]; ok {
				if tp, ok := pm[cfg.TargetPropertyID]; ok {
					targetProp = tp
					hasTargetProp = true
					break
				}
			}
		}
	}

	nonEmptyCount := 0
	emptyCount := 0
	checkedCount := 0
	var nums []float64
	var originals []string

	for _, ti := range visibleTargets {
		rawVal, dispVal, numVal, hasNum, isChecked, isEmpty := extractTargetRowPropVal(ti, cfg.TargetPropertyID, targetProp, hasTargetProp, memberNameByID)
		_ = rawVal
		if isEmpty {
			emptyCount++
		} else {
			nonEmptyCount++
			if dispVal != "" {
				originals = append(originals, dispVal)
			}
		}
		if isChecked {
			checkedCount++
		}
		if hasNum {
			nums = append(nums, numVal)
		}
	}

	switch agg {
	case "count_values":
		return setNum(float64(nonEmptyCount), strconv.Itoa(nonEmptyCount))
	case "count_empty":
		return setNum(float64(emptyCount), strconv.Itoa(emptyCount))
	case "percent_checked":
		pct := 0.0
		if total > 0 {
			pct = math.Round(float64(checkedCount)/float64(total)*10000) / 100
		}
		return setNum(pct, formatPlainNumber(pct)+"%")
	case "percent_empty":
		pct := 0.0
		if total > 0 {
			pct = math.Round(float64(emptyCount)/float64(total)*10000) / 100
		}
		return setNum(pct, formatPlainNumber(pct)+"%")
	case "sum":
		sum := 0.0
		for _, n := range nums {
			sum += n
		}
		return setNum(sum, "")
	case "avg":
		if len(nums) == 0 {
			return cell, EmptyValue()
		}
		sum := 0.0
		for _, n := range nums {
			sum += n
		}
		return setNum(sum/float64(len(nums)), "")
	case "min":
		if len(nums) == 0 {
			return cell, EmptyValue()
		}
		best := nums[0]
		for _, n := range nums[1:] {
			if n < best {
				best = n
			}
		}
		return setNum(best, "")
	case "max":
		if len(nums) == 0 {
			return cell, EmptyValue()
		}
		best := nums[0]
		for _, n := range nums[1:] {
			if n > best {
				best = n
			}
		}
		return setNum(best, "")
	case "show_original":
		joined := strings.Join(originals, ", ")
		raw, _ := json.Marshal(joined)
		cell.RawValue = string(raw)
		cell.Display = joined
		if joined != "" {
			st := strings.ToLower(joined)
			cell.SortText = &st
		}
		return cell, StringValue(joined)
	default:
		return setNum(float64(total), strconv.Itoa(total))
	}
}

func extractTargetRowPropVal(
	ti targetRowInfo,
	targetPropID string,
	targetProp store.Property,
	hasTargetProp bool,
	memberNameByID map[string]string,
) (rawVal, disp string, num float64, hasNum, isChecked, isEmpty bool) {
	if targetPropID == "" {
		return "", ti.page.Title, 0, false, false, strings.TrimSpace(ti.page.Title) == ""
	}
	if hasTargetProp {
		switch targetProp.Type {
		case PropTitle:
			return "", ti.page.Title, 0, false, false, strings.TrimSpace(ti.page.Title) == ""
		case PropCreatedTime:
			d := ti.page.CreatedAt.UTC().Format("2006-01-02 15:04")
			return d, d, 0, false, false, false
		case PropLastEditedTime:
			d := ti.page.UpdatedAt.UTC().Format("2006-01-02 15:04")
			return d, d, 0, false, false, false
		case PropCreatedBy:
			u := memberNameByID[strings.ToLower(ti.page.CreatedBy)]
			if u == "" {
				u = ti.page.CreatedBy
			}
			return u, u, 0, false, false, u == ""
		case PropLastEditedBy:
			u := memberNameByID[strings.ToLower(ti.page.UpdatedBy)]
			if u == "" {
				u = ti.page.UpdatedBy
			}
			return u, u, 0, false, false, u == ""
		}
	}
	cv, ok := ti.cells[targetPropID]
	if !ok {
		return "null", "", 0, false, false, true
	}
	raw := strings.TrimSpace(cv.Value)
	if raw == "" || raw == "null" || raw == `""` || raw == "[]" || raw == "{}" {
		return raw, "", 0, false, false, true
	}
	if hasTargetProp {
		disp = FormatDisplayValue(targetProp, raw)
		if targetProp.Type == PropPerson {
			if name := memberNameByID[strings.ToLower(disp)]; name != "" {
				disp = name
			}
		}
	} else {
		disp = raw
	}
	if cv.SortNum != nil {
		num = *cv.SortNum
		hasNum = true
	} else {
		var f float64
		if json.Unmarshal([]byte(raw), &f) == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			num = f
			hasNum = true
		}
	}
	if raw == "true" {
		isChecked = true
	}
	return raw, disp, num, hasNum, isChecked, false
}

func cellToFormulaValue(prop store.Property, cell ProjectedCell) FormulaValue {
	raw := strings.TrimSpace(cell.RawValue)
	if raw == "" || raw == "null" {
		if prop.Type == PropCheckbox {
			return BoolValue(false)
		}
		return EmptyValue()
	}
	switch prop.Type {
	case PropNumber:
		var num float64
		if json.Unmarshal([]byte(raw), &num) == nil && !math.IsNaN(num) && !math.IsInf(num, 0) {
			return NumberValue(num)
		}
		return EmptyValue()
	case PropCheckbox:
		return BoolValue(raw == "true")
	case PropDate, PropCreatedTime, PropLastEditedTime:
		if strings.HasPrefix(raw, "{") {
			var dr DateRangeValue
			if json.Unmarshal([]byte(raw), &dr) == nil && dr.Start != "" {
				if t, ok := parseCellTime(dr.Start); ok {
					return DateValue(t)
				}
			}
		}
		var s string
		if json.Unmarshal([]byte(raw), &s) == nil {
			if t, ok := parseCellTime(s); ok {
				return DateValue(t)
			}
		}
		return EmptyValue()
	case PropRollup, PropFormula:
		if raw == "true" {
			return BoolValue(true)
		}
		if raw == "false" {
			return BoolValue(false)
		}
		var num float64
		if json.Unmarshal([]byte(raw), &num) == nil && !math.IsNaN(num) && !math.IsInf(num, 0) {
			return NumberValue(num)
		}
		if cell.SortTS != nil {
			if t, ok := parseCellTime(*cell.SortTS); ok {
				return DateValue(t)
			}
		}
		var s string
		if json.Unmarshal([]byte(raw), &s) == nil {
			if s == "" {
				return EmptyValue()
			}
			if t, ok := parseCellTime(s); ok && strings.ContainsAny(s, "-T:") {
				return DateValue(t)
			}
			return StringValue(s)
		}
		if cell.Display != "" {
			return StringValue(cell.Display)
		}
		return EmptyValue()
	default:
		if cell.Display != "" {
			return StringValue(cell.Display)
		}
		var s string
		if json.Unmarshal([]byte(raw), &s) == nil {
			if s == "" {
				return EmptyValue()
			}
			return StringValue(s)
		}
		return EmptyValue()
	}
}

func formulaValueToProjectedCell(prop store.Property, cfg PropertyConfig, fv FormulaValue) ProjectedCell {
	cell := ProjectedCell{
		PropertyID:   prop.ID,
		PropertyName: prop.Name,
		Type:         prop.Type,
		RawValue:     "null",
		ReadOnly:     true,
	}
	switch fv.Kind {
	case KindEmpty:
		return cell
	case KindNumber:
		n := fv.Num
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return cell
		}
		raw, _ := json.Marshal(n)
		cell.RawValue = string(raw)
		cell.SortNum = &n
		cell.Display = fv.Format(cfg.NumberFormat, cfg.Currency)
		return cell
	case KindBool:
		if fv.Bool {
			st := "1"
			sn := 1.0
			cell.RawValue = "true"
			cell.Display = "true"
			cell.SortText = &st
			cell.SortNum = &sn
		} else {
			st := "0"
			sn := 0.0
			cell.RawValue = "false"
			cell.Display = "false"
			cell.SortText = &st
			cell.SortNum = &sn
		}
		return cell
	case KindDate:
		if fv.Time.IsZero() {
			return cell
		}
		iso := fv.Time.UTC().Format("2006-01-02T15:04:05.000Z")
		raw, _ := json.Marshal(iso)
		cell.RawValue = string(raw)
		cell.SortTS = &iso
		cell.Display = fv.String()
		return cell
	default:
		raw, _ := json.Marshal(fv.Str)
		cell.RawValue = string(raw)
		cell.Display = fv.Str
		if fv.Str != "" {
			st := strings.ToLower(fv.Str)
			cell.SortText = &st
		}
		return cell
	}
}

func computeViewAggregations(aggSpecs map[string]string, props []store.Property, rows []ProjectedRow) map[string]AggregationResult {
	if len(aggSpecs) == 0 {
		return nil
	}
	propByID := make(map[string]store.Property, len(props))
	propCfgs := make(map[string]PropertyConfig, len(props))
	for _, p := range props {
		propByID[p.ID] = p
		cfg, _ := ParsePropertyConfig(p.Config)
		propCfgs[p.ID] = cfg
	}

	out := make(map[string]AggregationResult)
	for propID, rawFn := range aggSpecs {
		fn := strings.ToLower(strings.TrimSpace(rawFn))
		if fn == "" || fn == "none" {
			continue
		}
		if fn == "count" {
			fn = "count_all"
		}
		prop, ok := propByID[propID]
		if !ok {
			continue
		}
		cfg := propCfgs[propID]

		total := len(rows)
		if fn == "count_all" {
			v := float64(total)
			out[propID] = AggregationResult{Fn: fn, Value: &v, Display: strconv.Itoa(total)}
			continue
		}

		nonEmpty := 0
		empty := 0
		checked := 0
		var nums []float64
		for _, r := range rows {
			c := r.Cells[propID]
			raw := strings.TrimSpace(c.RawValue)
			isEmpty := raw == "" || raw == "null" || raw == `""` || raw == "[]" || raw == "{}"
			if isEmpty && prop.Type != PropTitle {
				empty++
			} else if isEmpty && strings.TrimSpace(r.Title) == "" {
				empty++
			} else {
				nonEmpty++
			}
			if raw == "true" {
				checked++
			}
			if c.SortNum != nil {
				nums = append(nums, *c.SortNum)
			}
		}

		switch fn {
		case "count_values":
			v := float64(nonEmpty)
			out[propID] = AggregationResult{Fn: fn, Value: &v, Display: strconv.Itoa(nonEmpty)}
		case "count_empty":
			v := float64(empty)
			out[propID] = AggregationResult{Fn: fn, Value: &v, Display: strconv.Itoa(empty)}
		case "percent_checked":
			pct := 0.0
			if total > 0 {
				pct = math.Round(float64(checked)/float64(total)*10000) / 100
			}
			out[propID] = AggregationResult{Fn: fn, Value: &pct, Display: formatPlainNumber(pct) + "%"}
		case "sum":
			sum := 0.0
			for _, n := range nums {
				sum += n
			}
			out[propID] = AggregationResult{Fn: fn, Value: &sum, Display: formatAggNumber(sum, cfg)}
		case "avg":
			if len(nums) == 0 {
				out[propID] = AggregationResult{Fn: fn, Display: "—"}
				continue
			}
			sum := 0.0
			for _, n := range nums {
				sum += n
			}
			avg := sum / float64(len(nums))
			out[propID] = AggregationResult{Fn: fn, Value: &avg, Display: formatAggNumber(avg, cfg)}
		case "min":
			if len(nums) == 0 {
				out[propID] = AggregationResult{Fn: fn, Display: "—"}
				continue
			}
			best := nums[0]
			for _, n := range nums[1:] {
				if n < best {
					best = n
				}
			}
			out[propID] = AggregationResult{Fn: fn, Value: &best, Display: formatAggNumber(best, cfg)}
		case "max":
			if len(nums) == 0 {
				out[propID] = AggregationResult{Fn: fn, Display: "—"}
				continue
			}
			best := nums[0]
			for _, n := range nums[1:] {
				if n > best {
					best = n
				}
			}
			out[propID] = AggregationResult{Fn: fn, Value: &best, Display: formatAggNumber(best, cfg)}
		case "median":
			if len(nums) == 0 {
				out[propID] = AggregationResult{Fn: fn, Display: "—"}
				continue
			}
			sort.Float64s(nums)
			mid := len(nums) / 2
			var med float64
			if len(nums)%2 == 1 {
				med = nums[mid]
			} else {
				med = (nums[mid-1] + nums[mid]) / 2
			}
			out[propID] = AggregationResult{Fn: fn, Value: &med, Display: formatAggNumber(med, cfg)}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func formatAggNumber(n float64, cfg PropertyConfig) string {
	rounded := math.Round(n*1e6) / 1e6
	if cfg.NumberFormat != "" && cfg.NumberFormat != "plain" {
		return NumberValue(rounded).Format(cfg.NumberFormat, cfg.Currency)
	}
	return formatPlainNumber(rounded)
}

func buildProjectedRow(
	r store.CollectionRow,
	allProps []store.Property,
	visibleProps []store.Property,
	statusProp *store.Property,
	statusCfg PropertyConfig,
	priorityProp, ownerProp, dueProp *store.Property,
	memberNameByID map[string]string,
) ProjectedRow {
	rowNum := 0
	if r.Page.RowNumber != nil {
		rowNum = *r.Page.RowNumber
	}

	cells := make(map[string]ProjectedCell, len(allProps))
	for _, prop := range allProps {
		cv, exists := r.Values[prop.ID]
		raw := "null"
		var ver int64
		if exists {
			raw = cv.Value
			ver = cv.Version
		} else if prop.Type == PropTitle {
			b, _ := json.Marshal(r.Page.Title)
			raw = string(b)
		}
		disp := FormatDisplayValue(prop, raw)
		if prop.Type == PropPerson && disp != "" && memberNameByID != nil {
			if name := memberNameByID[strings.ToLower(disp)]; name != "" {
				disp = name
			}
		}
		cells[prop.ID] = ProjectedCell{
			PropertyID:   prop.ID,
			PropertyName: prop.Name,
			Type:         prop.Type,
			RawValue:     raw,
			Display:      disp,
			Version:      ver,
			ReadOnly:     IsReadOnlyPropertyType(prop.Type),
			SortText:     cv.SortText,
			SortNum:      cv.SortNum,
			SortTS:       cv.SortTS,
		}
	}

	visCells := make([]ProjectedCell, len(visibleProps))
	for i, vp := range visibleProps {
		visCells[i] = cells[vp.ID]
	}

	var statusID, statusLabel, statusTone string
	if statusProp != nil {
		if sc, ok := cells[statusProp.ID]; ok {
			if sc.SortText != nil {
				statusID = *sc.SortText
			}
			statusLabel = sc.Display
			for _, o := range statusCfg.Options {
				if strings.EqualFold(o.ID, statusID) || strings.EqualFold(o.Label, statusLabel) {
					statusID = o.ID
					statusLabel = o.Label
					statusTone = o.Color
					break
				}
			}
		}
	}

	var priority string
	if priorityProp != nil {
		priority = cells[priorityProp.ID].Display
	}
	var ownerID string
	if ownerProp != nil {
		if oc, ok := cells[ownerProp.ID]; ok && oc.SortText != nil {
			ownerID = *oc.SortText
		}
	}
	var due string
	if dueProp != nil {
		due = cells[dueProp.ID].Display
	}

	return ProjectedRow{
		PageID:       r.Page.ID,
		RowCode:      r.RowCode,
		RowNumber:    rowNum,
		Slug:         r.Page.Slug,
		Title:        r.Page.Title,
		OrderKey:     r.Page.OrderKey,
		PageVersion:  r.Page.Version,
		CreatedAt:    r.Page.CreatedAt,
		UpdatedAt:    r.Page.UpdatedAt,
		CreatedBy:    r.Page.CreatedBy,
		UpdatedBy:    r.Page.UpdatedBy,
		StatusID:     statusID,
		StatusLabel:  statusLabel,
		StatusTone:   statusTone,
		Priority:     priority,
		OwnerID:      ownerID,
		DueDate:      due,
		Cells:        cells,
		VisibleCells: visCells,
	}
}

func buildBoardColumnsWithGlobalCounts(rows []ProjectedRow, groupProp *store.Property, globalCounts map[string]int, globalTotal int) []BoardColumn {
	if groupProp == nil {
		cnt := len(rows)
		if globalTotal > cnt {
			cnt = globalTotal
		}
		col := BoardColumn{
			Key:   "",
			Label: "All Items",
			Count: cnt,
			Rows:  rows,
		}
		if cnt == 0 {
			col.EmptyLabel = "No items"
		}
		return []BoardColumn{col}
	}

	cfg, _ := ParsePropertyConfig(groupProp.Config)
	cols := make([]BoardColumn, 0, len(cfg.Options)+1)
	colIdx := make(map[string]int, len(cfg.Options))
	for _, opt := range cfg.Options {
		colIdx[strings.ToLower(opt.ID)] = len(cols)
		cols = append(cols, BoardColumn{
			Key:   opt.ID,
			Label: opt.Label,
			Color: opt.Color,
		})
	}

	var uncategorized []ProjectedRow
	for _, r := range rows {
		cell := r.Cells[groupProp.ID]
		key := ""
		if cell.SortText != nil {
			key = strings.ToLower(*cell.SortText)
		}
		if idx, ok := colIdx[key]; ok {
			cols[idx].Rows = append(cols[idx].Rows, r)
		} else {
			uncategorized = append(uncategorized, r)
		}
	}

	uncatGlobal := len(uncategorized)
	if globalCounts != nil {
		uncatGlobal = 0
		for k, cnt := range globalCounts {
			if idx, ok := colIdx[strings.ToLower(k)]; ok {
				cols[idx].Count += cnt
			} else {
				uncatGlobal += cnt
			}
		}
	} else {
		for i := range cols {
			cols[i].Count = len(cols[i].Rows)
		}
	}

	for i := range cols {
		if cols[i].Count == 0 {
			cols[i].EmptyLabel = "No items"
		}
	}
	if uncatGlobal > 0 || len(uncategorized) > 0 || len(cols) == 0 {
		col := BoardColumn{
			Key:   "",
			Label: "Uncategorized",
			Count: uncatGlobal,
			Rows:  uncategorized,
		}
		if uncatGlobal == 0 {
			col.EmptyLabel = "No items"
		}
		cols = append(cols, col)
	}
	return cols
}

// ProjectRow loads and projects a single row page (kind='row') with its collection and properties for S10 Row Detail.
func (s *Service) ProjectRow(ctx context.Context, wsID, rowPageID string) (ProjectedRow, store.Collection, []store.Property, error) {
	return s.ProjectRowACL(ctx, wsID, rowPageID, nil)
}

// ProjectRowACL loads and projects a single row page with optional ACL filtering on relation/rollup targets.
func (s *Service) ProjectRowACL(ctx context.Context, wsID, rowPageID string, canViewRow func(store.Page) bool) (ProjectedRow, store.Collection, []store.Property, error) {
	rowPage, err := s.store.GetPageByID(ctx, wsID, rowPageID)
	if err != nil {
		return ProjectedRow{}, store.Collection{}, nil, mapStoreErr(err)
	}
	if rowPage.Kind != "row" || rowPage.CollectionID == nil || rowPage.DeletedAt != nil {
		return ProjectedRow{}, store.Collection{}, nil, ErrNotFound
	}
	coll, err := s.store.GetCollectionByID(ctx, wsID, *rowPage.CollectionID)
	if err != nil {
		return ProjectedRow{}, store.Collection{}, nil, mapStoreErr(err)
	}
	props, err := s.store.ListProperties(ctx, wsID, coll.ID)
	if err != nil {
		return ProjectedRow{}, store.Collection{}, nil, mapStoreErr(err)
	}

	cellsMap, err := s.store.ListRowCellValues(ctx, wsID, rowPageID)
	if err != nil {
		return ProjectedRow{}, store.Collection{}, nil, err
	}

	rowNum := 0
	if rowPage.RowNumber != nil {
		rowNum = *rowPage.RowNumber
	}
	rawRow := store.CollectionRow{
		Page:    rowPage,
		RowCode: fmt.Sprintf("%s-%03d", coll.RowIDPrefix, rowNum),
		Values:  cellsMap,
	}

	var statusProp, priorityProp, ownerProp, dueProp *store.Property
	for i := range props {
		p := props[i]
		if p.Type == PropStatus && statusProp == nil {
			statusProp = &props[i]
		}
		if p.Type == PropSelect && strings.EqualFold(p.Name, "priority") && priorityProp == nil {
			priorityProp = &props[i]
		}
		if p.Type == PropPerson && ownerProp == nil {
			ownerProp = &props[i]
		}
		if p.Type == PropDate && dueProp == nil {
			dueProp = &props[i]
		}
	}
	var statusCfg PropertyConfig
	if statusProp != nil {
		statusCfg, _ = ParsePropertyConfig(statusProp.Config)
	}
	memberNames := s.loadMemberNames(ctx, wsID)
	rows := s.hydrateAndProjectRows(ctx, wsID, coll, []store.CollectionRow{rawRow}, props, props,
		statusProp, statusCfg, priorityProp, ownerProp, dueProp, canViewRow, memberNames, s.nowUTC())
	return rows[0], coll, props, nil
}

// ListMyTasks returns live collection rows assigned to userID via a person property for Home "My Tasks".
func (s *Service) ListMyTasks(ctx context.Context, wsID, userID string, limit int) ([]store.AssignedTask, error) {
	tasks, err := s.store.ListUserAssignedTasks(ctx, wsID, userID, limit)
	return tasks, mapStoreErr(err)
}

// Templates CRUD

type CreateTemplateInput struct {
	WorkspaceID   string
	CollectionID  string
	Name          string
	Icon          string
	DefaultValues string
	BlocksJSON    string
	IsDefault     bool
	Position      string
	CreatedBy     *string
}

type UpdateTemplateInput struct {
	Name          *string
	Icon          *string
	DefaultValues *string
	BlocksJSON    *string
	IsDefault     *bool
	Position      *string
}

func (s *Service) ListTemplates(ctx context.Context, wsID, collectionID string) ([]store.CollectionTemplate, error) {
	list, err := s.store.ListCollectionTemplates(ctx, wsID, collectionID)
	return list, mapStoreErr(err)
}

func (s *Service) CreateTemplate(ctx context.Context, in CreateTemplateInput) (store.CollectionTemplate, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return store.CollectionTemplate{}, fmt.Errorf("%w: template name is required", ErrInvalidView)
	}
	if len([]rune(name)) > 120 {
		return store.CollectionTemplate{}, fmt.Errorf("%w: template name exceeds 120 characters", ErrInvalidView)
	}
	defVals := strings.TrimSpace(in.DefaultValues)
	if defVals == "" {
		defVals = "{}"
	} else {
		var tmp map[string]json.RawMessage
		if err := json.Unmarshal([]byte(defVals), &tmp); err != nil {
			return store.CollectionTemplate{}, fmt.Errorf("%w: invalid default_values JSON", ErrInvalidView)
		}
	}
	blocksJSON := strings.TrimSpace(in.BlocksJSON)
	if blocksJSON == "" {
		blocksJSON = "[]"
	} else if _, err := parseAndValidateTemplateBlocks(blocksJSON); err != nil {
		return store.CollectionTemplate{}, err
	}

	tpl, err := s.store.CreateCollectionTemplate(ctx, store.CreateCollectionTemplateInput{
		WorkspaceID:   in.WorkspaceID,
		CollectionID:  in.CollectionID,
		Name:          name,
		Icon:          in.Icon,
		DefaultValues: defVals,
		BlocksJSON:    blocksJSON,
		IsDefault:     in.IsDefault,
		Position:      in.Position,
		CreatedBy:     in.CreatedBy,
		Now:           s.nowUTC(),
	})
	return tpl, mapStoreErr(err)
}

func (s *Service) UpdateTemplate(ctx context.Context, wsID, templateID string, in UpdateTemplateInput) (store.CollectionTemplate, error) {
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" || len([]rune(n)) > 120 {
			return store.CollectionTemplate{}, fmt.Errorf("%w: invalid template name", ErrInvalidView)
		}
	}
	if in.DefaultValues != nil {
		dv := strings.TrimSpace(*in.DefaultValues)
		if dv != "" {
			var tmp map[string]json.RawMessage
			if err := json.Unmarshal([]byte(dv), &tmp); err != nil {
				return store.CollectionTemplate{}, fmt.Errorf("%w: invalid default_values JSON", ErrInvalidView)
			}
		}
	}
	if in.BlocksJSON != nil {
		if _, err := parseAndValidateTemplateBlocks(*in.BlocksJSON); err != nil {
			return store.CollectionTemplate{}, err
		}
	}
	tpl, err := s.store.UpdateCollectionTemplate(ctx, wsID, templateID, store.UpdateCollectionTemplateInput{
		Name:          in.Name,
		Icon:          in.Icon,
		DefaultValues: in.DefaultValues,
		BlocksJSON:    in.BlocksJSON,
		IsDefault:     in.IsDefault,
		Position:      in.Position,
		Now:           s.nowUTC(),
	})
	return tpl, mapStoreErr(err)
}

func (s *Service) DeleteTemplate(ctx context.Context, wsID, templateID string) error {
	return mapStoreErr(s.store.DeleteCollectionTemplateSoft(ctx, wsID, templateID, s.nowUTC()))
}

// FormulaPreviewResult describes the dry-run evaluation of a formula expression against a sample row.
type FormulaPreviewResult struct {
	Valid      bool     `json:"valid"`
	ResultType string   `json:"result_type,omitempty"`
	Display    string   `json:"display,omitempty"`
	PropRefs   []string `json:"prop_refs,omitempty"`
	SampleRow  string   `json:"sample_row,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// PreviewFormula parses expr and evaluates it against sampleRowID (or the first row in collectionID).
func (s *Service) PreviewFormula(ctx context.Context, wsID, collectionID, expr, sampleRowID string) (FormulaPreviewResult, error) {
	return s.PreviewFormulaACL(ctx, wsID, collectionID, expr, sampleRowID, nil)
}

// PreviewFormulaACL evaluates a formula preview while enforcing ACL visibility on sample/linked rows.
func (s *Service) PreviewFormulaACL(ctx context.Context, wsID, collectionID, expr, sampleRowID string, canViewRow func(store.Page) bool) (FormulaPreviewResult, error) {
	coll, err := s.store.GetCollectionByID(ctx, wsID, collectionID)
	if err != nil {
		return FormulaPreviewResult{}, mapStoreErr(err)
	}
	props, err := s.store.ListProperties(ctx, wsID, collectionID)
	if err != nil {
		return FormulaPreviewResult{}, mapStoreErr(err)
	}

	ast, parseErr := ParseFormula(expr)
	if parseErr != nil {
		return FormulaPreviewResult{Valid: false, Error: parseErr.Error()}, nil
	}

	var sampleProj ProjectedRow
	hasSample := false
	if strings.TrimSpace(sampleRowID) != "" {
		pr, rowColl, _, rerr := s.ProjectRowACL(ctx, wsID, strings.TrimSpace(sampleRowID), canViewRow)
		if rerr != nil {
			return FormulaPreviewResult{}, rerr
		}
		if rowColl.ID != coll.ID {
			return FormulaPreviewResult{}, ErrNotFound
		}
		sampleProj = pr
		hasSample = true
	} else {
		proj, perr := s.ProjectView(ctx, ProjectViewInput{
			WorkspaceID:  wsID,
			CollectionID: collectionID,
			Limit:        1,
			CanViewRow:   canViewRow,
		})
		if perr == nil && len(proj.Rows) > 0 {
			sampleProj = proj.Rows[0]
			hasSample = true
		}
	}

	propByName := make(map[string]store.Property, len(props))
	for _, p := range props {
		propByName[strings.ToLower(strings.TrimSpace(p.Name))] = p
	}

	fv, evalErr := ast.Eval(FormulaContext{
		Now: s.nowUTC(),
		ResolveProp: func(name string) (FormulaValue, error) {
			if !hasSample {
				return EmptyValue(), nil
			}
			p, ok := propByName[strings.ToLower(strings.TrimSpace(name))]
			if !ok {
				return EmptyValue(), nil
			}
			return cellToFormulaValue(p, sampleProj.Cells[p.ID]), nil
		},
	})
	if evalErr != nil {
		return FormulaPreviewResult{
			Valid:     false,
			PropRefs:  ast.PropRefs,
			SampleRow: sampleProj.PageID,
			Error:     evalErr.Error(),
		}, nil
	}
	return FormulaPreviewResult{
		Valid:      true,
		ResultType: fv.Kind.String(),
		Display:    fv.String(),
		PropRefs:   ast.PropRefs,
		SampleRow:  sampleProj.PageID,
	}, nil
}

// ExportCollectionCSV exports ACL-visible, view-filtered rows of collectionID as RFC 4180 CSV bytes.
func (s *Service) ExportCollectionCSV(
	ctx context.Context,
	wsID, collectionID, viewIDOrSlug, viewerUserID, baseURL string,
	canViewRow func(store.Page) bool,
) ([]byte, string, error) {
	_ = baseURL
	in := ProjectViewInput{
		WorkspaceID:  wsID,
		CollectionID: collectionID,
		ViewerUserID: viewerUserID,
		Limit:        200,
		CanViewRow:   canViewRow,
	}
	if viewIDOrSlug != "" {
		if ids.IsValid(viewIDOrSlug) {
			in.ViewID = viewIDOrSlug
		} else {
			in.ViewSlug = viewIDOrSlug
		}
	}

	first, err := s.ProjectView(ctx, in)
	if err != nil {
		return nil, "", err
	}

	allRows := append([]ProjectedRow(nil), first.Rows...)
	cur := first.NextCursor
	for first.HasMore && cur != "" {
		in.Cursor = cur
		nextProj, nerr := s.ProjectView(ctx, in)
		if nerr != nil {
			return nil, "", nerr
		}
		allRows = append(allRows, nextProj.Rows...)
		if !nextProj.HasMore || nextProj.NextCursor == "" || len(allRows) >= 10000 {
			break
		}
		cur = nextProj.NextCursor
	}

	visProps := first.VisibleProperties
	if len(visProps) == 0 {
		visProps = first.Properties
	}
	headers := make([]string, 0, len(visProps)+1)
	headers = append(headers, "ID")
	for _, vp := range visProps {
		headers = append(headers, vp.Name)
	}

	csvRows := make([][]CSVCell, 0, len(allRows))
	for _, r := range allRows {
		rec := make([]CSVCell, 0, len(visProps)+1)
		rec = append(rec, CSVCell{Text: r.RowCode, Numeric: false})
		for _, vp := range visProps {
			cell := r.Cells[vp.ID]
			isNum := false
			if vp.Type == PropNumber {
				isNum = cell.SortNum != nil
			} else if (vp.Type == PropRollup || vp.Type == PropFormula) && cell.SortNum != nil {
				var f float64
				if json.Unmarshal([]byte(cell.RawValue), &f) == nil {
					isNum = true
				}
			}
			rec = append(rec, CSVCell{Text: cell.Display, Numeric: isNum})
		}
		csvRows = append(csvRows, rec)
	}

	var buf bytes.Buffer
	if err := WriteCSV(&buf, headers, csvRows); err != nil {
		return nil, "", err
	}

	slug := sanitizeExportFilename(first.Collection.Name)
	if slug == "" {
		slug = "collection"
	}
	return buf.Bytes(), slug + ".csv", nil
}

func sanitizeExportFilename(name string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// ImportCSVInput configures CSV import into a new or existing collection.
type ImportCSVInput struct {
	WorkspaceID  string
	ParentPageID *string
	CollectionID string
	Title        string
	ActorID      string
	CSVData      []byte
}

// CSVRowError describes a single row/cell validation or creation failure during CSV import.
type CSVRowError struct {
	Row    int    `json:"row"`
	Column string `json:"column,omitempty"`
	Value  string `json:"value,omitempty"`
	Reason string `json:"reason"`
}

// ImportCSVResult summarizes a CSV import operation.
type ImportCSVResult struct {
	Collection   store.Collection `json:"collection"`
	HostPage     store.Page       `json:"host_page"`
	CreatedProps int              `json:"created_props"`
	ImportedRows int              `json:"imported_rows"`
	SkippedRows  int              `json:"skipped_rows"`
	RowErrors    []CSVRowError    `json:"row_errors,omitempty"`
}

const maxCSVRowErrors = 50

func truncateCSVErrVal(s string) string {
	r := []rune(s)
	if len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}

// ImportCollectionCSV parses CSVData, infers/creates properties, and imports validated rows.
func (s *Service) ImportCollectionCSV(ctx context.Context, in ImportCSVInput) (ImportCSVResult, error) {
	parsed, err := ParseAndInferCSV(bytes.NewReader(in.CSVData), MaxCSVImportBytes, MaxCSVImportRows, MaxCSVImportCols)
	if err != nil {
		return ImportCSVResult{}, fmt.Errorf("%w: %v", ErrInvalidView, err)
	}

	var coll store.Collection
	var hostPage store.Page
	var existingProps []store.Property
	createdProps := 0

	if strings.TrimSpace(in.CollectionID) != "" {
		coll, err = s.store.GetCollectionByID(ctx, in.WorkspaceID, strings.TrimSpace(in.CollectionID))
		if err != nil {
			return ImportCSVResult{}, mapStoreErr(err)
		}
		hostPage, err = s.store.GetPageByID(ctx, in.WorkspaceID, coll.PageID)
		if err != nil {
			return ImportCSVResult{}, mapStoreErr(err)
		}
		existingProps, err = s.store.ListProperties(ctx, in.WorkspaceID, coll.ID)
		if err != nil {
			return ImportCSVResult{}, mapStoreErr(err)
		}
	} else {
		title := strings.TrimSpace(in.Title)
		if title == "" {
			title = "Imported Database"
		}
		coll, hostPage, err = s.store.CreateCollection(ctx, store.CreateCollectionInput{
			WorkspaceID:  in.WorkspaceID,
			ParentPageID: in.ParentPageID,
			Name:         title,
			RowIDPrefix:  "IMP",
			Template:     "blank",
			CreatedBy:    in.ActorID,
		})
		if err != nil {
			return ImportCSVResult{}, mapStoreErr(err)
		}
		existingProps, err = s.store.ListProperties(ctx, in.WorkspaceID, coll.ID)
		if err != nil {
			return ImportCSVResult{}, mapStoreErr(err)
		}
		// Remove seeded non-title columns ("Category", "Notes") from blank template so imported schema matches CSV.
		for _, ep := range existingProps {
			if ep.Type != PropTitle {
				_ = s.store.DeletePropertySoft(ctx, in.WorkspaceID, ep.ID, s.nowUTC())
			}
		}
		existingProps, err = s.store.ListProperties(ctx, in.WorkspaceID, coll.ID)
		if err != nil {
			return ImportCSVResult{}, mapStoreErr(err)
		}
	}

	propByName := make(map[string]store.Property, len(existingProps))
	var titleProp *store.Property
	for i := range existingProps {
		propByName[strings.ToLower(strings.TrimSpace(existingProps[i].Name))] = existingProps[i]
		if existingProps[i].Type == PropTitle && titleProp == nil {
			titleProp = &existingProps[i]
		}
	}

	colPropMap := make(map[string]store.Property, len(parsed.Columns))
	for _, col := range parsed.Columns {
		if col.Type == PropTitle && strings.TrimSpace(in.CollectionID) == "" && titleProp != nil {
			if !strings.EqualFold(titleProp.Name, col.Name) {
				if upd, uerr := s.store.UpdateProperty(ctx, in.WorkspaceID, titleProp.ID, col.Name, "", ""); uerr == nil {
					*titleProp = upd
					propByName[strings.ToLower(col.Name)] = upd
				}
			}
			colPropMap[col.Name] = *titleProp
			continue
		}
		if existing, ok := propByName[strings.ToLower(strings.TrimSpace(col.Name))]; ok {
			colPropMap[col.Name] = existing
			continue
		}
		newType := col.Type
		if newType == PropTitle && titleProp != nil {
			newType = PropText
		}
		cfgJSON := "{}"
		if newType == PropNumber && col.NumberFormat == "percent" {
			b, _ := json.Marshal(PropertyConfig{NumberFormat: "percent"})
			cfgJSON = string(b)
		} else if newType == PropSelect && len(col.Options) > 0 {
			opts := make([]PropertyOption, 0, len(col.Options))
			usedOptIDs := make(map[string]bool, len(col.Options))
			palette := []string{"slate", "amber", "sage", "accent"}
			for i, lbl := range col.Options {
				oid := sanitizeExportFilename(lbl)
				if oid == "" {
					oid = fmt.Sprintf("opt_%d", i+1)
				}
				base := oid
				for suf := 2; usedOptIDs[oid]; suf++ {
					oid = fmt.Sprintf("%s_%d", base, suf)
				}
				usedOptIDs[oid] = true
				opts = append(opts, PropertyOption{ID: oid, Label: lbl, Color: palette[i%len(palette)]})
			}
			b, _ := json.Marshal(PropertyConfig{Options: opts})
			cfgJSON = string(b)
		}
		created, cerr := s.CreateProperty(ctx, in.WorkspaceID, coll.ID, col.Name, newType, cfgJSON)
		if cerr != nil {
			return ImportCSVResult{}, cerr
		}
		createdProps++
		colPropMap[col.Name] = created
		propByName[strings.ToLower(strings.TrimSpace(created.Name))] = created
	}

	// Auto-add unseen select/status/multi_select options on existing collections when options are configured.
	if strings.TrimSpace(in.CollectionID) != "" {
		palette := []string{"slate", "amber", "sage", "accent"}
		for _, col := range parsed.Columns {
			prop := colPropMap[col.Name]
			if prop.Type != PropSelect && prop.Type != PropStatus && prop.Type != PropMultiSelect {
				continue
			}
			cfg, perr := ParsePropertyConfig(prop.Config)
			if perr != nil || len(cfg.Options) == 0 {
				continue
			}
			known := make(map[string]bool, len(cfg.Options)*2)
			usedIDs := make(map[string]bool, len(cfg.Options))
			for _, o := range cfg.Options {
				known[strings.ToLower(strings.TrimSpace(o.ID))] = true
				known[strings.ToLower(strings.TrimSpace(o.Label))] = true
				usedIDs[o.ID] = true
			}
			added := false
			for _, rowMap := range parsed.Rows {
				rawStr := strings.TrimSpace(rowMap[col.Name])
				if rawStr == "" {
					continue
				}
				var candidates []string
				if prop.Type == PropMultiSelect {
					for _, part := range strings.Split(rawStr, ",") {
						if t := strings.TrimSpace(part); t != "" {
							candidates = append(candidates, t)
						}
					}
				} else {
					candidates = []string{rawStr}
				}
				for _, cand := range candidates {
					if validateCellString(cand, false, 80) != nil {
						continue
					}
					key := strings.ToLower(cand)
					if known[key] {
						continue
					}
					oid := sanitizeExportFilename(cand)
					if oid == "" {
						oid = fmt.Sprintf("opt_%d", len(cfg.Options)+1)
					}
					base := oid
					for suf := 2; usedIDs[oid]; suf++ {
						oid = fmt.Sprintf("%s_%d", base, suf)
					}
					usedIDs[oid] = true
					known[key] = true
					known[strings.ToLower(oid)] = true
					cfg.Options = append(cfg.Options, PropertyOption{
						ID:    oid,
						Label: cand,
						Color: palette[len(cfg.Options)%len(palette)],
					})
					added = true
				}
			}
			if added {
				nb, _ := json.Marshal(cfg)
				if upd, uerr := s.store.UpdateProperty(ctx, in.WorkspaceID, prop.ID, "", string(nb), ""); uerr == nil {
					colPropMap[col.Name] = upd
				}
			}
		}
	}

	importedRows := 0
	skippedRows := 0
	var rowErrors []CSVRowError
	addRowErr := func(rowNum int, colName, val, reason string) {
		if len(rowErrors) >= maxCSVRowErrors {
			return
		}
		rowErrors = append(rowErrors, CSVRowError{
			Row:    rowNum,
			Column: colName,
			Value:  truncateCSVErrVal(val),
			Reason: reason,
		})
	}

	for rIdx, rowMap := range parsed.Rows {
		rowTitle := ""
		initVals := make(map[string]json.RawMessage)
		rowInvalid := false

		for _, col := range parsed.Columns {
			rawStr := strings.TrimSpace(rowMap[col.Name])
			prop := colPropMap[col.Name]
			if IsReadOnlyPropertyType(prop.Type) {
				continue
			}
			if prop.Type == PropTitle {
				if rawStr == "" {
					rawStr = fmt.Sprintf("Untitled %d", rIdx+1)
				}
				rowTitle = rawStr
				b, _ := json.Marshal(rawStr)
				initVals[prop.ID] = b
				continue
			}
			if rawStr == "" {
				continue
			}
			rawJSON, convErr := csvValueToJSON(prop, rawStr)
			if convErr != nil {
				rowInvalid = true
				addRowErr(rIdx+1, col.Name, rawStr, convErr.Error())
				break
			}
			if _, _, verr := ValidateCellValue(prop, rawJSON); verr != nil {
				rowInvalid = true
				addRowErr(rIdx+1, col.Name, rawStr, verr.Error())
				break
			}
			initVals[prop.ID] = rawJSON
		}

		if rowInvalid {
			skippedRows++
			continue
		}
		if rowTitle == "" {
			rowTitle = fmt.Sprintf("Row %d", rIdx+1)
		}
		if _, rerr := s.CreateRow(ctx, CreateRowInput{
			WorkspaceID:   in.WorkspaceID,
			CollectionID:  coll.ID,
			Title:         rowTitle,
			ActorID:       in.ActorID,
			InitialValues: initVals,
		}); rerr != nil {
			skippedRows++
			addRowErr(rIdx+1, "", rowTitle, rerr.Error())
			continue
		}
		importedRows++
	}

	return ImportCSVResult{
		Collection:   coll,
		HostPage:     hostPage,
		CreatedProps: createdProps,
		ImportedRows: importedRows,
		SkippedRows:  skippedRows,
		RowErrors:    rowErrors,
	}, nil
}

func csvValueToJSON(prop store.Property, val string) (json.RawMessage, error) {
	switch prop.Type {
	case PropCheckbox:
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "true", "yes", "1":
			return json.RawMessage("true"), nil
		case "false", "no", "0":
			return json.RawMessage("false"), nil
		default:
			return nil, fmt.Errorf("%w: invalid boolean (expected true/false)", ErrInvalidCellValue)
		}
	case PropNumber:
		f, _, ok := parseCSVNumber(val)
		if !ok {
			return nil, fmt.Errorf("%w: invalid number", ErrInvalidCellValue)
		}
		b, _ := json.Marshal(f)
		return b, nil
	case PropDate:
		if norm, _, ok := parseCSVDateToken(val); ok {
			b, _ := json.Marshal(norm)
			return b, nil
		}
		if left, right, ok := splitCSVDateRange(val); ok {
			s1, t1, ok1 := parseCSVDateToken(left)
			s2, t2, ok2 := parseCSVDateToken(right)
			if ok1 && ok2 && !t2.Before(t1) {
				b, _ := json.Marshal(DateRangeValue{Start: s1, End: s2})
				return b, nil
			}
		}
		return nil, fmt.Errorf("%w: invalid date (expected YYYY-MM-DD)", ErrInvalidCellValue)
	case PropMultiSelect:
		parts := strings.Split(val, ",")
		clean := make([]string, 0, len(parts))
		for _, p := range parts {
			if t := strings.TrimSpace(p); t != "" {
				clean = append(clean, t)
			}
		}
		b, _ := json.Marshal(clean)
		return b, nil
	default:
		b, _ := json.Marshal(val)
		return b, nil
	}
}

func (s *Service) queryCollectionRowsACLFiltered(
	ctx context.Context,
	in store.QueryCollectionRowsInput,
	canViewRow func(store.Page) bool,
) (store.QueryCollectionRowsResult, error) {
	const batchLimit = 200
	const maxScanBatches = 100

	limit := in.Limit
	if limit <= 0 || limit > 200 {
		limit = 200
	}

	var boardCounts map[string]int
	if in.GroupPropertyID != "" {
		boardCounts = make(map[string]int)
	}

	var window []store.CollectionRow
	var totalBeforeQF, filteredTotal int
	hasMore := false

	if strings.TrimSpace(in.Cursor) == "" {
		cur := ""
		for batch := 0; batch < maxScanBatches; batch++ {
			qIn := in
			qIn.QuickFilter = FilterAll
			qIn.GroupPropertyID = ""
			qIn.Limit = batchLimit
			qIn.Cursor = cur
			res, err := s.store.QueryCollectionRows(ctx, qIn)
			if err != nil {
				return store.QueryCollectionRowsResult{}, err
			}
			for _, r := range res.Rows {
				if !canViewRow(r.Page) {
					continue
				}
				totalBeforeQF++
				if !rowMatchesQuickFilter(r, in.QuickFilter, in.StatusPropertyID) {
					continue
				}
				filteredTotal++
				if boardCounts != nil {
					gKey := ""
					if cv, ok := r.Values[in.GroupPropertyID]; ok && cv.SortText != nil {
						gKey = strings.ToLower(*cv.SortText)
					}
					boardCounts[gKey]++
				}
				if len(window) < limit {
					window = append(window, r)
				} else {
					hasMore = true
				}
			}
			if !res.HasMore || res.NextCursor == "" {
				break
			}
			cur = res.NextCursor
		}
	} else {
		cur := in.Cursor
		for batch := 0; batch < maxScanBatches; batch++ {
			qIn := in
			qIn.GroupPropertyID = ""
			qIn.Limit = batchLimit
			qIn.Cursor = cur
			res, err := s.store.QueryCollectionRows(ctx, qIn)
			if err != nil {
				return store.QueryCollectionRowsResult{}, err
			}
			for _, r := range res.Rows {
				if !canViewRow(r.Page) {
					continue
				}
				if len(window) < limit {
					window = append(window, r)
				} else {
					hasMore = true
					break
				}
			}
			if hasMore || !res.HasMore || res.NextCursor == "" {
				break
			}
			cur = res.NextCursor
		}

		curAll := ""
		for batch := 0; batch < maxScanBatches; batch++ {
			qIn := in
			qIn.QuickFilter = FilterAll
			qIn.GroupPropertyID = ""
			qIn.Limit = batchLimit
			qIn.Cursor = curAll
			res, err := s.store.QueryCollectionRows(ctx, qIn)
			if err != nil {
				return store.QueryCollectionRowsResult{}, err
			}
			for _, r := range res.Rows {
				if !canViewRow(r.Page) {
					continue
				}
				totalBeforeQF++
				if !rowMatchesQuickFilter(r, in.QuickFilter, in.StatusPropertyID) {
					continue
				}
				filteredTotal++
				if boardCounts != nil {
					gKey := ""
					if cv, ok := r.Values[in.GroupPropertyID]; ok && cv.SortText != nil {
						gKey = strings.ToLower(*cv.SortText)
					}
					boardCounts[gKey]++
				}
			}
			if !res.HasMore || res.NextCursor == "" {
				break
			}
			curAll = res.NextCursor
		}
	}

	var nextCursor string
	if hasMore && len(window) > 0 {
		if len(in.Sorts) > 0 {
			nextCursor = encodeMultiSortCollectionRowCursor(in.Sorts, in.StatusOptionIDs, window[len(window)-1])
		} else {
			nextCursor = encodeCollectionRowCursor(in.SortKind, in.SortPropertyID, in.StatusOptionIDs, window[len(window)-1])
		}
	}

	return store.QueryCollectionRowsResult{
		Rows:          window,
		TotalBeforeQF: totalBeforeQF,
		FilteredTotal: filteredTotal,
		BoardCounts:   boardCounts,
		HasMore:       hasMore,
		NextCursor:    nextCursor,
	}, nil
}

func rowMatchesQuickFilter(r store.CollectionRow, quickFilter, statusPropID string) bool {
	if statusPropID == "" || (quickFilter != FilterDone && quickFilter != FilterActive) {
		return true
	}
	cv, ok := r.Values[statusPropID]
	isDone := ok && cv.SortText != nil && strings.EqualFold(*cv.SortText, "done")
	if quickFilter == FilterDone {
		return isDone
	}
	return !isDone
}

func encodeMultiSortCollectionRowCursor(sorts []store.CollectionSortRule, statusOptionIDs []string, r store.CollectionRow) string {
	type part struct {
		Null bool    `json:"n,omitempty"`
		Num  float64 `json:"f,omitempty"`
		Str  string  `json:"s,omitempty"`
	}
	type payload struct {
		Keys     []part `json:"k"`
		OrderKey string `json:"o"`
	}
	parts := make([]part, len(sorts))
	for i, sr := range sorts {
		switch strings.ToLower(strings.TrimSpace(sr.Kind)) {
		case "id":
			rn := 0
			if r.Page.RowNumber != nil {
				rn = *r.Page.RowNumber
			}
			parts[i].Num = float64(rn)
		case "number":
			cv, ok := r.Values[sr.PropertyID]
			if !ok || cv.SortNum == nil {
				parts[i].Null = true
			} else {
				parts[i].Num = *cv.SortNum
			}
		case "checkbox":
			cv, ok := r.Values[sr.PropertyID]
			if ok && cv.SortNum != nil {
				parts[i].Num = *cv.SortNum
			}
		case "status":
			cv, ok := r.Values[sr.PropertyID]
			rank := -1
			if ok && cv.SortText != nil && *cv.SortText != "" {
				needle := strings.ToLower(*cv.SortText)
				if len(statusOptionIDs) > 0 {
					for idx, oid := range statusOptionIDs {
						if strings.ToLower(oid) == needle {
							rank = idx
							break
						}
					}
				} else {
					switch needle {
					case "todo":
						rank = 0
					case "doing":
						rank = 1
					case "done":
						rank = 2
					}
				}
			}
			if rank < 0 {
				parts[i].Null = true
			} else {
				parts[i].Num = float64(rank)
			}
		case "date":
			cv, ok := r.Values[sr.PropertyID]
			if !ok || cv.SortTS == nil || *cv.SortTS == "" {
				parts[i].Null = true
			} else {
				parts[i].Str = *cv.SortTS
			}
		case "created_time":
			parts[i].Str = r.Page.CreatedAt.UTC().Format("2006-01-02T15:04:05.000Z")
		case "last_edited_time":
			parts[i].Str = r.Page.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z")
		case "title":
			if r.Page.Title == "" {
				parts[i].Null = true
			} else {
				parts[i].Str = strings.ToLower(r.Page.Title)
			}
		case "created_by":
			parts[i].Str = r.Page.CreatedBy
		case "last_edited_by":
			parts[i].Str = r.Page.UpdatedBy
		default:
			cv, ok := r.Values[sr.PropertyID]
			if !ok || cv.SortText == nil || *cv.SortText == "" {
				parts[i].Null = true
			} else {
				parts[i].Str = strings.ToLower(*cv.SortText)
			}
		}
	}
	b, _ := json.Marshal(payload{Keys: parts, OrderKey: r.Page.OrderKey})
	return ids.EncodeCursor(string(b), r.Page.ID)
}

func encodeCollectionRowCursor(sortKind, sortPropID string, statusOptionIDs []string, r store.CollectionRow) string {
	rn := 0
	if r.Page.RowNumber != nil {
		rn = *r.Page.RowNumber
	}
	isNull := false
	var numVal float64
	var strVal string

	switch sortKind {
	case "status":
		cv, ok := r.Values[sortPropID]
		if !ok || cv.SortText == nil || *cv.SortText == "" {
			isNull = true
		} else {
			needle := strings.ToLower(*cv.SortText)
			foundRank := -1
			if len(statusOptionIDs) > 0 {
				for i, oid := range statusOptionIDs {
					if strings.ToLower(oid) == needle {
						foundRank = i
						break
					}
				}
			} else {
				switch needle {
				case "todo":
					foundRank = 0
				case "doing":
					foundRank = 1
				case "done":
					foundRank = 2
				}
			}
			if foundRank < 0 {
				isNull = true
			} else {
				numVal = float64(foundRank)
			}
		}
	case "number":
		cv, ok := r.Values[sortPropID]
		if !ok || cv.SortNum == nil {
			isNull = true
		} else {
			numVal = *cv.SortNum
		}
	case "checkbox":
		cv, ok := r.Values[sortPropID]
		if ok && cv.SortNum != nil {
			numVal = *cv.SortNum
		}
	case "date":
		cv, ok := r.Values[sortPropID]
		if !ok || cv.SortTS == nil || *cv.SortTS == "" {
			isNull = true
		} else {
			strVal = *cv.SortTS
		}
	case "title":
		if r.Page.Title == "" {
			isNull = true
		} else {
			strVal = strings.ToLower(r.Page.Title)
		}
	case "text":
		cv, ok := r.Values[sortPropID]
		if !ok || cv.SortText == nil || *cv.SortText == "" {
			isNull = true
		} else {
			strVal = strings.ToLower(*cv.SortText)
		}
	default: // "id"
		numVal = float64(rn)
	}

	nullFlag := "0"
	if isNull {
		nullFlag = "1"
	}
	valPart := strVal
	if sortKind == "number" || sortKind == "checkbox" || sortKind == "id" || sortKind == "status" {
		if !isNull {
			valPart = strconv.FormatFloat(numVal, 'g', -1, 64)
		} else {
			valPart = ""
		}
	}
	key := fmt.Sprintf("%s|%d|%s", nullFlag, rn, valPart)
	return ids.EncodeCursor(key, r.Page.ID)
}
