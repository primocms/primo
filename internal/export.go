package internal

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"
)

// ExportedSite represents the top-level export metadata.
//
// Host is deliberately absent: it's deploy-target config (per-environment,
// not part of the portable site export). The DB column sites.host remains
// authoritative for routing; deploy/push tooling reads it from there.
type ExportedSite struct {
	Name       string `json:"name" yaml:"name"`
	SiteID     string `json:"site_id" yaml:"site_id"`
	Group      string `json:"group,omitempty" yaml:"group,omitempty"`
	ExportedAt string `json:"exported_at" yaml:"exported_at"`
	Version    string `json:"version" yaml:"version"`
}

// ExportedBlockConfig represents a block's config.yaml — the small file
// holding system-stamped _id plus the block's display name. Reserved for
// future block-level metadata (description, icon, category, etc.).
type ExportedBlockConfig struct {
	ID   string `json:"_id" yaml:"_id"`
	Name string `json:"name" yaml:"name"`
}

// ExportedBlockFields is a bare top-level list of field definitions written
// to blocks/{name}/fields.yaml. Fields is []interface{} (not
// []map[string]interface{}) so the export side can emit each field as an
// *orderedMap with canonical key order; on import, each entry is asserted
// to map[string]interface{}.
type ExportedBlockFields []interface{}

// ExportedPageType represents a page type's config.yaml. Page-level field
// definitions live in a sibling fields.yaml (ExportedPageTypeFields), not
// here — this file is just the page type's stable identity and editor
// metadata (icon, color, allowed_blocks).
type ExportedPageType struct {
	ID            string   `json:"_id" yaml:"_id"`
	Name          string   `json:"name" yaml:"name"`
	Icon          string   `json:"icon,omitempty" yaml:"icon,omitempty"`
	Color         string   `json:"color,omitempty" yaml:"color,omitempty"`
	AllowedBlocks []string `json:"allowed_blocks,omitempty" yaml:"allowed_blocks,omitempty"`
}

// ExportedPageTypeFields is the bare-list page-type fields.yaml — same shape
// as block fields.yaml and site/fields.yaml.
type ExportedPageTypeFields []interface{}

// ExportedLayout represents a page type's layout (header/body/footer sections).
// Body sections are seed defaults for newly created pages of this type — they are
// copied onto a page's own sections at creation, not rendered from the layout.
type ExportedLayout struct {
	Header        []ExportedLayoutSection `yaml:"header,omitempty"`
	Body          []ExportedLayoutSection `yaml:"body,omitempty"`
	Footer        []ExportedLayoutSection `yaml:"footer,omitempty"`
	AllowedBlocks []string                `yaml:"allowed_blocks,omitempty"`
}

// emptyLayoutTemplate is what we write to page-types/<key>/layout.yaml when
// the page type has no header/body/footer sections defined. The whole thing is
// commented so it doubles as inline documentation showing what's possible
// without becoming live config.
const emptyLayoutTemplate = `# Sections shared by every page of this type. Add blocks here to render
# the same header/footer across all pages of this type. Body sections are
# seeded onto each newly created page of this type (and locked when the type
# has no allowed_blocks).
#
# header:
#   - block: site-header
# body:
#   - block: hero
# footer:
#   - block: site-footer
`

type ExportedLayoutSection struct {
	Block   string                 `yaml:"block"`
	Content map[string]interface{} `yaml:"content,omitempty"`
}

// ExportedPage represents a page's content
type ExportedPage struct {
	ID       string                   `json:"_id" yaml:"_id"`
	Name     string                   `json:"name" yaml:"name"`
	Slug     string                   `json:"slug,omitempty" yaml:"slug,omitempty"`
	PageType string                   `json:"page_type" yaml:"page_type"`
	Content  map[string]interface{}   `json:"content,omitempty" yaml:"content,omitempty"`
	Fields   map[string]interface{}   `json:"fields,omitempty" yaml:"fields,omitempty"`
	Sections []map[string]interface{} `json:"sections,omitempty" yaml:"sections,omitempty"`
	FilePath string                   `json:"-" yaml:"-"` // Internal: source file path for error messages
}

func normalizeExportedFieldConfig(value interface{}) interface{} {
	if value == nil {
		return nil
	}

	if str, ok := value.(string); ok && strings.TrimSpace(str) == "" {
		return nil
	}

	return value
}

// ExportedSiteConfig represents site-wide configuration.
// See ExportedBlock for the rationale on Fields being []interface{}.
type ExportedSiteConfig struct {
	Fields  []interface{}          `json:"fields,omitempty"`
	Content map[string]interface{} `json:"content,omitempty"`
}

func RegisterExportEndpoint(pb *pocketbase.PocketBase) error {
	pb.OnServe().BindFunc(func(serveEvent *core.ServeEvent) error {
		serveEvent.Router.GET("/api/primo/export/{siteId}", func(e *core.RequestEvent) error {
			siteId := e.Request.PathValue("siteId")
			if siteId == "" {
				return e.BadRequestError("Missing site ID", nil)
			}

			// Allow unauthenticated access from localhost (for primo dev)
			isLocal := IsLocalhost(e)

			if e.Auth == nil && !isLocal {
				return e.UnauthorizedError("Authentication required", nil)
			}

			// Find the site
			site, err := pb.FindRecordById("sites", siteId)
			if err != nil {
				return e.NotFoundError("Site not found", err)
			}

			// Skip access check for localhost
			if !isLocal {
				info, err := e.RequestInfo()
				if err != nil {
					return e.InternalServerError("Failed to get request info", err)
				}
				canAccess, _ := e.App.CanAccessRecord(site, info, site.Collection().ViewRule)
				if !canAccess {
					return e.ForbiddenError("Access denied", nil)
				}
			}

			// Generate the export
			var zipData []byte
			var state pushState
			err = pb.RunInTransaction(func(app core.App) error {
				var err error
				// Fetch the parent again inside the same snapshot as its children.
				site, err = app.FindRecordById("sites", siteId)
				if err != nil {
					return err
				}
				state, err = readPushState(app, siteId)
				if err != nil {
					return err
				}
				zipData, err = exportSiteToZip(app, site)
				return err
			})
			if err != nil {
				return e.InternalServerError("Export failed: "+err.Error(), err)
			}

			// Return as ZIP download. mime.FormatMediaType escapes the
			// parameter value, so a site name with quotes or backslashes
			// can't break out of the Content-Disposition header. We strip
			// control and non-ASCII bytes too, since FormatMediaType would
			// otherwise reject the parameter entirely.
			filename := asciiHeaderFilename(sanitizeFilename(site.GetString("name"))) + ".zip"
			disposition := mime.FormatMediaType("attachment", map[string]string{"filename": filename})
			if disposition == "" {
				disposition = "attachment"
			}
			e.Response.Header().Set(pushRevisionHeader, state.Revision)
			e.Response.Header().Set("Cache-Control", "no-store")
			e.Response.Header().Set("Content-Type", "application/zip")
			e.Response.Header().Set("Content-Disposition", disposition)
			e.Response.Write(zipData)
			return nil
		})
		return serveEvent.Next()
	})
	return nil
}

func exportSiteToZip(pb core.App, site *core.Record) ([]byte, error) {
	buf := new(bytes.Buffer)
	zw := zip.NewWriter(buf)

	siteId := site.Id

	// 1. Write site.yaml
	siteConfig := ExportedSite{
		Name:       site.GetString("name"),
		SiteID:     siteId,
		Group:      site.GetString("group"),
		ExportedAt: site.GetString("updated"),
		Version:    "1.0",
	}
	if err := writeYAMLToZip(zw, "site.yaml", siteConfig); err != nil {
		return nil, err
	}

	// Pre-fetch site fields for ID -> name mapping (needed for site-field type resolution in blocks)
	siteFields, err := pb.FindRecordsByFilter("site_fields", "site = {:site}", "+index", 0, 0, dbx.Params{"site": siteId})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch site fields: %w", err)
	}
	siteFieldIdToKey := make(map[string]string)
	for _, field := range siteFields {
		key := field.GetString("key")
		if key == "" {
			key = field.GetString("name")
		}
		siteFieldIdToKey[field.Id] = key
	}

	// Pre-fetch page_type_fields for compound-key resolution
	// (page_type_fields.id -> "<page-type-folder>--<field-key>"). Needed so
	// page-field references in blocks export as human-friendly compound keys
	// instead of raw record IDs.
	pageTypes, err := pb.FindRecordsByFilter("page_types", "site = {:site}", "", 0, 0, dbx.Params{"site": siteId})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch page types: %w", err)
	}
	pageTypeNames := exportRecordFolders(pageTypes)
	pageTypeFieldIdToCompound := make(map[string]string)
	for _, pt := range pageTypes {
		ptFields, err := pb.FindRecordsByFilter("page_type_fields", "page_type = {:pt}", "+index", 0, 0, dbx.Params{"pt": pt.Id})
		if err != nil {
			return nil, fmt.Errorf("failed to fetch page type fields: %w", err)
		}
		fieldByID := map[string]*core.Record{}
		for _, field := range ptFields {
			fieldByID[field.Id] = field
		}
		for _, f := range ptFields {
			key := buildBlockFieldCompositeKey(f, fieldByID)
			if key == "" {
				continue
			}
			pageTypeFieldIdToCompound[f.Id] = fmt.Sprintf("%s--%s", pageTypeNames[pt.Id], key)
		}
	}

	// 2. Export blocks (site_symbols)
	symbols, err := pb.FindRecordsByFilter("site_symbols", "site = {:site}", "", 0, 0, dbx.Params{"site": siteId})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch symbols: %w", err)
	}

	symbolNames := exportRecordFolders(symbols)
	for _, symbol := range symbols {
		symbolName := symbolNames[symbol.Id]

		output := exportComponentSource(symbol)

		if len(output) > 0 {
			if err := writeFileToZip(zw, fmt.Sprintf("blocks/%s/component.svelte", symbolName), output); err != nil {
				return nil, err
			}
		}

		// Fetch and write fields.yaml
		fields, err := pb.FindRecordsByFilter("site_symbol_fields", "symbol = {:symbol}", "+index", 0, 0, dbx.Params{"symbol": symbol.Id})
		if err != nil {
			return nil, fmt.Errorf("failed to fetch symbol fields: %w", err)
		}

		// Build field ID -> key map for parent resolution
		symbolFieldIdToKey := make(map[string]string)
		for _, f := range fields {
			key := f.GetString("key")
			if key == "" {
				key = f.GetString("name")
			}
			symbolFieldIdToKey[f.Id] = key
		}

		exportedFields := make([]map[string]interface{}, 0, len(fields))
		for _, field := range fields {
			exportedFields = append(exportedFields, pageTypeRefsToFolders(fieldRecordToMap(field, symbolFieldIdToKey, siteFieldIdToKey, pageTypeFieldIdToCompound), pageTypeNames))
		}

		blockConfig := ExportedBlockConfig{
			ID:   symbol.Id,
			Name: symbol.GetString("name"),
		}
		if err := writeYAMLToZip(zw, fmt.Sprintf("blocks/%s/config.yaml", symbolName), blockConfig); err != nil {
			return nil, err
		}

		blockFields := ExportedBlockFields(orderedFields(nestSubfields(exportedFields)))
		if err := writeYAMLToZip(zw, fmt.Sprintf("blocks/%s/fields.yaml", symbolName), blockFields); err != nil {
			return nil, err
		}

		// Fetch and write content.yaml (site_symbol_entries - default values)
		// Build field lookup maps for proper repeater/group handling
		symbolFieldById := make(map[string]*core.Record)
		symbolFieldsByParent := make(map[string][]*core.Record)
		for _, f := range fields {
			symbolFieldById[f.Id] = f
			parentId := f.GetString("parent")
			if parentId != "" {
				symbolFieldsByParent[parentId] = append(symbolFieldsByParent[parentId], f)
			}
		}

		// Fetch ALL entries for this symbol. site_symbol_entries has no
		// `symbol` column — it joins through field — so traverse the
		// field.symbol relation to get every entry under this symbol.
		allSymbolEntries, err := pb.FindRecordsByFilter("site_symbol_entries", "field.symbol = {:symbol}", "+index", 0, 0, dbx.Params{"symbol": symbol.Id})
		if err != nil {
			allSymbolEntries = []*core.Record{}
		}

		// Build entry lookup by parent
		symbolEntriesByParent := make(map[string][]*core.Record)
		for _, e := range allSymbolEntries {
			parentId := e.GetString("parent")
			symbolEntriesByParent[parentId] = append(symbolEntriesByParent[parentId], e)
		}

		// Sort entries by index within each parent group
		for parentId := range symbolEntriesByParent {
			entries := symbolEntriesByParent[parentId]
			sort.Slice(entries, func(i, j int) bool {
				return entries[i].GetInt("index") < entries[j].GetInt("index")
			})
		}

		// Build content using the same recursive logic as page sections
		symbolContent := buildSectionContent(symbolEntriesByParent[""], symbolFieldById, symbolFieldsByParent, symbolEntriesByParent)

		// blocks/{name}/content.yaml is required, not optional. Without it,
		// the editor sidebar shows empty/broken previews when the block is
		// dropped onto a page. Emit an empty {} when no defaults exist so
		// scaffolders/validators can rely on the file always being present.
		if err := writeYAMLToZip(zw, fmt.Sprintf("blocks/%s/content.yaml", symbolName), symbolContent); err != nil {
			return nil, err
		}
	}

	// 3. Export page types
	for _, pt := range pageTypes {
		ptName := pageTypeNames[pt.Id]

		// Fetch allowed blocks (page_type_symbols)
		ptSymbols, err := pb.FindRecordsByFilter("page_type_symbols", "page_type = {:pt}", "", 0, 0, dbx.Params{"pt": pt.Id})
		if err != nil {
			return nil, fmt.Errorf("failed to fetch page type symbols: %w", err)
		}

		allowedBlocks := make([]string, 0, len(ptSymbols))
		for _, pts := range ptSymbols {
			symbolId := pts.GetString("symbol")
			if name, ok := symbolNames[symbolId]; ok {
				allowedBlocks = append(allowedBlocks, name)
			}
		}
		// page_type_symbols has no order column and the query returns rows in
		// no particular order, so sort for a stable file across exports.
		sort.Strings(allowedBlocks)

		// Fetch page type fields
		ptFields, err := pb.FindRecordsByFilter("page_type_fields", "page_type = {:pt}", "+index", 0, 0, dbx.Params{"pt": pt.Id})
		if err != nil {
			return nil, fmt.Errorf("failed to fetch page type fields: %w", err)
		}

		// Build field ID -> key map for parent resolution
		ptFieldIdToKey := make(map[string]string)
		for _, f := range ptFields {
			key := f.GetString("key")
			if key == "" {
				key = f.GetString("name")
			}
			ptFieldIdToKey[f.Id] = key
		}

		exportedPTFields := make([]map[string]interface{}, 0, len(ptFields))
		for _, field := range ptFields {
			exportedPTFields = append(exportedPTFields, pageTypeRefsToFolders(fieldRecordToMap(field, ptFieldIdToKey, siteFieldIdToKey, pageTypeFieldIdToCompound), pageTypeNames))
		}

		// config.yaml holds page-type identity and editor metadata only.
		// Page-level field definitions live in a sibling fields.yaml.
		ptConfig := ExportedPageType{
			ID:            pt.Id,
			Name:          pt.GetString("name"),
			Icon:          pt.GetString("icon"),
			Color:         pt.GetString("color"),
			AllowedBlocks: allowedBlocks,
		}
		if err := writeYAMLToZip(zw, fmt.Sprintf("page-types/%s/config.yaml", ptName), ptConfig); err != nil {
			return nil, err
		}

		ptFieldsList := ExportedPageTypeFields(orderedFields(nestSubfields(exportedPTFields)))
		if err := writeYAMLToZip(zw, fmt.Sprintf("page-types/%s/fields.yaml", ptName), ptFieldsList); err != nil {
			return nil, err
		}

		// Page-type head/foot HTML. Mirrors the site-level head.svelte/foot.html
		// emission below; concatenated after the site head when the page renders
		// (see Publish.svelte.ts: site.head + page_type.head).
		if ptHead := pt.GetString("head"); ptHead != "" {
			if err := writeFileToZip(zw, fmt.Sprintf("page-types/%s/head.svelte", ptName), []byte(ptHead)); err != nil {
				return nil, err
			}
		}
		if ptFoot := pt.GetString("foot"); ptFoot != "" {
			if err := writeFileToZip(zw, fmt.Sprintf("page-types/%s/foot.html", ptName), []byte(ptFoot)); err != nil {
				return nil, err
			}
		}

		// Fetch header/body/footer slots (page_type_sections) with their content
		ptSections, err := pb.FindRecordsByFilter("page_type_sections", "page_type = {:pt}", "+index", 0, 0, dbx.Params{"pt": pt.Id})
		if err != nil {
			return nil, fmt.Errorf("failed to fetch page type sections: %w", err)
		}

		headerSections := make([]map[string]interface{}, 0)
		bodySections := make([]map[string]interface{}, 0)
		footerSections := make([]map[string]interface{}, 0)
		for _, section := range ptSections {
			slot := section.GetString("zone")
			symbolId := section.GetString("symbol")
			blockName := symbolNames[symbolId]

			sectionData := map[string]interface{}{
				"block": blockName,
			}

			// Fetch content entries for this section
			entries, _ := pb.FindRecordsByFilter("page_type_section_entries", "section = {:section}", "", 0, 0, dbx.Params{"section": section.Id})
			if len(entries) > 0 {
				// Get fields for this symbol
				fields, _ := pb.FindRecordsByFilter("site_symbol_fields", "symbol = {:symbol}", "+index", 0, 0, dbx.Params{"symbol": symbolId})
				fieldById := make(map[string]*core.Record)
				fieldsByParent := make(map[string][]*core.Record)
				for _, f := range fields {
					fieldById[f.Id] = f
					parentId := f.GetString("parent")
					fieldsByParent[parentId] = append(fieldsByParent[parentId], f)
				}

				// Build entries by parent map for repeater reconstruction
				entriesByParent := make(map[string][]*core.Record)
				topLevelEntries := make([]*core.Record, 0)
				for _, entry := range entries {
					parentId := entry.GetString("parent")
					if parentId == "" {
						topLevelEntries = append(topLevelEntries, entry)
					} else {
						entriesByParent[parentId] = append(entriesByParent[parentId], entry)
					}
				}

				// Use buildSectionContent to properly handle repeaters
				content := buildSectionContent(topLevelEntries, fieldById, fieldsByParent, entriesByParent)
				if len(content.values) > 0 {
					sectionData["content"] = content
				}
			}

			if slot == "header" {
				headerSections = append(headerSections, sectionData)
			} else if slot == "body" {
				bodySections = append(bodySections, sectionData)
			} else if slot == "footer" {
				footerSections = append(footerSections, sectionData)
			}
		}

		// layout.yaml is always emitted. When the page type has header/body/footer
		// sections, we write them; otherwise we write the comment-only
		// template so the file's purpose is self-documenting and importers /
		// validators can rely on its presence.
		layoutPath := fmt.Sprintf("page-types/%s/layout.yaml", ptName)
		if len(headerSections) > 0 || len(bodySections) > 0 || len(footerSections) > 0 {
			layout := map[string]interface{}{}
			if len(headerSections) > 0 {
				layout["header"] = headerSections
			}
			if len(bodySections) > 0 {
				layout["body"] = bodySections
			}
			if len(footerSections) > 0 {
				layout["footer"] = footerSections
			}
			if err := writeYAMLToZip(zw, layoutPath, layout); err != nil {
				return nil, err
			}
		} else {
			if err := writeFileToZip(zw, layoutPath, []byte(emptyLayoutTemplate)); err != nil {
				return nil, err
			}
		}
	}

	// 4. Export pages
	pages, err := pb.FindRecordsByFilter("pages", "site = {:site}", "", 0, 0, dbx.Params{"site": siteId})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch pages: %w", err)
	}

	// Build page hierarchy for path generation
	pageParents := make(map[string]string) // id -> parent_id
	pageSlugs := make(map[string]string)   // id -> slug
	pageRecords := make(map[string]*core.Record)
	pagesWithChildren := make(map[string]bool) // id -> has children
	for _, page := range pages {
		pageParents[page.Id] = page.GetString("parent")
		pageSlugs[page.Id] = page.GetString("slug")
		pageRecords[page.Id] = page
		// Mark parent as having children
		if parent := page.GetString("parent"); parent != "" {
			pagesWithChildren[parent] = true
		}
	}

	// Keep complete definitions so nested page values use the same ancestry
	// as section content, including same-named children in different groups.
	pageTypeFields := make(map[string]*core.Record)
	fieldsByParent := make(map[string][]*core.Record)
	for _, pt := range pageTypes {
		fields, err := pb.FindRecordsByFilter("page_type_fields", "page_type = {:pt}", "", 0, 0, dbx.Params{"pt": pt.Id})
		if err != nil {
			return nil, err
		}
		for _, field := range fields {
			pageTypeFields[field.Id] = field
			fieldsByParent[field.GetString("parent")] = append(fieldsByParent[field.GetString("parent")], field)
		}
	}

	for _, page := range pages {
		// Build path from hierarchy
		path := buildPagePath(page.Id, pageParents, pageSlugs)

		// Fetch page entries (field values)
		pageEntries, err := pb.FindRecordsByFilter("page_entries", "page = {:page}", "", 0, 0, dbx.Params{"page": page.Id})
		if err != nil {
			return nil, fmt.Errorf("failed to fetch page entries: %w", err)
		}

		entriesByParent := make(map[string][]*core.Record)
		for _, entry := range pageEntries {
			parent := entry.GetString("parent")
			entriesByParent[parent] = append(entriesByParent[parent], entry)
		}
		for _, entries := range entriesByParent {
			sort.SliceStable(entries, func(i, j int) bool { return entries[i].GetInt("index") < entries[j].GetInt("index") })
		}
		fieldValues := buildSectionContent(entriesByParent[""], pageTypeFields, fieldsByParent, entriesByParent).values
		// An absent page repeater is explicitly empty, so pull/reimport can
		// clear populated destinations rather than silently preserving them.
		for _, field := range pageTypeFields {
			if field.GetString("page_type") == page.GetString("page_type") && field.GetString("parent") == "" && field.GetString("type") == "repeater" {
				if _, exists := fieldValues[field.GetString("key")]; !exists {
					fieldValues[field.GetString("key")] = []interface{}{}
				}
			}
		}

		// Fetch page sections (blocks on the page)
		pageSections, err := pb.FindRecordsByFilter("page_sections", "page = {:page}", "+index", 0, 0, dbx.Params{"page": page.Id})
		if err != nil {
			return nil, fmt.Errorf("failed to fetch page sections: %w", err)
		}

		sections := make([]map[string]interface{}, 0, len(pageSections))
		for _, section := range pageSections {
			symbolId := section.GetString("symbol")
			blockName := symbolNames[symbolId]

			// Fetch section entries (content values)
			sectionEntries, err := pb.FindRecordsByFilter("page_section_entries", "section = {:section}", "", 0, 0, dbx.Params{"section": section.Id})
			if err != nil {
				return nil, fmt.Errorf("failed to fetch section entries: %w", err)
			}

			// Fetch symbol fields to understand types and hierarchy
			symbolFields, _ := pb.FindRecordsByFilter("site_symbol_fields", "symbol = {:symbol}", "", 0, 0, dbx.Params{"symbol": symbolId})

			// Build field lookup maps
			fieldById := make(map[string]*core.Record)
			fieldsByParent := make(map[string][]*core.Record) // parent field ID -> child fields
			for _, f := range symbolFields {
				fieldById[f.Id] = f
				parentId := f.GetString("parent")
				if parentId != "" {
					fieldsByParent[parentId] = append(fieldsByParent[parentId], f)
				}
			}

			// Build entry lookup maps
			entriesByParent := make(map[string][]*core.Record) // parent entry ID -> child entries ("" for top-level)
			for _, e := range sectionEntries {
				parentId := e.GetString("parent")
				entriesByParent[parentId] = append(entriesByParent[parentId], e)
			}

			// Sort entries by index within each parent group
			for parentId := range entriesByParent {
				entries := entriesByParent[parentId]
				sort.Slice(entries, func(i, j int) bool {
					return entries[i].GetInt("index") < entries[j].GetInt("index")
				})
			}

			// Build content recursively from top-level entries
			content := buildSectionContent(entriesByParent[""], fieldById, fieldsByParent, entriesByParent)

			sections = append(sections, map[string]interface{}{
				"_id":     section.Id,
				"block":   blockName,
				"content": content,
			})
		}

		// Determine page type name
		pageTypeName := ""
		ptId := page.GetString("page_type")
		if name, ok := pageTypeNames[ptId]; ok {
			pageTypeName = name
		}

		pageData := ExportedPage{
			ID:       page.Id,
			Name:     page.GetString("name"),
			PageType: pageTypeName,
			// Page-level values are the page's own fields (defined by its page_type),
			// so they export under `fields:`. `content:` is reserved for section-level
			// values that fill a referenced block.
			Fields:   fieldValues,
			Sections: sections,
		}

		// Determine filename
		// - Homepage (empty path) -> index.yaml
		// - Pages with children -> {path}/index.yaml
		// - Leaf pages -> {path}.yaml
		path = strings.TrimPrefix(path, "/")
		path = strings.TrimSuffix(path, "/")

		var filename string
		if path == "" {
			// Homepage
			filename = "pages/index.yaml"
		} else if pagesWithChildren[page.Id] {
			// Page has children, use folder structure
			filename = fmt.Sprintf("pages/%s/index.yaml", path)
		} else {
			// Leaf page
			filename = fmt.Sprintf("pages/%s.yaml", path)
		}

		if err := writeYAMLToZip(zw, filename, pageData); err != nil {
			return nil, err
		}
	}

	// 5. Export site fields and content
	// (siteFields already fetched at start for site-field type resolution)

	// Build field IDs list for entry fetching
	siteFieldIds := make([]string, 0, len(siteFields))
	for _, field := range siteFields {
		siteFieldIds = append(siteFieldIds, field.Id)
	}

	// Export site fields with parent resolution
	exportedSiteFields := make([]map[string]interface{}, 0, len(siteFields))
	for _, field := range siteFields {
		exportedSiteFields = append(exportedSiteFields, pageTypeRefsToFolders(fieldRecordToMap(field, siteFieldIdToKey, nil, pageTypeFieldIdToCompound), pageTypeNames))
	}

	if len(exportedSiteFields) > 0 {
		if err := writeYAMLToZip(zw, "site/fields.yaml", orderedFields(nestSubfields(exportedSiteFields))); err != nil {
			return nil, err
		}
	}

	// Site entries (content values) - use same approach as buildSectionContent
	var siteContent *orderedMap
	if len(siteFieldIds) > 0 {
		// Build field maps for nested structure reconstruction
		fieldById := make(map[string]*core.Record)
		fieldsByParent := make(map[string][]*core.Record)
		for _, field := range siteFields {
			fieldById[field.Id] = field
			parentId := field.GetString("parent")
			fieldsByParent[parentId] = append(fieldsByParent[parentId], field)
		}

		// Query ALL site entries at once
		allEntries, err := pb.FindRecordsByFilter("site_entries", "field.site = {:site}", "", 0, 0, dbx.Params{"site": siteId})
		if err == nil && len(allEntries) > 0 {
			// Build entries by parent map
			entriesByParent := make(map[string][]*core.Record)
			topLevelEntries := make([]*core.Record, 0)
			for _, entry := range allEntries {
				parentId := entry.GetString("parent")
				if parentId == "" {
					topLevelEntries = append(topLevelEntries, entry)
				} else {
					entriesByParent[parentId] = append(entriesByParent[parentId], entry)
				}
			}

			// Use buildSectionContent to properly handle repeaters
			siteContent = buildSectionContent(topLevelEntries, fieldById, fieldsByParent, entriesByParent)
		}
	}

	// site/content.yaml is required, not optional. The CLI's sync layer
	// treats its absence as "this site has no site-level content yet" only
	// when the file exists and is empty; if it's missing entirely, pull
	// can't distinguish a freshly-scaffolded site from one whose content
	// was dropped by the exporter. Emit an empty {} when no values exist
	// so the on-disk layout is self-documenting.
	if siteContent == nil {
		siteContent = &orderedMap{values: map[string]interface{}{}, keys: []string{}}
	}
	if err := writeYAMLToZip(zw, "site/content.yaml", siteContent); err != nil {
		return nil, err
	}

	// Site head/foot HTML
	headHtml := site.GetString("head")
	if headHtml != "" {
		if err := writeFileToZip(zw, "site/head.svelte", []byte(headHtml)); err != nil {
			return nil, err
		}
	}

	footHtml := site.GetString("foot")
	if footHtml != "" {
		if err := writeFileToZip(zw, "site/foot.html", []byte(footHtml)); err != nil {
			return nil, err
		}
	}

	// 6. Generate AGENTS.md
	readme := generateReadme(site, symbols, pageTypes, symbolNames, pageTypeNames)
	if err := writeFileToZip(zw, "AGENTS.md", []byte(readme)); err != nil {
		return nil, err
	}

	// 7. Export uploads manifest + binaries
	//
	// The manifest is the lookup table the importer uses to map symbolic
	// `upload: "uploads/foo.jpg"` references back to site_uploads record IDs
	// on push. The binaries are exported alongside so that a freshly pulled
	// site is self-contained — agents/users can edit images on disk and
	// `primo push` will round-trip without ever touching the dashboard.
	//
	// Filename collisions across records are possible (PocketBase auto-
	// suffixes on the dashboard side), so the manifest is the authoritative
	// filename → id map; in the rare collision case the last writer wins in
	// the manifest, but each record's binary still lives under its own id
	// on the server.
	uploads, err := pb.FindRecordsByFilter("site_uploads", "site = {:site}", "", 0, 0, dbx.Params{"site": siteId})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch uploads: %w", err)
	}

	if len(uploads) > 0 {
		fsys, err := pb.NewFilesystem()
		if err != nil {
			return nil, fmt.Errorf("failed to open filesystem for upload export: %w", err)
		}
		defer fsys.Close()

		// PocketBase keys storage by collection id (e.g. pbc_1021288652),
		// not by collection name. The public /api/files/* URLs use the name,
		// but on-disk reads have to go through the id. uploads is the same
		// collection for every record in this loop, so resolve once.
		uploadsCollectionId := uploads[0].Collection().Id

		manifest := make(map[string]interface{})
		for _, upload := range uploads {
			filename := upload.GetString("file")
			if filename == "" {
				continue
			}
			sourceKey := uploadsCollectionId + "/" + upload.Id + "/" + filename
			reader, err := fsys.GetFile(sourceKey)
			if err != nil {
				return nil, fmt.Errorf("failed to read upload %s: %w", sourceKey, err)
			}
			fileData, readErr := io.ReadAll(reader)
			reader.Close()
			if readErr != nil {
				return nil, fmt.Errorf("failed to read upload %s: %w", sourceKey, readErr)
			}

			// Record the content hash so a later `primo push` can skip
			// re-sending unchanged bytes (it compares local hashes against
			// this manifest before uploading). Free here since we already
			// hold the bytes.
			sum := sha256.Sum256(fileData)
			manifest[filename] = map[string]interface{}{
				"id":   upload.Id,
				"url":  fmt.Sprintf("/api/files/site_uploads/%s/%s", upload.Id, filename),
				"hash": hex.EncodeToString(sum[:]),
			}

			if err := writeFileToZip(zw, "uploads/"+filename, fileData); err != nil {
				return nil, err
			}
		}
		if err := writeJSONToZip(zw, "uploads/.manifest.json", manifest); err != nil {
			return nil, err
		}
	}

	// 8. Export ID manifest for round-trip import
	idManifest := map[string]interface{}{
		"blocks":           make(map[string]string),            // name -> id
		"block_fields":     make(map[string]map[string]string), // block_name -> field_name -> id
		"page_types":       make(map[string]string),            // name -> id
		"page_type_fields": make(map[string]map[string]string), // page_type_name -> field_name -> id
		"pages":            make(map[string]string),            // path -> id
		"site_fields":      make(map[string]string),            // name -> id
	}

	// Block IDs and their field IDs
	blockIds := idManifest["blocks"].(map[string]string)
	blockFieldIds := idManifest["block_fields"].(map[string]map[string]string)
	for _, symbol := range symbols {
		name := symbolNames[symbol.Id]
		blockIds[name] = symbol.Id

		// Get block field IDs. Nested fields with the same leaf key (e.g.
		// hero.title and cta.title) would collide on bare-key map keys, so
		// we qualify with the parent field ID (empty for top-level fields).
		fields, err := pb.FindRecordsByFilter("site_symbol_fields", "symbol = {:symbol}", "", 0, 0, dbx.Params{"symbol": symbol.Id})
		if err == nil {
			fieldMap := make(map[string]string)
			for _, field := range fields {
				fieldMap[manifestFieldKey(field)] = field.Id
			}
			blockFieldIds[name] = fieldMap
		}
	}

	// Page type IDs and their field IDs
	ptIds := idManifest["page_types"].(map[string]string)
	ptFieldIds := idManifest["page_type_fields"].(map[string]map[string]string)
	for _, pt := range pageTypes {
		name := pageTypeNames[pt.Id]
		ptIds[name] = pt.Id

		// Get page type field IDs. Composite key prevents nested-field
		// collisions, mirroring the block_fields builder above.
		fields, err := pb.FindRecordsByFilter("page_type_fields", "page_type = {:pt}", "", 0, 0, dbx.Params{"pt": pt.Id})
		if err == nil {
			fieldMap := make(map[string]string)
			for _, field := range fields {
				fieldMap[manifestFieldKey(field)] = field.Id
			}
			ptFieldIds[name] = fieldMap
		}
	}

	// Page IDs
	pageIds := idManifest["pages"].(map[string]string)
	for _, page := range pages {
		path := buildPagePath(page.Id, pageParents, pageSlugs)
		pageIds[path] = page.Id
	}

	// Site field IDs
	siteFieldManifest := idManifest["site_fields"].(map[string]string)
	for id, name := range siteFieldIdToKey {
		siteFieldManifest[name] = id
	}

	if err := writeJSONToZip(zw, ".primo/manifest.json", idManifest); err != nil {
		return nil, err
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func writeJSONToZip(zw *zip.Writer, filename string, data interface{}) error {
	jsonData, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	return writeFileToZip(zw, filename, jsonData)
}

func writeYAMLToZip(zw *zip.Writer, filename string, data interface{}) error {
	yamlData, err := yaml.Marshal(data)
	if err != nil {
		return err
	}
	return writeFileToZip(zw, filename, yamlData)
}

func writeFileToZip(zw *zip.Writer, filename string, data []byte) error {
	w, err := zw.Create(filename)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// exportRecordFolders assigns a unique portable folder to each record. Keep
// stored folders ahead of derived names and older derived names ahead of new ones.
func exportRecordFolders(records []*core.Record) map[string]string {
	ordered := append([]*core.Record(nil), records...)
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		aStored, bStored := a.GetString("folder") != "", b.GetString("folder") != ""
		if aStored != bStored {
			return aStored
		}
		if !aStored && a.GetString("created") != b.GetString("created") {
			return a.GetString("created") < b.GetString("created")
		}
		return a.Id < b.Id
	})

	folders := make(map[string]string, len(records))
	used := make(map[string]bool, len(records))
	for _, record := range ordered {
		folder := recordFolder(record)
		key := portableFolderKey(folder)
		if !used[key] {
			folders[record.Id] = folder
			used[key] = true
		}
	}
	for _, record := range ordered {
		if folders[record.Id] != "" {
			continue
		}
		stem, suffix := recordFolder(record), "-"+record.Id
		folder := fitExportFolder(stem, suffix)
		for attempt := 2; used[portableFolderKey(folder)]; attempt++ {
			folder = fitExportFolder(stem, fmt.Sprintf("%s-%d", suffix, attempt))
		}
		folders[record.Id] = folder
		used[portableFolderKey(folder)] = true
	}
	return folders
}

// Respect the CMS folder field's 200-character limit and the ZIP extraction
// target's 255-byte path component limit, including any disambiguating suffix.
func fitExportFolder(stem, suffix string) string {
	maxRunes, maxBytes := 200-len(suffix), 255-len(suffix)
	count := 0
	for i, char := range stem {
		if count == maxRunes || i+utf8.RuneLen(char) > maxBytes {
			return stem[:i] + suffix
		}
		count++
	}
	return stem + suffix
}

// Match the CLI extractor's case-insensitive, Unicode-normalized path keys.
func portableFolderKey(folder string) string {
	return cases.Lower(language.Und).String(norm.NFC.String(folder))
}

// recordFolder returns the folder a block or page type lives in: the folder it
// was imported from when known, otherwise one derived from its display name
// (records created in the CMS, or imported before the folder was stored).
func recordFolder(record *core.Record) string {
	if folder := record.GetString("folder"); folder != "" {
		return folder
	}
	if folder := sanitizeFilename(record.GetString("name")); folder != "" {
		return fitExportFolder(folder, "")
	}
	return record.Id
}

// pageTypeRefsToFolders rewrites a page-list/page field's config.page_type from
// the stored page type id back to its folder name, mirroring the import that
// resolves folder names to ids, so exported files don't carry server ids.
func pageTypeRefsToFolders(field map[string]interface{}, pageTypeFolderById map[string]string) map[string]interface{} {
	if t, _ := field["type"].(string); t != "page-list" && t != "page" {
		return field
	}
	config, ok := field["config"].(map[string]interface{})
	if !ok {
		return field
	}
	id, _ := config["page_type"].(string)
	folder, found := pageTypeFolderById[id]
	if !found {
		return field
	}
	newConfig := make(map[string]interface{}, len(config))
	for k, v := range config {
		newConfig[k] = v
	}
	newConfig["page_type"] = folder
	field["config"] = newConfig
	return field
}

func sanitizeFilename(name string) string {
	// Replace problematic characters
	name = strings.ReplaceAll(name, "/", "-")
	name = strings.ReplaceAll(name, "\\", "-")
	name = strings.ReplaceAll(name, ":", "-")
	name = strings.ReplaceAll(name, " ", "-")
	name = strings.ToLower(name)
	return name
}

// manifestFieldKey returns "<parent>:<key>" for use as a map key in the export
// manifest. Bare key is not unique within a symbol/page_type — the underlying
// uniqueness is (key, parent) — so nested fields with the same leaf key would
// otherwise overwrite each other.
func manifestFieldKey(field *core.Record) string {
	key := field.GetString("key")
	if key == "" {
		key = field.GetString("name")
	}
	return field.GetString("parent") + ":" + key
}

// asciiHeaderFilename drops bytes that mime.FormatMediaType refuses to quote
// (control chars and any byte >= 0x80), so the resulting Content-Disposition
// always has a usable filename parameter.
func asciiHeaderFilename(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 0x20 && c < 0x7f {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "site"
	}
	return b.String()
}

func buildPagePath(pageId string, parents map[string]string, slugs map[string]string) string {
	var parts []string
	current := pageId

	for current != "" {
		slug := slugs[current]
		if slug != "" && slug != "index" {
			parts = append([]string{slug}, parts...)
		}
		current = parents[current]
	}

	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "/")
}

func fieldRecordToMap(field *core.Record, fieldIdToKey map[string]string, siteFieldIdToKey map[string]string, pageTypeFieldIdToCompound map[string]string) map[string]interface{} {
	// Fields use "key" column for the field name
	name := field.GetString("key")

	fieldType := field.GetString("type")

	// Get config and ensure it's properly typed (PocketBase may return types.JSONRaw for JSON fields)
	var config interface{}
	rawConfig := field.Get("config")
	if rawConfig != nil {
		config = normalizeExportedFieldConfig(normalizeValue(rawConfig))
	}

	// For site-field type, convert the field ID reference to field name
	if fieldType == "site-field" && config != nil && siteFieldIdToKey != nil {
		if configMap, ok := config.(map[string]interface{}); ok {
			if fieldId, ok := configMap["field"].(string); ok && fieldId != "" {
				if fieldName, found := siteFieldIdToKey[fieldId]; found {
					// Create a copy with the name instead of ID
					newConfig := make(map[string]interface{})
					for k, v := range configMap {
						newConfig[k] = v
					}
					newConfig["field"] = fieldName
					config = newConfig
				}
			}
		}
	}

	// For page-field type, convert the page_type_fields ID to compound
	// "<page-type-folder>--<field-key>" so the file is human-authorable.
	if fieldType == "page-field" && config != nil && pageTypeFieldIdToCompound != nil {
		if configMap, ok := config.(map[string]interface{}); ok {
			if fieldId, ok := configMap["field"].(string); ok && fieldId != "" {
				if compound, found := pageTypeFieldIdToCompound[fieldId]; found {
					newConfig := make(map[string]interface{})
					for k, v := range configMap {
						newConfig[k] = v
					}
					newConfig["field"] = compound
					config = newConfig
				}
			}
		}
	}

	result := map[string]interface{}{
		"name":  name,
		"label": field.GetString("label"),
		"type":  fieldType,
	}
	// Only include config if it has a value
	if config != nil {
		result["config"] = config
	}
	// Include field ID for page-field references (prefixed with _ to indicate system field)
	if field.Id != "" {
		result["_id"] = field.Id
	}
	// Include parent field (by key/name, not ID) for repeater children
	parentId := field.GetString("parent")
	if parentId != "" && fieldIdToKey != nil {
		result["__parent_id"] = parentId
		if parentKey, ok := fieldIdToKey[parentId]; ok {
			result["parent"] = parentKey
		}
	}
	return result
}

// nestSubfields converts a flat list of fields with "parent" references into a nested structure with "subfields"
func nestSubfields(flatFields []map[string]interface{}) []map[string]interface{} {
	// Build a map of parent field ID -> children so repeated field keys don't collapse nested trees.
	childrenByParent := make(map[string][]map[string]interface{})
	var topLevel []map[string]interface{}

	for _, field := range flatFields {
		parentID, hasParent := field["__parent_id"].(string)
		if hasParent && parentID != "" {
			childrenByParent[parentID] = append(childrenByParent[parentID], field)
		} else {
			topLevel = append(topLevel, field)
		}
	}

	// Recursively attach children as subfields
	var attachChildren func(fields []map[string]interface{})
	attachChildren = func(fields []map[string]interface{}) {
		for _, field := range fields {
			fieldID, _ := field["_id"].(string)
			if children, ok := childrenByParent[fieldID]; ok && len(children) > 0 {
				// Remove internal parent metadata from nested children before writing YAML.
				for _, child := range children {
					delete(child, "__parent_id")
					delete(child, "parent")
				}
				// Recursively process children to attach their own subfields
				attachChildren(children)
				field["subfields"] = children
			}

			delete(field, "__parent_id")
			delete(field, "parent")
		}
	}

	attachChildren(topLevel)
	return topLevel
}

func generateReadme(site *core.Record, symbols []*core.Record, pageTypes []*core.Record, symbolNames map[string]string, pageTypeNames map[string]string) string {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("# %s\n\n", site.GetString("name")))
	sb.WriteString("Primo site export. The Primo MCP server (`primo`) is the source of truth, when present, for schema, validation, field types, and inline editing. Call `list_docs` first to see what's documented.\n")
	sb.WriteString("Without the MCP server, read `blocks/*/fields.yaml` and `page-types/*/fields.yaml` to infer schemas, and treat page-level `fields:` plus section-level `content:` in `pages/*.yaml` as the source of truth for rendered content (block `content.yaml` files are defaults only).\n\n")

	sb.WriteString("## Layout\n")
	sb.WriteString("- `site.yaml`, `site/`, `blocks/`, `page-types/`, `pages/`, `.primo/`\n")
	sb.WriteString("- Blocks live in `blocks/`; pages live in `pages/`; page types live in `page-types/`.\n\n")

	sb.WriteString("## This site\n")
	sb.WriteString("### Blocks\n")
	if len(symbols) == 0 {
		sb.WriteString("- (none)\n")
	}
	for _, symbol := range symbols {
		name := symbolNames[symbol.Id]
		sb.WriteString(fmt.Sprintf("- `%s` - %s\n", name, symbol.GetString("name")))
	}
	sb.WriteString("\n")

	sb.WriteString("### Page types\n")
	if len(pageTypes) == 0 {
		sb.WriteString("- (none)\n")
	}
	for _, pt := range pageTypes {
		name := pageTypeNames[pt.Id]
		sb.WriteString(fmt.Sprintf("- `%s` - %s\n", name, pt.GetString("name")))
	}
	sb.WriteString("\n")

	// Keep in sync with primo-cli's generated AGENTS.md "Fields" section.
	sb.WriteString("## Fields\n\n")
	sb.WriteString("- Field types: `text`, `rich-text`, `markdown`, `image`, `link`, `url`, `icon`, `number`, `switch`, `select`, `repeater`, `group`, `page`, `page-list`, `page-field`, `site-field`, `slider`, `date`, `info`. Anything else fails validation.\n")
	sb.WriteString("- Nested fields of a `repeater` or `group` in block, site, or page-type field definitions go under `subfields:` (not `fields:`).\n")
	sb.WriteString("- `site-field` references a site field by name: `config: { field: <site-field-name> }`.\n")
	sb.WriteString("- `page-field` references a page type field as `<page-type-folder>--<field-key>`, e.g. `config: { field: blog-post--author }`.\n")
	sb.WriteString("- `url` holds a plain string (`/about`, `https://...`). `link` holds `{ label, url }`; a `url` that matches a page path is stored as a reference to that page.\n")
	sb.WriteString("- `image` holds `{ url, alt, upload, width, height }` and an optional `focal_point: { x, y }` (fractions 0..1 of the image; centered when missing). Blocks also receive `position` (e.g. `\"37.5% 62%\"`): use it as `object-position` or `background-position` so cropped images keep the focal point in view.\n")
	sb.WriteString("- Run `primo validate` (from the workspace root it checks every site) before assuming a schema change landed.\n\n")

	sb.WriteString("## Workflow\n")
	sb.WriteString("The tool calls below need the Primo MCP server. Without it, follow the content design checklist below and read the site's source files directly.\n\n")
	sb.WriteString("- Before creating a site or changing its content structure, call `get_docs({section: 'recommended-defaults'})` for field-scope decisions, block availability, page types, and the wiring checklist. Without MCP, use the content design checklist below.\n")
	sb.WriteString("- After editing a block file, call `validate_block`.\n")
	sb.WriteString("- After editing a page or page-type file, call `validate_page`.\n")
	sb.WriteString("- When creating a new block or page type, prefer `scaffold_block` / `scaffold_page_type`.\n")
	sb.WriteString("- Add a block to a page type's `allowed_blocks` only when editors should be able to insert another instance into the page body.\n")
	sb.WriteString("- For everything else, call `get_docs` with the relevant section, or read the relevant source files without MCP.\n")
	sb.WriteString("- Block components are Svelte 5. If the Svelte MCP server is available, use `mcp__svelte__svelte-autofixer` after editing `.svelte` files.\n\n")

	sb.WriteString("## Content design checklist\n\n")
	sb.WriteString("These defaults apply even without MCP. Adapt them to the site's needs and the user's instructions; inspect existing structure before adding new fields, blocks, or types.\n\n")
	sb.WriteString("- Site fields hold centrally managed values such as logo, navigation links, contact details, and social links. Reference them with `site-field` instead of copying values into sections.\n")
	sb.WriteString("- Page fields describe a page: title, summary, cover image, author, and SEO metadata. Define them on the page type, populate each page's `fields:`, and reference them with `page-field` where needed.\n")
	sb.WriteString("- Block fields hold section-specific content such as testimonials, feature lists, or CTA text. Existing section values live in the page's section `content:`; block `content.yaml` only supplies preview and insertion defaults.\n")
	sb.WriteString("- Put shared Navigation/Footer in the page type's `layout.yaml` under `header:`/`footer:`. Put a once-per-page Hero in page `sections:` or seed it through layout `body:`; body seeds only affect newly created pages.\n")
	sb.WriteString("- Block availability toggles (`allowed_blocks`) control the add-block picker. Normally leave Navigation, Footer, and once-per-page Hero off; enable sections editors should be able to add repeatedly. A hero-style section can be enabled if repetition is intentional. Excluding an individual block from the picker does not lock a section or enforce a one-instance limit, unless it was the last allowed block: an empty `allowed_blocks` list makes the type static and locks body structure.\n")
	sb.WriteString("- Reuse page types unless field schema, shared layout, or editing needs differ. An empty `allowed_blocks` list makes the type static with locked body structure; a non-empty list supports flexible composition. Avoid a new type for every page or minor visual variation.\n\n")

	sb.WriteString("## Permission prompts\n")
	sb.WriteString("Your MCP client may prompt before each Primo tool call. All Primo MCP tools are read-only or return scaffolds — they don't modify your files. To skip the prompts, allowlist the `primo` server in your client's MCP settings (mechanism varies by client).\n")

	return sb.String()
}

// normalizeValue converts []byte JSON values to their actual Go types
// PocketBase returns JSON field values as types.JsonRaw (a named []byte type),
// which YAML would marshal as integer arrays if not converted
func normalizeValue(v interface{}) interface{} {
	if v == nil {
		return nil
	}

	// Use reflection to check for byte slice types that might not match []byte directly
	// This catches types.JSONRaw and any other named []byte types
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 {
		// This is a byte slice ([]byte, []uint8, types.JSONRaw, etc.)
		bytes := make([]byte, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			bytes[i] = byte(rv.Index(i).Uint())
		}
		// Try to unmarshal as JSON
		var result interface{}
		if err := json.Unmarshal(bytes, &result); err == nil {
			return normalizeValue(result) // Recursively normalize
		}
		// If not valid JSON, return as string
		return string(bytes)
	}

	switch val := v.(type) {
	case map[string]interface{}:
		normalized := make(map[string]interface{})
		for k, v := range val {
			normalized[k] = normalizeValue(v)
		}
		return normalized
	case []interface{}:
		normalized := make([]interface{}, len(val))
		for i, v := range val {
			normalized[i] = normalizeValue(v)
		}
		return normalized
	default:
		return v
	}
}

// buildSectionContent recursively builds hierarchical content from flat page_section_entries.
// It groups entries by their field, handles repeaters (arrays of items with children),
// groups (nested objects), and simple fields.
//
// Returns a *orderedMap so the YAML emit preserves field-declaration order
// instead of alphabetizing keys (which is yaml.v3's default for plain maps).
// Without this, every CMS->files round-trip would reorder content keys.
func buildSectionContent(
	entries []*core.Record,
	fieldById map[string]*core.Record,
	fieldsByParent map[string][]*core.Record,
	entriesByParent map[string][]*core.Record,
) *orderedMap {
	values := make(map[string]interface{})
	keys := make([]string, 0)

	// Group entries by field ID to handle repeaters (multiple entries for same field)
	entriesByField := make(map[string][]*core.Record)
	for _, entry := range entries {
		fieldId := entry.GetString("field")
		entriesByField[fieldId] = append(entriesByField[fieldId], entry)
	}

	// Collect unique fields and sort by index for consistent YAML output order
	fieldsInContent := make([]*core.Record, 0, len(entriesByField))
	for fieldId := range entriesByField {
		if field, ok := fieldById[fieldId]; ok {
			fieldsInContent = append(fieldsInContent, field)
		}
	}
	sort.Slice(fieldsInContent, func(i, j int) bool {
		return fieldsInContent[i].GetInt("index") < fieldsInContent[j].GetInt("index")
	})

	addKV := func(k string, v interface{}) {
		if _, exists := values[k]; !exists {
			keys = append(keys, k)
		}
		values[k] = v
	}

	// Process each field in index order
	for _, field := range fieldsInContent {
		fieldEntries := entriesByField[field.Id]

		fieldKey := field.GetString("key")
		if fieldKey == "" {
			fieldKey = field.GetString("name")
		}
		if fieldKey == "" {
			continue
		}

		fieldType := field.GetString("type")

		switch fieldType {
		case "repeater":
			// Repeater: each entry represents an item, children are nested under each entry.
			// Sort items by index so exported order matches the editor — entries reach us in
			// DB/insertion order, which diverges from index after reorders or re-imports.
			// Stable so equal/duplicate indexes stay deterministic (no diff churn).
			items := make([]interface{}, 0, len(fieldEntries))
			sort.SliceStable(fieldEntries, func(i, j int) bool {
				return fieldEntries[i].GetInt("index") < fieldEntries[j].GetInt("index")
			})
			for _, entry := range fieldEntries {
				// Every container is an item, even before it has child values.
				// Export an empty object so its position survives pull/reimport.
				childEntries := entriesByParent[entry.Id]
				if len(childEntries) == 0 {
					if legacy, ok := normalizeValue(entry.Get("value")).([]interface{}); ok {
						items = append(items, legacy...)
						continue
					}
				}
				item := buildSectionContent(childEntries, fieldById, fieldsByParent, entriesByParent)
				items = append(items, item)
			}
			if len(items) > 0 {
				addKV(fieldKey, items)
			}

		case "group":
			// Group: single entry with nested children
			if len(fieldEntries) > 0 {
				entry := fieldEntries[0]
				storedMap, _ := normalizeValue(entry.Get("value")).(map[string]interface{})
				childEntries := entriesByParent[entry.Id]
				if len(childEntries) == 0 {
					// Legacy groups may exist only as a stored JSON object.
					if len(storedMap) > 0 {
						addKV(fieldKey, storedMap)
					}
				} else {
					// Structured children are authoritative after edits/reorders.
					// A whole-group import cache must never restore their old values.
					group := buildSectionContent(childEntries, fieldById, fieldsByParent, entriesByParent)
					known := make(map[string]bool)
					for _, definition := range fieldById {
						if definition.GetString("parent") == field.Id {
							key := definition.GetString("key")
							if key == "" {
								key = definition.GetString("name")
							}
							known[key] = true
						}
					}
					// Retain unmodeled legacy keys without resurrecting a deleted
					// modeled child or overriding any reconstructed value.
					extra := make([]string, 0)
					for key := range storedMap {
						if !known[key] {
							if _, exists := group.values[key]; !exists {
								extra = append(extra, key)
							}
						}
					}
					sort.Strings(extra)
					for _, key := range extra {
						group.keys = append(group.keys, key)
						group.values[key] = storedMap[key]
					}
					addKV(fieldKey, group)
				}
			}

		default:
			// Simple field: text, link, image, select, etc.
			if len(fieldEntries) == 1 {
				addKV(fieldKey, normalizeValue(fieldEntries[0].Get("value")))
			} else if len(fieldEntries) > 1 {
				// Multiple entries for same simple field (list type) — sort by index so
				// exported order matches the editor rather than DB/insertion order.
				// Stable so equal/duplicate indexes stay deterministic (no diff churn).
				sort.SliceStable(fieldEntries, func(i, j int) bool {
					return fieldEntries[i].GetInt("index") < fieldEntries[j].GetInt("index")
				})
				vals := make([]interface{}, 0, len(fieldEntries))
				for _, entry := range fieldEntries {
					vals = append(vals, normalizeValue(entry.Get("value")))
				}
				addKV(fieldKey, vals)
			}
		}
	}

	return &orderedMap{keys: keys, values: values}
}

// exportComponentSource retains imported formatting only while it still describes
// the current editable columns. A CMS code edit leaves raw_source as the import
// receipt; blindly exporting that receipt would undo the edit on the next sync.
func exportComponentSource(symbol *core.Record) []byte {
	html, css, js := symbol.GetString("html"), symbol.GetString("css"), symbol.GetString("js")
	scriptTag, styleTag := "<script>", "<style>"
	if raw := symbol.GetString("raw_source"); raw != "" {
		rawHTML, rawCSS, rawJS := parseComponent(raw)
		if rawHTML == html && rawCSS == css && rawJS == js {
			return []byte(raw)
		}
		// Parsed columns store block contents; the imported receipt retains
		// language/context attributes needed to compile later CMS edits.
		if tag := regexp.MustCompile(`<script\b[^>]*>`).FindString(raw); tag != "" {
			scriptTag = tag
		}
		if tag := regexp.MustCompile(`<style\b[^>]*>`).FindString(raw); tag != "" {
			styleTag = tag
		}
	}
	var code strings.Builder
	if js != "" {
		code.WriteString(scriptTag + "\n")
		code.WriteString(js)
		code.WriteString("\n</script>\n\n")
	}
	code.WriteString(html)
	if css != "" {
		code.WriteString("\n\n" + styleTag + "\n")
		code.WriteString(css)
		code.WriteString("\n</style>")
	}
	return []byte(code.String())
}
