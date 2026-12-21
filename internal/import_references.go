package internal

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"gopkg.in/yaml.v3"
)

// validateImportPageReferences checks page dependencies before importing fields,
// uploads, or content. A partial archive may reference existing records, but an
// unresolved dependency must reject preview and apply rather than drop a section.
func validateImportPageReferences(app core.App, site *core.Record, files map[string][]byte) error {
	symbols, err := app.FindRecordsByFilter("site_symbols", "site = {:site}", "", 0, 0, dbx.Params{"site": site.Id})
	if err != nil {
		return err
	}
	blocks := importRecordLookup(snapshotFolders(symbols, exportRecordFolders(symbols)), nil)
	for _, folder := range findDirectories(files, "blocks/") {
		prefix := "blocks/" + folder + "/"
		if files[prefix+"config.yaml"] == nil && files[prefix+"component.svelte"] == nil && files[prefix+"fields.yaml"] == nil {
			continue
		}
		var config ExportedBlockConfig
		if data := files[prefix+"config.yaml"]; data != nil {
			if err := yaml.Unmarshal(data, &config); err != nil {
				return fmt.Errorf("%sconfig.yaml: %w", prefix, err)
			}
		}
		name := config.Name
		if name == "" {
			name = folder
		}
		for _, key := range []string{folder, strings.ToLower(folder), name, strings.ToLower(name), sanitizeFilename(name)} {
			blocks.byName[key] = folder
		}
	}
	paths, err := buildPagePathMap(app, site.Id)
	if err != nil {
		return err
	}
	type pageReference struct {
		file, path string
		page       ExportedPage
	}
	var incoming []pageReference
	var filenames []string
	for file := range files {
		filenames = append(filenames, file)
	}
	sort.Strings(filenames)
	for _, file := range filenames {
		if !strings.HasPrefix(file, "pages/") {
			continue
		}
		var suffix string
		for _, ext := range []string{".yaml", ".yml", ".json"} {
			if strings.HasSuffix(file, ext) {
				suffix = ext
				break
			}
		}
		if suffix == "" {
			continue
		}
		route := strings.TrimSuffix(strings.TrimPrefix(file, "pages/"), suffix)
		if route == "index" {
			route = ""
		} else {
			route = strings.TrimSuffix(route, "/index")
		}
		var page ExportedPage
		if err := yaml.Unmarshal(files[file], &page); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		incoming = append(incoming, pageReference{file, route, page})
	}
	moves := map[string]string{}
	for _, item := range incoming {
		if item.page.ID != "" {
			moves[item.page.ID] = item.path
		} else {
			var existing *core.Record
			if item.page.Slug != "" {
				existing, _ = app.FindFirstRecordByFilter("pages", "site = {:site} && slug = {:slug}", dbx.Params{"site": site.Id, "slug": item.page.Slug})
			}
			if existing == nil {
				existing, _ = app.FindFirstRecordByFilter("pages", "site = {:site} && name = {:name}", dbx.Params{"site": site.Id, "name": item.page.Name})
			}
			if existing != nil {
				moves[existing.Id] = item.path
			}
		}
	}
	paths = remapImportedPagePaths(paths, moves)
	for _, item := range incoming {
		paths[item.path] = "incoming"
	}
	for _, item := range incoming {
		if item.path != "" {
			parent := ""
			if slash := strings.LastIndex(item.path, "/"); slash >= 0 {
				parent = item.path[:slash]
			}
			if _, ok := paths[parent]; !ok {
				dependency := "pages/index.yaml"
				if parent != "" {
					dependency = "pages/" + parent + ".yaml or pages/" + parent + "/index.yaml"
				}
				return fmt.Errorf("%s: parent page %q is missing; include %s or create it on this site before uploading", item.file, parent, dependency)
			}
		}
		for index, section := range item.page.Sections {
			block := getString(section, "block")
			if blocks.resolve(block) == "" {
				return fmt.Errorf("%s: sections[%d].block references unknown block %q; include blocks/%s/ or correct the reference; no sections were removed", item.file, index, block, block)
			}
		}
	}
	return nil
}

// Omitted descendants retain their IDs and move with their closest imported
// ancestor. Compute from the original map so nested moves don't depend on order.
func remapImportedPagePaths(paths map[string]string, destinations map[string]string) map[string]string {
	moves := map[string]string{}
	for old, id := range paths {
		if next, ok := destinations[id]; ok && old != next && old != "" {
			moves[old] = next
		}
	}
	result := make(map[string]string, len(paths))
	for route, id := range paths {
		next, explicit := destinations[id]
		if !explicit {
			next = route
			closest := ""
			for old, destination := range moves {
				if strings.HasPrefix(route, old+"/") && len(old) > len(closest) {
					closest = old
					next = strings.TrimPrefix(destination+strings.TrimPrefix(route, old), "/")
				}
			}
		}
		result[next] = id
	}
	return result
}

type importedFolder struct {
	folder string
	name   string
	id     string
}

type storedFolder struct {
	importedFolder
	assigned string
}

func snapshotFolders(records []*core.Record, assigned map[string]string) []storedFolder {
	snapshot := make([]storedFolder, 0, len(records))
	for _, record := range records {
		snapshot = append(snapshot, storedFolder{
			importedFolder: importedFolder{id: record.Id, name: record.GetString("name"), folder: record.GetString("folder")},
			assigned:       assigned[record.Id],
		})
	}
	return snapshot
}

type importReferenceLookup struct {
	byName  map[string]string
	folders map[string]string
	stored  map[string]string // omitted record ID -> exact stored folder
}

var exportedFolderSuffix = regexp.MustCompile(`-([a-z0-9]{15})(?:-(?:[2-9]|[1-9][0-9]+))?$`)

func exportedFolderID(folder string, stored func(string) string) string {
	indices := exportedFolderSuffix.FindStringSubmatchIndex(folder)
	if indices == nil {
		return ""
	}
	id := folder[indices[2]:indices[3]]
	if stem := stored(id); stem != "" && portableFolderKey(fitExportFolder(stem, folder[indices[0]:])) == portableFolderKey(folder) {
		return id
	}
	return ""
}

func (lookup importReferenceLookup) resolve(folder string) string {
	if id := lookup.folders[folder]; id != "" {
		return id
	}
	if id := lookup.folders[strings.ToLower(folder)]; id != "" {
		return id
	}
	// Stored folders retain their exact spelling even if a collision caused
	// an earlier export to append the ID (and possibly a numeric suffix).
	if id := exportedFolderID(folder, func(id string) string { return lookup.stored[id] }); id != "" {
		return id
	}
	if id := lookup.byName[folder]; id != "" {
		return id
	}
	return lookup.byName[strings.ToLower(folder)]
}

// Resolve omitted records with their pre-import folders. Replacing a record
// retires its old aliases; explicit folders in the import take precedence.
func importRecordLookup(records []storedFolder, imported []importedFolder) importReferenceLookup {
	result := make(map[string]string)
	folders := make(map[string]string)
	replaced := make(map[string]bool, len(imported))
	for _, record := range imported {
		replaced[record.id] = true
	}
	addName := func(name, id string) {
		if name != "" {
			for _, key := range []string{name, strings.ToLower(name), sanitizeFilename(name)} {
				result[key] = id
			}
		}
	}
	for _, record := range records {
		if !replaced[record.id] {
			addName(record.name, record.id)
			folders[strings.ToLower(record.assigned)] = record.id
		}
	}
	for _, record := range imported {
		addName(record.name, record.id)
		folders[strings.ToLower(record.folder)] = record.id
	}
	stored := make(map[string]string)
	for _, record := range records {
		if record.folder != "" && !replaced[record.id] {
			folders[record.folder] = record.id
			stored[record.id] = record.folder
		}
	}
	for _, record := range records {
		if !replaced[record.id] {
			folders[record.assigned] = record.id
		}
	}
	for _, record := range imported {
		folders[record.folder] = record.id
	}
	return importReferenceLookup{byName: result, folders: folders, stored: stored}
}

// A move can free an unsuffixed name and change an omitted record's derived
// key. Persist its old assignment so retries still resolve references from
// the same archive, including assignments with numbered collision suffixes.
func preserveOmittedFolders(app core.App, siteID, collection string, previous []storedFolder, imported []importedFolder) error {
	if len(imported) == 0 || len(previous) == 0 {
		return nil
	}
	records, err := app.FindRecordsByFilter(collection, "site = {:site}", "", 0, 0, dbx.Params{"site": siteID})
	if err != nil {
		return err
	}
	current := exportRecordFolders(records)
	byID := make(map[string]*core.Record, len(records))
	stored := make(map[string]string, len(records))
	for _, record := range records {
		byID[record.Id] = record
		if folder := record.GetString("folder"); folder != "" {
			stored[portableFolderKey(folder)] = record.Id
		}
	}
	for _, record := range previous {
		live := byID[record.id]
		if live == nil || live.GetString("folder") != "" || current[record.id] == record.assigned || stored[portableFolderKey(record.assigned)] != "" {
			continue
		}
		live.Set("folder", record.assigned)
		if err := app.Save(live); err != nil {
			return fmt.Errorf("preserve folder %q for %s: %w", record.assigned, collection, err)
		}
	}
	return nil
}

// Index the records that existed before the import. New records in an archive
// may have the same display name, but each folder has its own identity.
type importFolderRecords struct {
	byID     map[string]*core.Record
	byFolder map[string]*core.Record
	byStored map[string]*core.Record
	byName   map[string]*core.Record
	folders  map[string]string
	incoming map[string]bool
	claimed  map[string]bool
	reserved map[string]bool
}

func indexImportFolderRecords(records []*core.Record, incomingFolders []string, files map[string][]byte, prefix string) importFolderRecords {
	index := importFolderRecords{
		byID:     make(map[string]*core.Record),
		byFolder: make(map[string]*core.Record),
		byStored: make(map[string]*core.Record),
		byName:   make(map[string]*core.Record),
		folders:  exportRecordFolders(records),
		incoming: make(map[string]bool, len(incomingFolders)),
		claimed:  make(map[string]bool),
		reserved: make(map[string]bool),
	}
	for _, folder := range incomingFolders {
		index.incoming[portableFolderKey(folder)] = true
		// Only reserve actual local IDs. Foreign IDs in a portable archive
		// still allow its folders to match records on the destination.
		var config struct {
			ID string `yaml:"_id"`
		}
		if yaml.Unmarshal(files[prefix+folder+"/config.yaml"], &config) == nil && config.ID != "" {
			index.reserved[config.ID] = true
		}
	}
	for _, record := range records {
		index.byID[record.Id] = record
		index.byFolder[portableFolderKey(index.folders[record.Id])] = record
		if stored := record.GetString("folder"); stored != "" && (index.byStored[stored] == nil || index.folders[record.Id] == stored) {
			index.byStored[stored] = record
		}
		for _, name := range []string{record.GetString("name"), sanitizeFilename(record.GetString("name"))} {
			previous, seen := index.byName[name]
			if !seen {
				index.byName[name] = record
			} else if previous != record {
				index.byName[name] = nil
			}
		}
	}
	return index
}

func (index importFolderRecords) match(id, folder, displayName string) *core.Record {
	record := index.byID[id]
	if record == nil {
		record = index.byStored[folder]
		if record == nil {
			record = index.byFolder[portableFolderKey(folder)]
		}
		if record == nil {
			aliasID := exportedFolderID(folder, func(id string) string {
				if candidate := index.byID[id]; candidate != nil {
					return candidate.GetString("folder")
				}
				return ""
			})
			record = index.byID[aliasID]
		}
		if record != nil && index.reserved[record.Id] {
			return nil
		}
	}
	if record == nil {
		// Legacy archives can use a record ID or a display name as a key.
		for _, legacy := range []*core.Record{index.byID[folder], index.byName[displayName], index.byName[folder]} {
			if legacy != nil && !index.claimed[legacy.Id] && !index.reserved[legacy.Id] && !index.incoming[portableFolderKey(index.folders[legacy.Id])] {
				record = legacy
				break
			}
		}
	}
	if record == nil || index.claimed[record.Id] {
		return nil
	}
	index.claimed[record.Id] = true
	return record
}
