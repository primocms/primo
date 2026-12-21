package internal

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"
)

func TestSiteExportRoundTripsDuplicateRecordNames(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	files := map[string]string{
		"blocks/basic/config.yaml":       "name: Basic\n",
		"blocks/basic/component.svelte":  "<p>First block</p>\n",
		"blocks/basic/fields.yaml":       "- name: pages\n  type: page-list\n  config:\n    page_type: default\n",
		"blocks/basic/content.yaml":      "{}\n",
		"blocks/second/config.yaml":      "name: Second\n",
		"blocks/second/component.svelte": "<p>Second block</p>\n",
		"blocks/second/fields.yaml":      "- name: pages\n  type: page-list\n  config:\n    page_type: second\n- name: headline\n  type: page-field\n  config:\n    field: second--headline\n",
		"blocks/second/content.yaml":     "{}\n",
		"page-types/default/config.yaml": "name: Default\nallowed_blocks: [basic]\n",
		"page-types/default/layout.yaml": "header: [{block: basic}]\n",
		"page-types/second/config.yaml":  "name: Second\nallowed_blocks: [second]\n",
		"page-types/second/layout.yaml":  "header: [{block: second}]\n",
		"page-types/second/fields.yaml":  "- name: headline\n  type: text\n",
		"pages/index.yaml":               "name: Home\npage_type: default\nsections: [{block: basic}]\n",
		"pages/second.yaml":              "name: Second\npage_type: second\nsections: [{block: second}]\n",
	}
	importZip := func(app *pocketbase.PocketBase, site *core.Record, archive []byte) {
		t.Helper()
		if _, err := processImport(app, site, archive, false); err != nil {
			t.Fatalf("import site: %v", err)
		}
	}
	importZip(app, site, zipFiles(t, files))

	find := func(app *pocketbase.PocketBase, collection, filter string, params dbx.Params) *core.Record {
		t.Helper()
		record, err := app.FindFirstRecordByFilter(collection, filter, params)
		if err != nil {
			t.Fatalf("load %s (%s): %v", collection, filter, err)
		}
		return record
	}
	mergeNames := func(collection, name string) (string, string) {
		t.Helper()
		first := find(app, collection, "site = {:site} && name = {:name}", dbx.Params{"site": site.Id, "name": name})
		second := find(app, collection, "site = {:site} && folder = 'second'", dbx.Params{"site": site.Id})
		second.Set("folder", "")
		second.Set("name", name)
		if err := app.Save(second); err != nil {
			t.Fatalf("rename %s: %v", collection, err)
		}
		return first.Id, second.Id
	}
	firstBlock, secondBlock := mergeNames("site_symbols", "Basic")
	firstPageType, secondPageType := mergeNames("page_types", "Default")
	reservedFolder := "basic-" + secondBlock
	collection, err := app.FindCollectionByNameOrId("site_symbols")
	if err != nil {
		t.Fatal(err)
	}
	reserved := core.NewRecord(collection)
	reserved.Set("site", site.Id)
	reserved.Set("name", "Reserved")
	reserved.Set("folder", reservedFolder)
	reserved.Set("html", "<p>Reserved</p>")
	if err := app.Save(reserved); err != nil {
		t.Fatal(err)
	}
	secondBlockFolder := reservedFolder + "-2"
	secondTypeFolder := "default-" + secondPageType

	export := func(app *pocketbase.PocketBase, site *core.Record) []byte {
		t.Helper()
		archive, err := exportSiteToZip(app, site)
		if err != nil {
			t.Fatalf("export site: %v", err)
		}
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			t.Fatalf("open ZIP: %v", err)
		}
		seen := make(map[string]bool)
		for _, entry := range zr.File {
			key := portableFolderKey(entry.Name)
			if seen[key] {
				t.Fatalf("duplicate ZIP entry %q", entry.Name)
			}
			seen[key] = true
		}
		for file, want := range map[string]string{
			"blocks/basic/component.svelte":                     "<p>First block</p>",
			"blocks/" + secondBlockFolder + "/component.svelte": "<p>Second block</p>",
			"blocks/basic/fields.yaml":                          "page_type: default\n",
			"blocks/" + secondBlockFolder + "/fields.yaml":      "page_type: " + secondTypeFolder + "\n",
			"page-types/default/layout.yaml":                    "block: basic\n",
			"page-types/" + secondTypeFolder + "/layout.yaml":   "block: " + secondBlockFolder + "\n",
			"pages/index.yaml":                                  "page_type: default\n",
			"pages/second.yaml":                                 "page_type: " + secondTypeFolder + "\n",
		} {
			if got := readZipFile(t, archive, file); !strings.Contains(got, want) {
				t.Errorf("%s: got %q, want %q", file, got, want)
			}
		}
		return archive
	}

	archive := export(app, site)
	checkIDs := func(archive []byte) {
		t.Helper()
		var manifest struct {
			Blocks    map[string]string `json:"blocks"`
			PageTypes map[string]string `json:"page_types"`
		}
		if err := json.Unmarshal([]byte(readZipFile(t, archive, ".primo/manifest.json")), &manifest); err != nil {
			t.Fatal(err)
		}
		if manifest.Blocks["basic"] != firstBlock || manifest.Blocks[secondBlockFolder] != secondBlock ||
			manifest.PageTypes["default"] != firstPageType || manifest.PageTypes[secondTypeFolder] != secondPageType {
			t.Fatalf("folder assignments changed records: %+v", manifest)
		}
	}
	checkIDs(archive)

	// A page-only push uses the exported folders before either definition
	// has been pushed back and assigned its new folder in the CMS.
	pagePath := "pages/second.yaml"
	page := readZipFile(t, archive, pagePath)
	importZip(app, site, zipFiles(t, map[string]string{pagePath: page}))
	imported := find(app, "pages", "site = {:site} && slug = 'second'", dbx.Params{"site": site.Id})
	if imported.GetString("page_type") != secondPageType {
		t.Fatal("page-only import changed the page type")
	}
	section := find(app, "page_sections", "page = {:page}", dbx.Params{"page": imported.Id})
	if section.GetString("symbol") != secondBlock {
		t.Fatal("page-only import changed the block")
	}

	// Moving the other block must not reassign omitted block folders between
	// preflight and writing the page.
	moved := zipFiles(t, map[string]string{
		"blocks/moved/config.yaml":    readZipFile(t, archive, "blocks/basic/config.yaml"),
		"blocks/reserved/config.yaml": readZipFile(t, archive, "blocks/"+reservedFolder+"/config.yaml"),
		pagePath:                      strings.Replace(page, "name: Second", "name: Moved fixture", 1),
	})
	importZip(app, site, moved)
	importZip(app, site, moved)
	section = find(app, "page_sections", "page = {:page}", dbx.Params{"page": imported.Id})
	if section.GetString("symbol") != secondBlock {
		t.Fatal("moving a block changed the omitted block's reference")
	}
	importZip(app, site, zipFiles(t, map[string]string{
		"blocks/basic/config.yaml": readZipFile(t, archive, "blocks/basic/config.yaml"),
	}))

	// Page-type-only pushes must also resolve allowed blocks and layout slots
	// when the corresponding block is absent from the archive.
	base := "page-types/" + secondTypeFolder + "/"
	partial := make(map[string]string)
	for _, file := range []string{"config.yaml", "fields.yaml", "layout.yaml"} {
		partial[base+file] = readZipFile(t, archive, base+file)
	}
	importZip(app, site, zipFiles(t, partial))
	find(app, "page_type_symbols", "page_type = {:type} && symbol = {:block}", dbx.Params{"type": secondPageType, "block": secondBlock})
	checkIDs(export(app, site))

	blockFieldPath := "blocks/" + secondBlockFolder + "/fields.yaml"
	importZip(app, site, zipFiles(t, map[string]string{blockFieldPath: readZipFile(t, archive, blockFieldPath)}))
	pageField := find(app, "page_type_fields", "page_type = {:type} && key = 'headline'", dbx.Params{"type": secondPageType})
	blockField := find(app, "site_symbol_fields", "symbol = {:block} && key = 'headline'", dbx.Params{"block": secondBlock})
	var fieldConfig map[string]string
	if err := json.Unmarshal([]byte(blockField.GetString("config")), &fieldConfig); err != nil {
		t.Fatal(err)
	}
	if fieldConfig["field"] != pageField.Id {
		t.Fatalf("block-only import lost the page field: %v", fieldConfig)
	}
	if block, err := app.FindRecordById("site_symbols", secondBlock); err != nil || block.GetString("name") != "Basic" {
		t.Fatalf("block-only import without config changed the display name: %v", err)
	}

	importZip(app, site, archive)
	checkIDs(export(app, site))

	freshApp := newImportTestApp(t)
	defer freshApp.ResetBootstrapState()
	freshSite := createImportTestSite(t, freshApp)
	importZip(freshApp, freshSite, archive)
	export(freshApp, freshSite)
}

func TestImportFoldersPreserveExactAndReservedIdentities(t *testing.T) {
	collection := core.NewBaseCollection("folders")
	collection.Fields.Add(&core.TextField{Name: "folder"})
	original, other := core.NewRecord(collection), core.NewRecord(collection)
	original.Id, other.Id = "aaa000000000000", "zzz000000000000"
	original.Set("folder", "basic")
	other.Set("folder", "Basic")
	records := []*core.Record{original, other}
	lookup := importRecordLookup(snapshotFolders(records, exportRecordFolders(records)), []importedFolder{{folder: "Basic", name: "Other", id: other.Id}})
	if lookup.resolve("basic") != original.Id || lookup.resolve("Basic") != other.Id {
		t.Fatalf("lowercase alias overrode an exact folder: %v", lookup)
	}

	moved := importRecordLookup(snapshotFolders(records, exportRecordFolders(records)), []importedFolder{
		{folder: "moved", name: "Original", id: original.Id},
		{folder: "other", name: "Basic-" + other.Id, id: "ccc000000000000"},
	})
	for _, folder := range []string{"Basic-" + other.Id, "Basic-" + other.Id + "-2"} {
		if moved.resolve(folder) != other.Id {
			t.Fatalf("lost formerly assigned folder %q", folder)
		}
	}
	index := indexImportFolderRecords(records, []string{"Basic"}, nil, "blocks/")
	if matched := index.match("", "Basic", ""); matched != other {
		t.Fatalf("exact stored folder matched %v, want %s", matched, other.Id)
	}

	for _, prefix := range []string{"blocks/", "page-types/"} {
		files := map[string][]byte{prefix + "z-original/config.yaml": []byte("_id: " + original.Id)}
		index := indexImportFolderRecords(records, []string{"basic", "z-original"}, files, prefix)
		if matched := index.match("", "basic", "Replacement"); matched != nil {
			t.Fatalf("%s: replacement claimed reserved record %v", prefix, matched)
		}
		if matched := index.match(original.Id, "z-original", "Original"); matched != original {
			t.Fatalf("%s: renamed folder lost its ID", prefix)
		}
	}
}

func TestExportFolderPreservesOlderNameAndFitsSuffix(t *testing.T) {
	collection := core.NewBaseCollection("folders")
	for _, name := range []string{"name", "created"} {
		collection.Fields.Add(&core.TextField{Name: name})
	}
	older, newer := core.NewRecord(collection), core.NewRecord(collection)
	older.Id, newer.Id = "zzz000000000000", "aaa000000000000"
	older.Set("created", "2026-01-01")
	newer.Set("created", "2026-01-02")
	name := strings.Repeat("a", 200)
	older.Set("name", name)
	newer.Set("name", name)

	folders := exportRecordFolders([]*core.Record{newer, older})
	if folders[older.Id] != name || folders[newer.Id] != name[:184]+"-"+newer.Id {
		t.Fatalf("unexpected folder assignments: %v", folders)
	}
	unicode := fitExportFolder(strings.Repeat("ñ", 190), "-"+newer.Id)
	if !utf8.ValidString(unicode) || len(unicode) > 255 || !strings.HasSuffix(unicode, "-"+newer.Id) {
		t.Fatalf("invalid portable suffix: %q (%d bytes)", unicode, len(unicode))
	}
}

func TestImportedFolderLookupRetiresSupersededAliases(t *testing.T) {
	collection := core.NewBaseCollection("folders")
	for _, name := range []string{"name", "folder"} {
		collection.Fields.Add(&core.TextField{Name: name})
	}
	original := core.NewRecord(collection)
	original.Id = "aaa000000000000"
	original.Set("name", "Original")
	original.Set("folder", "old")

	lookup := importRecordLookup([]storedFolder{{importedFolder: importedFolder{folder: "old", name: "Original", id: original.Id}, assigned: "old"}}, []importedFolder{
		{folder: "new", name: "Original", id: original.Id},
		{folder: "b", name: "old", id: "zzz000000000000"},
	})
	if lookup.resolve("old") != "zzz000000000000" || lookup.resolve("new") != original.Id {
		t.Fatalf("stale folder bindings: %v", lookup)
	}
}
