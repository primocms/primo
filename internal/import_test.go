package internal

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"
	_ "github.com/primocms/primo/migrations"
	"gopkg.in/yaml.v3"
)

func TestResolvePageFieldRefEscapesCompoundSuggestion(t *testing.T) {
	ref := `heading"quoted`
	fields := map[string]map[string]string{"default": {ref: "field-id"}}
	aliases := importReferenceLookup{byName: make(map[string]string)}
	for key := range fields {
		aliases.byName[key] = key
	}
	id, warning := resolvePageFieldRef(ref, aliases, fields, "blocks/hero/fields.yaml", "heading", ref, "hero")
	if id != "field-id" || warning == nil {
		t.Fatalf("expected a resolved bare key with a warning, got %q, %#v", id, warning)
	}
	if !strings.Contains(warning.Message, `Prefer compound form "<page-type>--heading\"quoted"`) {
		t.Fatalf("compound suggestion contains an unescaped quote: %s", warning.Message)
	}
}

func TestResolvePageFieldRefWithSeparatorsInFolderAndKey(t *testing.T) {
	aliases := importReferenceLookup{folders: map[string]string{"basic": "a", "basic--duplicate": "b"}}
	fields := map[string]map[string]string{
		"a": {"other--title": "field-a"},
		"b": {"title": "field-b"},
	}
	for ref, want := range map[string]string{"basic--other--title": "field-a", "basic--duplicate--title": "field-b"} {
		got, warning := resolvePageFieldRef(ref, aliases, fields, "fields.yaml", "title", ref, "hero")
		if got != want || warning != nil {
			t.Errorf("%s: got %s, %v; want %s", ref, got, warning, want)
		}
	}
}

func TestImportReimportsBlockFieldsBeforePageContent(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	firstImport := map[string]string{
		"blocks/hero/config.yaml":        "name: hero\n",
		"blocks/hero/component.svelte":   "<section>{heading}</section>\n",
		"blocks/hero/fields.yaml":        "[]\n",
		"blocks/hero/content.yaml":       "{}\n",
		"page-types/default/config.yaml": "name: Default\nallowed_blocks:\n  - hero\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml":               "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":               "[]\n",
		"site/content.yaml":              "{}\n",
	}

	if _, err := processImport(app, site, zipFiles(t, firstImport), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	secondImport := map[string]string{
		"blocks/hero/config.yaml":      "name: hero\n",
		"blocks/hero/component.svelte": "<section>{heading}</section>\n",
		"blocks/hero/fields.yaml": "" +
			"- name: heading\n" +
			"  label: Heading\n" +
			"  type: text\n",
		"blocks/hero/content.yaml":       "{}\n",
		"page-types/default/config.yaml": "name: Default\nallowed_blocks:\n  - hero\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml": "" +
			"name: Home\n" +
			"page_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      heading: Persist me\n",
		"site/fields.yaml":  "[]\n",
		"site/content.yaml": "{}\n",
	}

	result, err := processImport(app, site, zipFiles(t, secondImport), false)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if len(result.Warnings) > 0 {
		t.Fatalf("expected no import warnings, got %#v", result.Warnings)
	}

	fields, err := app.FindRecordsByFilter("site_symbol_fields", "symbol.site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch symbol fields: %v", err)
	}
	if len(fields) != 1 || fields[0].GetString("key") != "heading" {
		t.Fatalf("expected heading field to be imported, got %#v", fields)
	}

	exportedZip, err := exportSiteToZip(app, site)
	if err != nil {
		t.Fatalf("export site: %v", err)
	}
	pageYAML := readZipFile(t, exportedZip, "pages/index.yaml")
	var page struct {
		Sections []struct {
			Content map[string]any `yaml:"content"`
		} `yaml:"sections"`
	}
	if err := yaml.Unmarshal([]byte(pageYAML), &page); err != nil {
		t.Fatalf("parse exported page: %v\n%s", err, pageYAML)
	}
	if len(page.Sections) != 1 {
		t.Fatalf("expected one exported section, got %#v", page.Sections)
	}
	if got := page.Sections[0].Content["heading"]; got != "Persist me" {
		t.Fatalf("expected heading content to survive export, got %#v\n%s", got, pageYAML)
	}
}

func TestImportReimportsPageTypeFieldsBeforePageContent(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	firstImport := map[string]string{
		"page-types/default/config.yaml": "name: Default\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml":               "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":               "[]\n",
		"site/content.yaml":              "{}\n",
	}

	if _, err := processImport(app, site, zipFiles(t, firstImport), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	secondImport := map[string]string{
		"page-types/default/config.yaml": "name: Default\n",
		"page-types/default/fields.yaml": "" +
			"- name: seo_title\n" +
			"  label: SEO title\n" +
			"  type: text\n" +
			"- name: seo_description\n" +
			"  label: SEO description\n" +
			"  type: textarea\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml": "" +
			"name: Home\n" +
			"page_type: Default\n" +
			"content:\n" +
			"  seo_title: Persist SEO\n" +
			"  seo_description: Stays here\n" +
			"sections: []\n",
		"site/fields.yaml":  "[]\n",
		"site/content.yaml": "{}\n",
	}

	result, err := processImport(app, site, zipFiles(t, secondImport), false)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if len(result.Warnings) > 0 {
		t.Fatalf("expected no import warnings, got %#v", result.Warnings)
	}

	fields, err := app.FindRecordsByFilter("page_type_fields", "page_type.site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch page type fields: %v", err)
	}
	fieldKeys := make(map[string]bool, len(fields))
	for _, field := range fields {
		fieldKeys[field.GetString("key")] = true
	}
	if !fieldKeys["seo_title"] || !fieldKeys["seo_description"] {
		t.Fatalf("expected SEO page type fields to be imported, got %#v", fieldKeys)
	}

	exportedZip, err := exportSiteToZip(app, site)
	if err != nil {
		t.Fatalf("export site: %v", err)
	}
	pageYAML := readZipFile(t, exportedZip, "pages/index.yaml")
	var page struct {
		Content map[string]any `yaml:"content"`
		Fields  map[string]any `yaml:"fields"`
	}
	if err := yaml.Unmarshal([]byte(pageYAML), &page); err != nil {
		t.Fatalf("parse exported page: %v\n%s", err, pageYAML)
	}
	// Page-level values import from legacy `content:` (above) but must export
	// under canonical `fields:`.
	if got := page.Fields["seo_title"]; got != "Persist SEO" {
		t.Fatalf("expected seo_title to survive export under fields, got %#v\n%s", got, pageYAML)
	}
	if got := page.Fields["seo_description"]; got != "Stays here" {
		t.Fatalf("expected seo_description to survive export under fields, got %#v\n%s", got, pageYAML)
	}
	if len(page.Content) > 0 {
		t.Fatalf("expected page type values to export as fields, got legacy content %#v\n%s", page.Content, pageYAML)
	}
}

func TestImportExportPageTypeConfigUsesUnderscoreID(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	files := map[string]string{
		"page-types/default/config.yaml": "" +
			"_id: canonical123456\n" +
			"name: Default\n" +
			"icon: mdi:file-document-outline\n" +
			"color: \"#2B407D\"\n" +
			"allowed_blocks: []\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml":               "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":               "[]\n",
		"site/content.yaml":              "{}\n",
	}

	if _, err := processImport(app, site, zipFiles(t, files), false); err != nil {
		t.Fatalf("import page type with _id key: %v", err)
	}

	exportedZip, err := exportSiteToZip(app, site)
	if err != nil {
		t.Fatalf("export site: %v", err)
	}

	configYAML := readZipFile(t, exportedZip, "page-types/default/config.yaml")
	if !strings.HasPrefix(configYAML, "_id: ") {
		t.Fatalf("expected exported page-type config to start with _id, got:\n%s", configYAML)
	}

	var config map[string]any
	if err := yaml.Unmarshal([]byte(configYAML), &config); err != nil {
		t.Fatalf("parse exported page type config: %v\n%s", err, configYAML)
	}
	if _, ok := config["_id"]; !ok {
		t.Fatalf("expected exported page-type config to contain _id, got %#v\n%s", config, configYAML)
	}
	if _, ok := config["id"]; ok {
		t.Fatalf("expected exported page-type config to omit legacy id key, got %#v\n%s", config, configYAML)
	}
}

func TestImportRejectsPageTypeConfigLegacyID(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	files := map[string]string{
		"page-types/default/config.yaml": "id: legacy123456789\nname: Default\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml":               "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":               "[]\n",
		"site/content.yaml":              "{}\n",
	}

	_, err := processImport(app, site, zipFiles(t, files), false)
	if err == nil {
		t.Fatal("expected import to reject page type config with legacy id key")
	}
	if !strings.Contains(err.Error(), "unsupported property `id`") {
		t.Fatalf("expected unsupported id error, got %v", err)
	}
}

func TestImportExportScaffoldBlockFieldsRoundTrip(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	scaffoldedFieldsYAML := "" +
		"- name: headline\n" +
		"  label: Headline\n" +
		"  type: text\n" +
		"- name: cta\n" +
		"  label: Cta\n" +
		"  type: link\n" +
		"- name: features\n" +
		"  label: Features\n" +
		"  type: repeater\n" +
		"  subfields:\n" +
		"    - name: title\n" +
		"      label: Title\n" +
		"      type: text\n" +
		"    - name: description\n" +
		"      label: Description\n" +
		"      type: text\n"

	files := map[string]string{
		"blocks/pricing-table/config.yaml": "name: Pricing Table\n",
		"blocks/pricing-table/component.svelte": "" +
			"<script>\n" +
			"  let { headline, cta, features } = $props();\n" +
			"</script>\n" +
			"\n" +
			"<section>{headline}</section>\n",
		"blocks/pricing-table/fields.yaml":  scaffoldedFieldsYAML,
		"blocks/pricing-table/content.yaml": "headline: \"\"\ncta:\n  url: \"\"\n  label: \"\"\nfeatures: []\n",
		"page-types/default/config.yaml":    "name: Default\nallowed_blocks:\n  - pricing-table\n",
		"page-types/default/fields.yaml":    "[]\n",
		"page-types/default/layout.yaml":    "{}\n",
		"pages/index.yaml":                  "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":                  "[]\n",
		"site/content.yaml":                 "{}\n",
	}

	result, err := processImport(app, site, zipFiles(t, files), false)
	if err != nil {
		t.Fatalf("import scaffolded block: %v", err)
	}
	if len(result.Warnings) > 0 {
		t.Fatalf("expected no import warnings, got %#v", result.Warnings)
	}

	exportedZip, err := exportSiteToZip(app, site)
	if err != nil {
		t.Fatalf("export site: %v", err)
	}

	exportedFieldsYAML := readZipFile(t, exportedZip, "blocks/pricing-table/fields.yaml")
	expected := normalizeFieldsYAMLForComparison(t, scaffoldedFieldsYAML)
	actual := normalizeFieldsYAMLForComparison(t, exportedFieldsYAML)
	if !reflect.DeepEqual(expected, actual) {
		t.Fatalf("expected scaffolded fields.yaml to round-trip schema-equivalent\nexpected: %#v\nactual:   %#v\nexported YAML:\n%s", expected, actual, exportedFieldsYAML)
	}
}

func TestImportReturnsPageTypeConfigIDForWriteBack(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	files := map[string]string{
		"page-types/default/config.yaml": "name: Default\nallowed_blocks: []\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml":               "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":               "[]\n",
		"site/content.yaml":              "{}\n",
	}

	result, err := processImport(app, site, zipFiles(t, files), false)
	if err != nil {
		t.Fatalf("import page type without _id: %v", err)
	}

	created := result.CreatedIDs["page-types/default/config.yaml"]
	if created == nil || created["_id"] == "" {
		t.Fatalf("expected page type config _id in created IDs, got %#v", result.CreatedIDs)
	}
}

func TestImportMatchesBlockByConfigIDAndUpdatesName(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	firstImport := map[string]string{
		"blocks/hero/config.yaml":        "name: Hero\n",
		"blocks/hero/component.svelte":   "<section>{heading}</section>\n",
		"blocks/hero/fields.yaml":        "[]\n",
		"blocks/hero/content.yaml":       "{}\n",
		"page-types/default/config.yaml": "name: Default\nallowed_blocks:\n  - hero\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml":               "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":               "[]\n",
		"site/content.yaml":              "{}\n",
	}

	if _, err := processImport(app, site, zipFiles(t, firstImport), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	symbols, err := app.FindRecordsByFilter("site_symbols", "site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch symbols after first import: %v", err)
	}
	if len(symbols) != 1 {
		t.Fatalf("expected one symbol after first import, got %#v", symbols)
	}
	blockID := symbols[0].Id

	secondImport := map[string]string{
		"blocks/hero-renamed/config.yaml":      "_id: " + blockID + "\nname: Hero Renamed\n",
		"blocks/hero-renamed/component.svelte": "<section>{heading}</section>\n",
		"blocks/hero-renamed/fields.yaml":      "[]\n",
		"blocks/hero-renamed/content.yaml":     "{}\n",
		"page-types/default/config.yaml":       "name: Default\nallowed_blocks:\n  - hero-renamed\n",
		"page-types/default/fields.yaml":       "[]\n",
		"page-types/default/layout.yaml":       "{}\n",
		"pages/index.yaml":                     "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":                     "[]\n",
		"site/content.yaml":                    "{}\n",
	}

	if _, err := processImport(app, site, zipFiles(t, secondImport), false); err != nil {
		t.Fatalf("second import: %v", err)
	}

	symbols, err = app.FindRecordsByFilter("site_symbols", "site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch symbols after second import: %v", err)
	}
	if len(symbols) != 1 {
		t.Fatalf("expected import to reuse existing block by _id, got %#v", symbols)
	}
	if symbols[0].Id != blockID {
		t.Fatalf("expected block ID %s to be preserved, got %s", blockID, symbols[0].Id)
	}
	if got := symbols[0].GetString("name"); got != "Hero Renamed" {
		t.Fatalf("expected block display name to update, got %q", got)
	}
}

// TestUpdatedTimestampStableOnNoOpReimport answered a single question that
// determines whether per-record versioning can use PocketBase's native
// `updated` column or whether we need to add an explicit sync_version.
//
// FINDING (this is a design probe, not a feature guard — it is skipped so it
// doesn't gate CI): the answer is NO. On a no-op reimport of identical content,
// some records have `updated` bumped and at least one is delete+inserted (its id
// changes) under transactional bulk save. So native `updated` is NOT reliable
// for conflict detection, and ID-based version tracking is also unsafe for the
// delete+insert collections. A real sync layer will need explicit sync_version
// columns + manual bumps in every write path. Un-skip to re-measure if the
// import write path changes.
//
// If `updated` advances on records whose content is identical between two
// imports, the native column is dirty under transactional bulk save and the
// "use native updated" sync strategy collapses — every reimport would mark
// every record as remotely changed, defeating conflict detection. In that
// case we'd need explicit sync_version columns + manual bumps in every
// write path, which is a much larger project.
//
// Strategy: import a small site, capture updated timestamps for every
// syncable record, sleep one second to ensure any new write would produce
// a strictly later timestamp, import the exact same content again, and
// compare per-record. Any record whose updated advanced is a record that
// PocketBase touched even though its content didn't change.
func TestUpdatedTimestampStableOnNoOpReimport(t *testing.T) {
	// Design probe whose question is already answered (see FINDING above).
	// Skipped so the suite stays green; the measurement logic is retained so it
	// can be re-run by removing this line if the import write path changes.
	t.Skip("design probe: native `updated`/ids are not stable on no-op reimport; sync needs explicit sync_version")

	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	files := map[string]string{
		"blocks/hero/config.yaml":      "name: hero\n",
		"blocks/hero/component.svelte": "<section>{heading}</section>\n",
		"blocks/hero/fields.yaml": "" +
			"- name: heading\n" +
			"  label: Heading\n" +
			"  type: text\n",
		"blocks/hero/content.yaml":       "heading: Default heading\n",
		"page-types/default/config.yaml": "name: Default\nallowed_blocks:\n  - hero\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml": "" +
			"name: Home\n" +
			"page_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      heading: Hello world\n",
		"site/fields.yaml":  "[]\n",
		"site/content.yaml": "{}\n",
	}

	if _, err := processImport(app, site, zipFiles(t, files), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	// Collections that the sync layer cares about. If any of these
	// advance on a no-op reimport, native `updated` is unusable for
	// conflict detection.
	syncCollections := []string{
		"sites",
		"site_symbols",
		"site_symbol_fields",
		"site_symbol_entries",
		"page_types",
		"pages",
		"page_sections",
	}

	type snapshot struct {
		ids      map[string]bool   // record IDs present in this collection
		updateds map[string]string // id -> updated timestamp
	}
	capture := func(label string) map[string]snapshot {
		out := map[string]snapshot{}
		for _, name := range syncCollections {
			records, err := app.FindRecordsByFilter(name, "1=1", "", 0, 0, nil)
			if err != nil {
				t.Fatalf("fetch %s %s: %v", name, label, err)
			}
			snap := snapshot{ids: map[string]bool{}, updateds: map[string]string{}}
			for _, r := range records {
				snap.ids[r.Id] = true
				snap.updateds[r.Id] = r.GetString("updated")
			}
			out[name] = snap
		}
		return out
	}

	before := capture("before")

	totalBefore := 0
	for _, snap := range before {
		totalBefore += len(snap.ids)
	}
	if totalBefore == 0 {
		t.Fatal("no records captured before reimport — test setup is wrong")
	}

	// Sleep enough that any genuine save would produce a strictly later
	// updated timestamp. PocketBase stores updated at second granularity
	// (or finer depending on config); 1.1s covers second-precision and
	// gives clear separation if it's finer.
	time.Sleep(1100 * time.Millisecond)

	if _, err := processImport(app, site, zipFiles(t, files), false); err != nil {
		t.Fatalf("second import: %v", err)
	}

	after := capture("after")

	var (
		recreatedCount int // record existed before, gone after; new record(s) appeared
		bumpedCount    int // same id, different updated
		stableCount    int // same id, same updated
	)
	bumpDetails := []string{}
	recreateDetails := []string{}

	for _, name := range syncCollections {
		beforeSnap := before[name]
		afterSnap := after[name]

		for id, beforeTs := range beforeSnap.updateds {
			if afterSnap.ids[id] {
				afterTs := afterSnap.updateds[id]
				if afterTs == beforeTs {
					stableCount++
				} else {
					bumpedCount++
					if len(bumpDetails) < 10 {
						bumpDetails = append(bumpDetails, name+"/"+id+" "+beforeTs+" -> "+afterTs)
					}
				}
			} else {
				recreatedCount++
				if len(recreateDetails) < 10 {
					recreateDetails = append(recreateDetails, name+"/"+id+" disappeared")
				}
			}
		}
	}

	t.Logf("Verification result: stable=%d bumped=%d recreated=%d (of %d total before)",
		stableCount, bumpedCount, recreatedCount, totalBefore)

	if recreatedCount > 0 {
		t.Logf("VERIFICATION FAILED (recreated): %d records had their IDs vanish on no-op reimport.", recreatedCount)
		t.Logf("PocketBase is delete+insert, not update-in-place, for these record types.")
		t.Logf("This is worse than `updated` drift — IDs aren't stable across reimports,")
		t.Logf("which means version tracking by ID is also unreliable for these collections.")
		for _, d := range recreateDetails {
			t.Logf("  %s", d)
		}
	}
	if bumpedCount > 0 {
		t.Logf("VERIFICATION FAILED (bumped): %d records had updated advance despite identical content.", bumpedCount)
		t.Logf("Native `updated` is unusable for sync versioning on these collections;")
		t.Logf("explicit sync_version columns + manual bumps would be required.")
		for _, d := range bumpDetails {
			t.Logf("  %s", d)
		}
	}

	if recreatedCount > 0 || bumpedCount > 0 {
		t.FailNow()
	}

	t.Logf("VERIFICATION PASSED: %d records, none drifted on no-op reimport.", stableCount)
	t.Logf("Native `updated` is safe to use as the sync version primitive.")
}

func newImportTestApp(t *testing.T) *pocketbase.PocketBase {
	t.Helper()

	app := pocketbase.NewWithConfig(pocketbase.Config{
		DefaultDataDir: t.TempDir(),
		DefaultDev:     true,
	})
	if err := app.Bootstrap(); err != nil {
		t.Fatalf("bootstrap test app: %v", err)
	}
	if err := app.RunAppMigrations(); err != nil {
		t.Fatalf("run app migrations: %v", err)
	}
	return app
}

func createImportTestSite(t *testing.T, app *pocketbase.PocketBase) *core.Record {
	t.Helper()

	groupID, err := ensureDefaultGroup(app)
	if err != nil {
		t.Fatalf("create default group: %v", err)
	}

	sites, err := app.FindCollectionByNameOrId("sites")
	if err != nil {
		t.Fatalf("find sites collection: %v", err)
	}
	site := core.NewRecord(sites)
	site.Set("name", "Import Test")
	site.Set("host", "import-test.localhost")
	site.Set("group", groupID)
	if err := app.Save(site); err != nil {
		t.Fatalf("save test site: %v", err)
	}
	return site
}

func zipFiles(t *testing.T, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func readZipFile(t *testing.T, zipData []byte, name string) string {
	t.Helper()

	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", name, err)
		}
		defer rc.Close()
		data, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("read zip entry %s: %v", name, err)
		}
		return string(data)
	}
	t.Fatalf("missing zip entry %s", name)
	return ""
}

func normalizeFieldsYAMLForComparison(t *testing.T, yamlText string) []map[string]interface{} {
	t.Helper()

	var doc interface{}
	if err := yaml.Unmarshal([]byte(yamlText), &doc); err != nil {
		t.Fatalf("parse fields yaml: %v\n%s", err, yamlText)
	}

	fields, ok := doc.([]interface{})
	if !ok {
		t.Fatalf("fields.yaml must be a bare list, got %T\n%s", doc, yamlText)
	}

	return normalizeFieldEntriesForComparison(t, fields)
}

func normalizeFieldEntriesForComparison(t *testing.T, entries []interface{}) []map[string]interface{} {
	t.Helper()

	normalized := make([]map[string]interface{}, 0, len(entries))
	for _, entry := range entries {
		field, ok := entry.(map[string]interface{})
		if !ok {
			t.Fatalf("field entry must be an object, got %T", entry)
		}

		out := make(map[string]interface{})
		for _, key := range []string{"name", "label", "type", "config"} {
			if value, ok := field[key]; ok {
				out[key] = value
			}
		}

		if subfields, ok := field["subfields"]; ok {
			out["subfields"] = normalizeFieldEntriesForComparison(t, asInterfaceSlice(t, subfields))
		}

		normalized = append(normalized, out)
	}

	return normalized
}

func asInterfaceSlice(t *testing.T, value interface{}) []interface{} {
	t.Helper()

	items, ok := value.([]interface{})
	if !ok {
		t.Fatalf("subfields must be a list, got %T", value)
	}
	return items
}

// zipFilesBinary is a parallel to zipFiles that accepts raw bytes per entry,
// for tests that need to ship non-UTF-8 content (e.g. image binaries).
func zipFilesBinary(t *testing.T, files map[string][]byte) []byte {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

// fakePNG returns the smallest valid PNG payload that PocketBase's file
// validation will accept (1x1 transparent pixel). Using a real PNG avoids
// surprises where the file storage layer sniffs mime types or rejects
// zero-byte uploads.
func fakePNG() []byte {
	return []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
		0x89, 0x00, 0x00, 0x00, 0x0D, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
		0x42, 0x60, 0x82,
	}
}

func TestImportUploadsResolvesSymbolicPathAndRoundTrips(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	pngBytes := fakePNG()
	firstImport := map[string][]byte{
		"uploads/hero.png":               pngBytes,
		"blocks/hero/config.yaml":        []byte("name: hero\n"),
		"blocks/hero/component.svelte":   []byte("<section><img src={image.url} alt={image.alt} /></section>\n"),
		"blocks/hero/fields.yaml":        []byte("- name: image\n  label: Image\n  type: image\n"),
		"blocks/hero/content.yaml":       []byte("{}\n"),
		"page-types/default/config.yaml": []byte("name: Default\nallowed_blocks:\n  - hero\n"),
		"page-types/default/fields.yaml": []byte("[]\n"),
		"page-types/default/layout.yaml": []byte("{}\n"),
		"pages/index.yaml": []byte("" +
			"name: Home\n" +
			"page_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      image:\n" +
			"        url: \"\"\n" +
			"        alt: A hero image\n" +
			"        upload: uploads/hero.png\n"),
		"site/fields.yaml":  []byte("[]\n"),
		"site/content.yaml": []byte("{}\n"),
	}

	result, err := processImport(app, site, zipFilesBinary(t, firstImport), false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	if len(result.Warnings) > 0 {
		t.Fatalf("expected no warnings on first import, got %#v", result.Warnings)
	}

	// CLI consumes created_ids["uploads/.manifest.json"]["_uploads"] to rename
	// local files and rewrite yaml symbolic refs. Verify the shape.
	manifestCreated, ok := result.CreatedIDs["uploads/.manifest.json"]
	if !ok {
		t.Fatalf("expected created_ids to include uploads/.manifest.json")
	}
	uploadsBlob, ok := manifestCreated["_uploads"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected _uploads map under uploads manifest, got %#v", manifestCreated)
	}
	heroEntry, ok := uploadsBlob["hero.png"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected hero.png entry under _uploads, got %#v", uploadsBlob)
	}
	if heroEntry["id"] == nil || heroEntry["id"] == "" {
		t.Fatalf("expected hero.png entry to carry an id, got %#v", heroEntry)
	}
	if canonical, _ := heroEntry["canonical"].(string); !strings.HasPrefix(canonical, "hero_") {
		t.Fatalf("expected canonical name like hero_xxx.png, got %#v", heroEntry["canonical"])
	}

	// The upload should have produced exactly one site_uploads record whose
	// filename matches what was on disk.
	uploads, err := app.FindRecordsByFilter("site_uploads", "site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch uploads: %v", err)
	}
	if len(uploads) != 1 {
		t.Fatalf("expected 1 site_uploads record, got %d", len(uploads))
	}
	uploadRec := uploads[0]
	// PocketBase appends a random suffix to the stored filename, so the
	// extension and base name are stable but a 10-char hash sits between
	// them: hero.png → hero_xxxxxxxxxx.png.
	stored := uploadRec.GetString("file")
	if !strings.HasPrefix(stored, "hero_") || !strings.HasSuffix(stored, ".png") {
		t.Fatalf("expected stored filename like hero_xxx.png, got %q", stored)
	}
	// Confirm the binary actually landed on disk under the suffixed name.
	// The storage dir is keyed by collection id (not its name) and record id.
	storagePath := app.DataDir() + "/storage/" + uploadRec.Collection().Id + "/" + uploadRec.Id + "/" + stored
	if _, err := os.Stat(storagePath); err != nil {
		t.Fatalf("upload binary missing on disk: %s err=%v", storagePath, err)
	}

	// The page section entry that backs the `image` field should now hold the
	// upload record id, not the symbolic uploads/hero.png path.
	entries, err := app.FindRecordsByFilter("page_section_entries", "field.symbol.site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch page section entries: %v", err)
	}
	var imageEntry *core.Record
	for _, e := range entries {
		raw := e.GetString("value")
		if strings.Contains(raw, "hero.png") || strings.Contains(raw, uploadRec.Id) {
			imageEntry = e
			break
		}
	}
	if imageEntry == nil {
		t.Fatalf("did not find image entry referencing the upload; entries: %d", len(entries))
	}
	rawValue := imageEntry.GetString("value")
	if !strings.Contains(rawValue, uploadRec.Id) {
		t.Fatalf("expected entry value to reference upload id %s, got %s", uploadRec.Id, rawValue)
	}
	if strings.Contains(rawValue, "uploads/hero.png") {
		t.Fatalf("symbolic path leaked into stored value: %s", rawValue)
	}

	// Round-trip: export and confirm both the manifest and the binary are in
	// the zip, then re-import that zip and confirm no new records or warnings.
	exportedZip, err := exportSiteToZip(app, site)
	if err != nil {
		t.Fatalf("export site: %v", err)
	}
	// Export uses the canonical (suffixed) name, mirroring what was on disk.
	exportedBinary := readZipFileBytes(t, exportedZip, "uploads/"+stored)
	if !bytes.Equal(exportedBinary, pngBytes) {
		t.Fatalf("exported upload bytes don't match: in=%d out=%d", len(pngBytes), len(exportedBinary))
	}
	manifestJSON := readZipFile(t, exportedZip, "uploads/.manifest.json")
	if !strings.Contains(manifestJSON, uploadRec.Id) {
		t.Fatalf("manifest missing upload id %s: %s", uploadRec.Id, manifestJSON)
	}
	if !strings.Contains(manifestJSON, stored) {
		t.Fatalf("manifest missing filename %s: %s", stored, manifestJSON)
	}

	uploadsBeforeReimport := len(uploads)
	reimportResult, err := processImport(app, site, exportedZip, false)
	if err != nil {
		t.Fatalf("re-import: %v", err)
	}
	for _, w := range reimportResult.Warnings {
		if w.Kind == "orphan_upload" {
			t.Fatalf("unexpected orphan_upload warning on no-op re-import: %#v", w)
		}
	}
	uploadsAfter, err := app.FindRecordsByFilter("site_uploads", "site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch uploads after reimport: %v", err)
	}
	if len(uploadsAfter) != uploadsBeforeReimport {
		t.Fatalf("re-import created duplicate uploads: before=%d after=%d", uploadsBeforeReimport, len(uploadsAfter))
	}
}

// Image values carry an optional focal_point that must survive push/pull
// untouched, so blocks keep cropping around the editor's chosen point.
func TestImportExportImageFocalPointRoundTrip(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)
	files := map[string]string{
		"blocks/hero/config.yaml":        "name: hero\n",
		"blocks/hero/component.svelte":   "<img src={image.url} alt={image.alt} style:object-position={image.position} />\n",
		"blocks/hero/fields.yaml":        "- name: image\n  label: Image\n  type: image\n",
		"blocks/hero/content.yaml":       "{}\n",
		"page-types/default/config.yaml": "name: Default\nallowed_blocks:\n  - hero\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml": "" +
			"name: Home\n" +
			"page_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      image:\n" +
			"        url: https://example.com/hero.jpg\n" +
			"        alt: A hero image\n" +
			"        focal_point:\n" +
			"          x: 0.25\n" +
			"          y: 0.8\n",
		"site/fields.yaml":  "[]\n",
		"site/content.yaml": "{}\n",
	}
	if _, err := processImport(app, site, zipFiles(t, files), false); err != nil {
		t.Fatalf("import: %v", err)
	}

	exportedZip, err := exportSiteToZip(app, site)
	if err != nil {
		t.Fatalf("export site: %v", err)
	}
	var page struct {
		Sections []struct {
			Content map[string]struct {
				FocalPoint map[string]float64 `yaml:"focal_point"`
			} `yaml:"content"`
		} `yaml:"sections"`
	}
	if err := yaml.Unmarshal([]byte(readZipFile(t, exportedZip, "pages/index.yaml")), &page); err != nil {
		t.Fatalf("parse exported page: %v", err)
	}
	if len(page.Sections) != 1 {
		t.Fatalf("expected 1 exported section, got %d", len(page.Sections))
	}
	if got := page.Sections[0].Content["image"].FocalPoint; got["x"] != 0.25 || got["y"] != 0.8 {
		t.Fatalf("expected focal_point {x: 0.25, y: 0.8} to round-trip, got %#v", got)
	}
}

func TestImportUploadsEmitsOrphanWarning(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	// Seed an upload via a first push.
	pngBytes := fakePNG()
	seed := map[string][]byte{
		"uploads/keep-me.png":            pngBytes,
		"blocks/hero/config.yaml":        []byte("name: hero\n"),
		"blocks/hero/component.svelte":   []byte("<section />\n"),
		"blocks/hero/fields.yaml":        []byte("[]\n"),
		"blocks/hero/content.yaml":       []byte("{}\n"),
		"page-types/default/config.yaml": []byte("name: Default\nallowed_blocks:\n  - hero\n"),
		"page-types/default/fields.yaml": []byte("[]\n"),
		"page-types/default/layout.yaml": []byte("{}\n"),
		"pages/index.yaml":               []byte("name: Home\npage_type: Default\nsections: []\n"),
		"site/fields.yaml":               []byte("[]\n"),
		"site/content.yaml":              []byte("{}\n"),
	}
	if _, err := processImport(app, site, zipFilesBinary(t, seed), false); err != nil {
		t.Fatalf("seed import: %v", err)
	}

	// After the seed push, the storage name is suffixed — pick it up from the
	// DB record so the orphan manifest references the same canonical name.
	seedRecs, err := app.FindRecordsByFilter("site_uploads", "site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil || len(seedRecs) != 1 {
		t.Fatalf("seed push didn't produce exactly one upload: %v err=%v", seedRecs, err)
	}
	seedFilename := seedRecs[0].GetString("file")

	// Push again with the manifest still mentioning the seed file, but the
	// binary missing from disk. Expect an orphan_upload warning and the
	// record to be preserved (no auto-deletion).
	manifestJSON := fmt.Sprintf(`{%q:{"id":"placeholder","url":"/api/files/site_uploads/placeholder/%s"}}`, seedFilename, seedFilename)
	manifestOnly := map[string][]byte{
		"uploads/.manifest.json":         []byte(manifestJSON),
		"blocks/hero/config.yaml":        []byte("name: hero\n"),
		"blocks/hero/component.svelte":   []byte("<section />\n"),
		"blocks/hero/fields.yaml":        []byte("[]\n"),
		"blocks/hero/content.yaml":       []byte("{}\n"),
		"page-types/default/config.yaml": []byte("name: Default\nallowed_blocks:\n  - hero\n"),
		"page-types/default/fields.yaml": []byte("[]\n"),
		"page-types/default/layout.yaml": []byte("{}\n"),
		"pages/index.yaml":               []byte("name: Home\npage_type: Default\nsections: []\n"),
		"site/fields.yaml":               []byte("[]\n"),
		"site/content.yaml":              []byte("{}\n"),
	}
	result, err := processImport(app, site, zipFilesBinary(t, manifestOnly), false)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}

	var orphanFound bool
	for _, w := range result.Warnings {
		if w.Kind == "orphan_upload" && w.Path == seedFilename {
			orphanFound = true
			break
		}
	}
	if !orphanFound {
		t.Fatalf("expected orphan_upload warning for %s, got %#v", seedFilename, result.Warnings)
	}

	uploadsAfter, err := app.FindRecordsByFilter("site_uploads", "site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch uploads after orphan push: %v", err)
	}
	if len(uploadsAfter) != 1 {
		t.Fatalf("orphan push must not delete records: have %d (expected 1)", len(uploadsAfter))
	}
	// Also verify the disk file actually exists from the seed push — otherwise
	// the "no-delete" guarantee is hollow because there was never a file.
	rec := uploadsAfter[0]
	diskPath := app.DataDir() + "/storage/" + rec.Collection().Id + "/" + rec.Id + "/" + rec.GetString("file")
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("seed upload missing on disk: %s err=%v", diskPath, err)
	}
}

func readZipFileBytes(t *testing.T, zipData []byte, name string) []byte {
	t.Helper()

	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", name, err)
		}
		defer rc.Close()
		data, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("read zip entry %s: %v", name, err)
		}
		return data
	}
	t.Fatalf("missing zip entry %s", name)
	return nil
}

// TestImportLayoutBodySectionsRoundTrip verifies that layout.yaml header/body/footer
// sections import into page_type_sections with the right zones, that a body block
// outside allowed_blocks is accepted without warning (seed-only, by design), and
// that the layout round-trips back out through export with body preserved.
func TestImportLayoutBodySectionsRoundTrip(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	files := map[string]string{
		"blocks/site-header/config.yaml":      "name: site-header\n",
		"blocks/site-header/component.svelte": "<header>hi</header>\n",
		"blocks/site-header/fields.yaml":      "[]\n",
		"blocks/site-header/content.yaml":     "{}\n",
		"blocks/site-footer/config.yaml":      "name: site-footer\n",
		"blocks/site-footer/component.svelte": "<footer>bye</footer>\n",
		"blocks/site-footer/fields.yaml":      "[]\n",
		"blocks/site-footer/content.yaml":     "{}\n",
		// hero carries a field so we can assert body content survives the round-trip
		"blocks/hero/config.yaml":      "name: hero\n",
		"blocks/hero/component.svelte": "<section>{heading}</section>\n",
		"blocks/hero/fields.yaml": "" +
			"- name: heading\n" +
			"  label: Heading\n" +
			"  type: text\n",
		"blocks/hero/content.yaml": "{}\n",
		// cta is intentionally NOT in allowed_blocks — a one-off body seed block.
		"blocks/cta/config.yaml":      "name: cta\n",
		"blocks/cta/component.svelte": "<div>cta</div>\n",
		"blocks/cta/fields.yaml":      "[]\n",
		"blocks/cta/content.yaml":     "{}\n",
		// allowed_blocks lists only hero (dynamic type); cta is omitted on purpose.
		"page-types/default/config.yaml": "name: Default\nallowed_blocks:\n  - hero\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "" +
			"header:\n" +
			"  - block: site-header\n" +
			"body:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      heading: Welcome\n" +
			"  - block: cta\n" +
			"footer:\n" +
			"  - block: site-footer\n",
		"pages/index.yaml":  "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":  "[]\n",
		"site/content.yaml": "{}\n",
	}

	result, err := processImport(app, site, zipFiles(t, files), false)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	// cta is outside allowed_blocks but IS a registered symbol, so no warning.
	if len(result.Warnings) > 0 {
		t.Fatalf("expected no import warnings, got %#v", result.Warnings)
	}

	// Resolve the page type, then assert the imported section zones.
	pageTypes, err := app.FindRecordsByFilter("page_types", "site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil || len(pageTypes) != 1 {
		t.Fatalf("fetch page type: %v (%d found)", err, len(pageTypes))
	}
	sections, err := app.FindRecordsByFilter("page_type_sections", "page_type = {:pt}", "+zone,+index", 0, 0, map[string]any{"pt": pageTypes[0].Id})
	if err != nil {
		t.Fatalf("fetch page type sections: %v", err)
	}
	zoneCounts := map[string]int{}
	for _, s := range sections {
		zoneCounts[s.GetString("zone")]++
	}
	if zoneCounts["header"] != 1 || zoneCounts["body"] != 2 || zoneCounts["footer"] != 1 {
		t.Fatalf("unexpected zone counts: %#v", zoneCounts)
	}

	// Round-trip: export and confirm body survives with its content.
	exportedZip, err := exportSiteToZip(app, site)
	if err != nil {
		t.Fatalf("export site: %v", err)
	}
	layoutYAML := readZipFile(t, exportedZip, "page-types/default/layout.yaml")
	var layout struct {
		Header []struct {
			Block string `yaml:"block"`
		} `yaml:"header"`
		Body []struct {
			Block   string         `yaml:"block"`
			Content map[string]any `yaml:"content"`
		} `yaml:"body"`
		Footer []struct {
			Block string `yaml:"block"`
		} `yaml:"footer"`
	}
	if err := yaml.Unmarshal([]byte(layoutYAML), &layout); err != nil {
		t.Fatalf("parse exported layout: %v\n%s", err, layoutYAML)
	}
	if len(layout.Header) != 1 || len(layout.Body) != 2 || len(layout.Footer) != 1 {
		t.Fatalf("unexpected exported layout shape: %#v\n%s", layout, layoutYAML)
	}
	if layout.Body[0].Block != "hero" || layout.Body[1].Block != "cta" {
		t.Fatalf("body section order/blocks wrong: %#v\n%s", layout.Body, layoutYAML)
	}
	if got := layout.Body[0].Content["heading"]; got != "Welcome" {
		t.Fatalf("body content did not survive round-trip, got %#v\n%s", got, layoutYAML)
	}

	// Importing body must not have created any pages or page sections.
	pageSections, err := app.FindRecordsByFilter("page_sections", "page.site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch page sections: %v", err)
	}
	if len(pageSections) != 0 {
		t.Fatalf("import seeded page sections from layout body, expected none, got %d", len(pageSections))
	}
}

// TestImportLayoutBodyMissingSymbolWarns verifies that a body block referencing an
// unregistered symbol (no blocks/<name>/) produces a missing_symbol warning, unlike
// the allowed_blocks case which is silent.
func TestImportLayoutBodyMissingSymbolWarns(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()

	site := createImportTestSite(t, app)

	files := map[string]string{
		"page-types/default/config.yaml": "name: Default\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "" +
			"body:\n" +
			"  - block: ghost\n",
		"pages/index.yaml":  "name: Home\npage_type: Default\nsections: []\n",
		"site/fields.yaml":  "[]\n",
		"site/content.yaml": "{}\n",
	}

	result, err := processImport(app, site, zipFiles(t, files), false)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	found := false
	for _, w := range result.Warnings {
		if w.Kind == "missing_symbol" && strings.HasPrefix(w.Path, "body[") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a missing_symbol warning for body block, got %#v", result.Warnings)
	}
}

// baseSiteFiles returns a minimal but complete site zip map: a hero block, a
// default page type, a home page, and a parent page "vs" with a child
// "vs/wordpress". Used by the raw_source skip tests below.
func baseSiteFiles() map[string]string {
	return map[string]string{
		"blocks/hero/config.yaml":      "name: hero\n",
		"blocks/hero/component.svelte": "<section>{heading}</section>\n",
		"blocks/hero/fields.yaml": "" +
			"- name: heading\n" +
			"  label: Heading\n" +
			"  type: text\n",
		"blocks/hero/content.yaml":       "heading: Default heading\n",
		"page-types/default/config.yaml": "name: Default\nallowed_blocks:\n  - hero\n",
		"page-types/default/fields.yaml": "[]\n",
		"page-types/default/layout.yaml": "{}\n",
		"pages/index.yaml": "" +
			"name: Home\n" +
			"page_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      heading: Hello world\n",
		"pages/vs/index.yaml": "" +
			"name: Comparisons\n" +
			"page_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      heading: Compare\n",
		"pages/vs/wordpress.yaml": "" +
			"name: Vs WordPress\n" +
			"page_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      heading: Primo vs WordPress\n",
		"site/fields.yaml":  "[]\n",
		"site/content.yaml": "{}\n",
	}
}

// TestNoOpRepushSkipsUnchangedPages guards the raw_source page skip: after a
// first import stores each page's raw bytes, a byte-identical second import must
// report zero pages as Added or Modified (the skip fires) instead of
// delete-and-recreating them. This is the mechanism that makes a whole-site
// re-push cheap; if it regresses, pushes silently get slow again.
func TestNoOpRepushSkipsUnchangedPages(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	files := baseSiteFiles()

	if _, err := processImport(app, site, zipFiles(t, files), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	// Second, byte-identical import: every page should be skipped.
	result, err := processImport(app, site, zipFiles(t, files), false)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}

	if len(result.Diff.Pages.Added) != 0 {
		t.Fatalf("no-op re-push should add no pages, got Added=%v", result.Diff.Pages.Added)
	}
	if len(result.Diff.Pages.Modified) != 0 {
		t.Fatalf("no-op re-push should modify no pages (raw_source skip), got Modified=%v", result.Diff.Pages.Modified)
	}
}

// TestSkipPreservesConcurrentServerEdit is the conflict-safety guarantee: if a
// page's content entry is edited on the server, an unchanged whole-site re-push
// must NOT clobber it. The skip fires for the untouched page, so the server
// edit survives. This is the scariest behavior to silently regress.
func TestSkipPreservesConcurrentServerEdit(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	files := baseSiteFiles()
	if _, err := processImport(app, site, zipFiles(t, files), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	// Find the Home page's hero "heading" entry and edit it server-side.
	// Entry values are stored JSON-encoded, so imported "Hello world" is held
	// as the JSON string literal "\"Hello world\"".
	home := findPageByName(t, app, site, "Home")
	entry := findEntryWithValue(t, app, home.Id, `"Hello world"`)
	const serverEdit = `"SERVER EDITED HEADING"`
	entry.Set("value", serverEdit)
	if err := app.Save(entry); err != nil {
		t.Fatalf("server-side edit: %v", err)
	}

	// Re-push the unchanged local site.
	if _, err := processImport(app, site, zipFiles(t, files), false); err != nil {
		t.Fatalf("second import: %v", err)
	}

	// The server edit must survive (page was skipped, not recreated).
	reloaded, err := app.FindRecordById("page_section_entries", entry.Id)
	if err != nil {
		t.Fatalf("reload entry: %v", err)
	}
	if got := reloaded.GetString("value"); got != serverEdit {
		t.Fatalf("concurrent server edit was clobbered: want %q, got %q", serverEdit, got)
	}
}

// TestChangedChildKeepsSkippedParent guards the subtle case the SPEC flagged:
// when a parent page is unchanged (skipped) but a child changed, the child must
// still resolve its parent to the existing parent record — not get orphaned.
func TestChangedChildKeepsSkippedParent(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	files := baseSiteFiles()
	if _, err := processImport(app, site, zipFiles(t, files), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	parent := findPageByName(t, app, site, "Comparisons") // pages/vs/index.yaml

	// Change only the child's content (vs/wordpress); keep its name so it stays
	// matched to the existing record (a name change would look like a new page).
	// Leave the parent (vs/index) byte-identical so it gets skipped.
	files["pages/vs/wordpress.yaml"] = "" +
		"name: Vs WordPress\n" +
		"page_type: Default\n" +
		"sections:\n" +
		"  - block: hero\n" +
		"    content:\n" +
		"      heading: Primo vs WordPress edited\n"

	result, err := processImport(app, site, zipFiles(t, files), false)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}

	// Parent unchanged → skipped, so not in the diff at all.
	if contains(result.Diff.Pages.Modified, "vs") || contains(result.Diff.Pages.Added, "vs") {
		t.Fatalf("unchanged parent should have been skipped, but appears in the diff (Modified=%v Added=%v)", result.Diff.Pages.Modified, result.Diff.Pages.Added)
	}
	// Child changed → Modified (matched by name, content differs).
	if !contains(result.Diff.Pages.Modified, "vs/wordpress") {
		t.Fatalf("changed child should be Modified, got Modified=%v Added=%v", result.Diff.Pages.Modified, result.Diff.Pages.Added)
	}

	// The child must still point at the existing parent record (parent was
	// skipped, so the skip path had to return its id for children to resolve).
	child := findPageByName(t, app, site, "Vs WordPress")
	if child.GetString("parent") != parent.Id {
		t.Fatalf("child orphaned: parent=%q, expected %q", child.GetString("parent"), parent.Id)
	}
}

// --- small test helpers ---

func findPageByName(t *testing.T, app core.App, site *core.Record, name string) *core.Record {
	t.Helper()
	rec, err := app.FindFirstRecordByFilter("pages", "site = {:site} && name = {:name}", map[string]any{"site": site.Id, "name": name})
	if err != nil {
		t.Fatalf("find page %q: %v", name, err)
	}
	return rec
}

func findEntryWithValue(t *testing.T, app core.App, pageId, value string) *core.Record {
	t.Helper()
	sections, err := app.FindRecordsByFilter("page_sections", "page = {:page}", "", 0, 0, map[string]any{"page": pageId})
	if err != nil {
		t.Fatalf("find sections: %v", err)
	}
	for _, s := range sections {
		entries, err := app.FindRecordsByFilter("page_section_entries", "section = {:section}", "", 0, 0, map[string]any{"section": s.Id})
		if err != nil {
			t.Fatalf("find entries: %v", err)
		}
		for _, e := range entries {
			if e.GetString("value") == value {
				return e
			}
		}
	}
	t.Fatalf("no entry with value %q under page %s", value, pageId)
	return nil
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// TestContentEntriesHaveIntactRelations guards the SaveNoValidate optimization
// on content-entry saves: we skip PocketBase's per-record relation-existence
// validation because the relation targets are created earlier in the same
// import. This test proves that assumption holds — every imported entry's
// section and parent relations point at real records, so skipping validation
// never leaves a dangling reference.
func TestContentEntriesHaveIntactRelations(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	if _, err := processImport(app, site, zipFiles(t, baseSiteFiles()), false); err != nil {
		t.Fatalf("import: %v", err)
	}

	entries, err := app.FindRecordsByFilter("page_section_entries", "field.symbol.site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch entries: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("no content entries imported — test setup is wrong")
	}

	sectionIds := map[string]bool{}
	entryIds := map[string]bool{}
	for _, e := range entries {
		entryIds[e.Id] = true
	}
	sections, err := app.FindRecordsByFilter("page_sections", "page.site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("fetch sections: %v", err)
	}
	for _, s := range sections {
		sectionIds[s.Id] = true
	}

	for _, e := range entries {
		if sec := e.GetString("section"); sec != "" && !sectionIds[sec] {
			t.Fatalf("entry %s has dangling section ref %q", e.Id, sec)
		}
		if parent := e.GetString("parent"); parent != "" && !entryIds[parent] {
			t.Fatalf("entry %s has dangling parent ref %q", e.Id, parent)
		}
	}
}

// TestMovedPageIsNotSkipped guards the parent/slug gate on the no-op skip:
// a page whose file is moved/renamed (so its path-derived slug changes) but
// whose YAML bytes are otherwise identical must NOT be skipped — it has to
// flow through the normal update so its slug/parent are corrected and it shows
// up in Pages.Modified. Without the gate, rawSourceUnchanged() alone would skip
// it and leave the stale slug.
func TestMovedPageIsNotSkipped(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	// A page identified by name (so a path change still matches the existing
	// record via the name fallback), imported first at pages/about.yaml.
	pageBody := "" +
		"name: About\n" +
		"page_type: Default\n" +
		"sections:\n" +
		"  - block: hero\n" +
		"    content:\n" +
		"      heading: About us\n"

	first := baseSiteFiles()
	first["pages/about.yaml"] = pageBody
	if _, err := processImport(app, site, zipFiles(t, first), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	before := findPageByName(t, app, site, "About")
	if before.GetString("slug") != "about" {
		t.Fatalf("setup: expected slug 'about', got %q", before.GetString("slug"))
	}

	// "Move" the page: same bytes, new path pages/company/about.yaml would keep
	// slug 'about' but change parent; to exercise the slug path clearly, rename
	// to pages/company.yaml (slug becomes 'company'), bytes unchanged.
	second := baseSiteFiles()
	delete(second, "pages/about.yaml")
	second["pages/company.yaml"] = pageBody // identical bytes, new path → slug 'company'

	result, err := processImport(app, site, zipFiles(t, second), false)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}

	// The moved page must be reported as Modified, not silently skipped.
	if !contains(result.Diff.Pages.Modified, "company") {
		t.Fatalf("moved page should be Modified, got Modified=%v Added=%v", result.Diff.Pages.Modified, result.Diff.Pages.Added)
	}

	// And its slug must be updated to the new path segment.
	after := findPageByName(t, app, site, "About")
	if after.GetString("slug") != "company" {
		t.Fatalf("moved page slug not updated: got %q, want %q", after.GetString("slug"), "company")
	}
}

// TestImportRejectsOversizedZip guards the decompressed-size budget: a zip whose
// entries inflate past maxImportUncompressedBytes must be rejected, not buffered
// into memory (zip-bomb DoS). A large run of zeros compresses to almost nothing
// but decompresses over the cap.
func TestImportRejectsOversizedZip(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	// One entry larger than the cap; highly compressible so the zip stays small.
	huge := make([]byte, maxImportUncompressedBytes+1)
	files := map[string][]byte{
		"pages/huge.yaml": huge,
	}

	_, err := processImport(app, site, zipFilesBinary(t, files), false)
	if err == nil {
		t.Fatal("expected oversized import to be rejected, got nil error")
	}
	if !strings.Contains(err.Error(), "maximum decompressed size") {
		t.Fatalf("expected decompressed-size error, got: %v", err)
	}
}

// TestDuplicatePageRouteFailsImport guards the hard error for two files mapping
// to the same route: pages/articles.yaml and pages/articles/index.yaml both
// derive route "articles". The import must fail naming both files (previously
// one file was silently dropped, and which one depended on Go map iteration
// order). It also guards atomicity: the failed import must not touch pages
// imported by an earlier good push.
func TestDuplicatePageRouteFailsImport(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	// Good import first, so there's an existing page to check for atomicity.
	good := baseSiteFiles()
	if _, err := processImport(app, site, zipFiles(t, good), false); err != nil {
		t.Fatalf("first import: %v", err)
	}
	before := findPageByName(t, app, site, "Home")

	// Two valid pages, different _ids, but both map to route /articles.
	dup := baseSiteFiles()
	dup["pages/articles.yaml"] = "" +
		"_id: dupflatpage0001\n" +
		"name: Articles Flat\n" +
		"page_type: Default\n"
	dup["pages/articles/index.yaml"] = "" +
		"_id: dupfoldpage0001\n" +
		"name: Articles Folder\n" +
		"page_type: Default\n"

	_, err := processImport(app, site, zipFiles(t, dup), false)
	if err == nil {
		t.Fatal("expected duplicate page route to fail the import, got nil error")
	}
	for _, want := range []string{"articles", "pages/articles.yaml", "pages/articles/index.yaml"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error should mention %q, got: %v", want, err)
		}
	}

	// Atomicity: the previously imported page must be untouched.
	after, ferr := app.FindRecordById("pages", before.Id)
	if ferr != nil {
		t.Fatalf("reload previously imported page: %v", ferr)
	}
	if after.GetString("updated") != before.GetString("updated") || after.GetString("slug") != before.GetString("slug") {
		t.Fatalf("failed import modified existing page: before updated=%s slug=%q, after updated=%s slug=%q",
			before.GetString("updated"), before.GetString("slug"), after.GetString("updated"), after.GetString("slug"))
	}
}

// TestReimportPageWithIDAfterIDlessImport reproduces the real primo.build case:
// a page first imported WITHOUT an _id gets a random record id; a later import
// of the same page (same slug) WITH an _id should adopt the exported _id so
// cross-file page: links resolve. If the importer keeps matching by slug and
// preserves the old random id, every link referencing the exported _id dangles.
func TestReimportPageWithIDAfterIDlessImport(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	// First import: pricing page with NO _id -> random record id.
	first := baseSiteFiles()
	first["pages/pricing.yaml"] = "" +
		"name: Pricing\n" +
		"page_type: Default\n" +
		"sections:\n  - block: hero\n    content:\n      heading: Pricing\n"
	if _, err := processImport(app, site, zipFiles(t, first), false); err != nil {
		t.Fatalf("first import: %v", err)
	}
	randomID := findPageByName(t, app, site, "Pricing").Id
	t.Logf("first import gave pricing random id=%q", randomID)

	// Second import: same page, now WITH an explicit _id.
	const wantID = "pricingpage0001"
	second := baseSiteFiles()
	second["pages/pricing.yaml"] = "" +
		"_id: " + wantID + "\n" +
		"name: Pricing\n" +
		"page_type: Default\n" +
		"sections:\n  - block: hero\n    content:\n      heading: Pricing\n"
	if _, err := processImport(app, site, zipFiles(t, second), false); err != nil {
		t.Fatalf("second import: %v", err)
	}

	got := findPageByName(t, app, site, "Pricing").Id
	if got != wantID {
		t.Fatalf("re-import did not adopt exported _id: want %q, got %q (old random id=%q) -- links referencing %q would dangle",
			wantID, got, randomID, wantID)
	}
}

// TestSameLeafSlugDifferentFolders probes whether /team/about and /careers/about
// (same leaf slug "about", different parents, different _ids) collide during
// import — i.e. does the unscoped slug/name lookup match the wrong page?
func TestSameLeafSlugDifferentFolders(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	f := baseSiteFiles()
	// parent pages so children aren't orphaned
	f["pages/team/index.yaml"] = "_id: teamindexpage01\nname: Team\npage_type: Default\nsections: []\n"
	f["pages/careers/index.yaml"] = "_id: careerindexpg01\nname: Careers\npage_type: Default\nsections: []\n"
	f["pages/team/about.yaml"] = "_id: teamaboutpage01\nname: Team About\npage_type: Default\nsections: []\n"
	f["pages/careers/about.yaml"] = "_id: careraboutpg001\nname: Careers About\npage_type: Default\nsections: []\n"

	if _, err := processImport(app, site, zipFiles(t, f), false); err != nil {
		t.Fatalf("import: %v", err)
	}

	// Expect TWO distinct about pages with their exported ids preserved.
	teamAbout, err1 := app.FindRecordById("pages", "teamaboutpage01")
	careerAbout, err2 := app.FindRecordById("pages", "careraboutpg001")
	all, _ := app.FindRecordsByFilter("pages", "site = {:site} && slug = 'about'", "", 0, 0, map[string]any{"site": site.Id})
	t.Logf("pages with slug 'about': %d", len(all))
	for _, p := range all {
		t.Logf("  id=%s name=%q parent=%s", p.Id, p.GetString("name"), p.GetString("parent"))
	}
	if err1 != nil {
		t.Errorf("team/about lost its _id teamaboutpage01: %v", err1)
	}
	if err2 != nil {
		t.Errorf("careers/about lost its _id careraboutpg001: %v", err2)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 distinct 'about' pages, got %d (collision merged them)", len(all))
	}
	_ = teamAbout
	_ = careerAbout
}

// TestNameFallbackCrossesFolders isolates the real trigger: when a page's _id
// does NOT match any existing record (so id-lookup misses) and two pages share
// the same NAME, the unscoped name fallback can bind the import to the wrong
// existing page. Simulated by pre-seeding a page whose id differs from the file.
func TestNameFallbackCrossesFolders(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	// First import: a "Docs" page under /product with a known id.
	f1 := baseSiteFiles()
	f1["pages/product/index.yaml"] = "_id: productindex001\nname: Product\npage_type: Default\nsections: []\n"
	f1["pages/product/docs.yaml"] = "_id: productdocs0001\nname: Docs\npage_type: Default\nsections: []\n"
	if _, err := processImport(app, site, zipFiles(t, f1), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	// Second import ADDS a different "Docs" page under /support, with a NEW _id.
	// Same name "Docs", different folder, id-lookup will miss -> name fallback.
	f2 := baseSiteFiles()
	f2["pages/product/index.yaml"] = "_id: productindex001\nname: Product\npage_type: Default\nsections: []\n"
	f2["pages/product/docs.yaml"] = "_id: productdocs0001\nname: Docs\npage_type: Default\nsections: []\n"
	f2["pages/support/index.yaml"] = "_id: supportindex001\nname: Support\npage_type: Default\nsections: []\n"
	f2["pages/support/docs.yaml"] = "_id: supportdocs0001\nname: Docs\npage_type: Default\nsections: []\n"
	if _, err := processImport(app, site, zipFiles(t, f2), false); err != nil {
		t.Fatalf("second import: %v", err)
	}

	all, _ := app.FindRecordsByFilter("pages", "site = {:site} && name = 'Docs'", "", 0, 0, map[string]any{"site": site.Id})
	t.Logf("pages named 'Docs': %d", len(all))
	for _, p := range all {
		t.Logf("  id=%s parent=%s slug=%s", p.Id, p.GetString("parent"), p.GetString("slug"))
	}
	_, e1 := app.FindRecordById("pages", "productdocs0001")
	_, e2 := app.FindRecordById("pages", "supportdocs0001")
	if e1 != nil {
		t.Errorf("product/docs lost its _id: %v", e1)
	}
	if e2 != nil {
		t.Errorf("support/docs never got its _id supportdocs0001 (name fallback bound it to product/docs): %v", e2)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 distinct 'Docs' pages, got %d", len(all))
	}
}

// TestMovePageKeepsIdentity guards that a legitimate move (same _id, new folder)
// is NOT treated as a cross-folder false match by the new parent-scope guard.
// The page should keep its _id and simply re-parent, not get deleted/recreated.
func TestMovePageKeepsIdentity(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	// Import /about with a fixed id.
	f1 := baseSiteFiles()
	f1["pages/about.yaml"] = "_id: aboutpage000001\nname: About\npage_type: Default\nsections: []\n"
	if _, err := processImport(app, site, zipFiles(t, f1), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	// Move it to /company/about (same _id), add the parent folder.
	f2 := baseSiteFiles()
	f2["pages/company/index.yaml"] = "_id: companyindex001\nname: Company\npage_type: Default\nsections: []\n"
	f2["pages/company/about.yaml"] = "_id: aboutpage000001\nname: About\npage_type: Default\nsections: []\n"
	if _, err := processImport(app, site, zipFiles(t, f2), false); err != nil {
		t.Fatalf("second import: %v", err)
	}

	moved, err := app.FindRecordById("pages", "aboutpage000001")
	if err != nil {
		t.Fatalf("moved page lost its _id: %v", err)
	}
	if moved.GetString("parent") != "companyindex001" {
		t.Fatalf("move did not re-parent: parent=%q want companyindex001", moved.GetString("parent"))
	}
	// Only one About page should exist (moved, not duplicated).
	all, _ := app.FindRecordsByFilter("pages", "site = {:site} && name = 'About'", "", 0, 0, map[string]any{"site": site.Id})
	if len(all) != 1 {
		t.Fatalf("expected 1 About page after move, got %d", len(all))
	}
}

// TestFreshImportPreservesIdWithHomepageParent mirrors the real site: a root
// page gets the homepage as its parent (see importPages), and page_type is
// lowercase "default". Reproduces why the marketing-site pricing page didn't
// keep its _id on a fresh import.
func TestFreshImportPreservesIdWithHomepageParent(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	f := baseSiteFiles()
	// Home has an explicit _id, like a real exported site.
	f["pages/index.yaml"] = "_id: homepage0000001\nname: Home\npage_type: Default\nsections: []\n"
	f["pages/pricing.yaml"] = "_id: 87zp1xcvpevbkd6\nname: Pricing\npage_type: Default\nsections: []\n"

	if _, err := processImport(app, site, zipFiles(t, f), false); err != nil {
		t.Fatalf("import: %v", err)
	}

	got := findPageByName(t, app, site, "Pricing").Id
	if got != "87zp1xcvpevbkd6" {
		t.Fatalf("fresh import did not preserve pricing _id: got %q want 87zp1xcvpevbkd6", got)
	}
	if _, err := app.FindRecordById("pages", "homepage0000001"); err != nil {
		t.Fatalf("homepage lost its _id: %v", err)
	}
}

// TestSectionLinkResolvesAfterPageRekey addresses CodeRabbit's concern that a
// re-key could leave a block link pointing at a deleted page id. A landing
// page's section links to a target page by the target's exported _id. The
// target is first imported idless (random id), then re-imported WITH its _id
// (triggering the re-key). After import, the section link's page ref must point
// at a live page — specifically the target's exported _id.
func TestSectionLinkResolvesAfterPageRekey(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	const targetID = "targetpage00001"

	// A block whose single field is a link, so a section can store a page ref.
	linkBlock := map[string]string{
		"blocks/linkcard/config.yaml":      "name: linkcard\n",
		"blocks/linkcard/component.svelte": "<a href={cta.url}>{cta.label}</a>\n",
		"blocks/linkcard/fields.yaml":      "- name: cta\n  label: CTA\n  type: link\n",
		"blocks/linkcard/content.yaml":     "{}\n",
	}

	base := func(withTargetID bool) map[string]string {
		f := baseSiteFiles()
		for k, v := range linkBlock {
			f[k] = v
		}
		f["page-types/default/config.yaml"] = "name: Default\nallowed_blocks:\n  - hero\n  - linkcard\n"
		idLine := ""
		if withTargetID {
			idLine = "_id: " + targetID + "\n"
		}
		f["pages/target.yaml"] = idLine + "name: Target\npage_type: Default\nsections: []\n"
		// Landing page's section links to the target by its exported _id.
		f["pages/landing.yaml"] = "" +
			"_id: landingpage0001\nname: Landing\npage_type: Default\n" +
			"sections:\n" +
			"  - block: linkcard\n" +
			"    content:\n" +
			"      cta:\n" +
			"        label: See pricing\n" +
			"        page: " + targetID + "\n"
		return f
	}

	// First import: target has NO _id -> gets a random id; landing's link
	// already references the future exported _id (targetID).
	if _, err := processImport(app, site, zipFiles(t, base(false)), false); err != nil {
		t.Fatalf("first import: %v", err)
	}

	// Second import: target now carries its _id -> re-key to targetID.
	if _, err := processImport(app, site, zipFiles(t, base(true)), false); err != nil {
		t.Fatalf("second import: %v", err)
	}

	// The target must now exist under its exported _id.
	if _, err := app.FindRecordById("pages", targetID); err != nil {
		t.Fatalf("target page not present under exported _id %q: %v", targetID, err)
	}

	// The landing section's cta.page ref must point at a LIVE page (targetID).
	landing := findPageByName(t, app, site, "Landing")
	sections, _ := app.FindRecordsByFilter("page_sections", "page = {:page}", "", 0, 0, map[string]any{"page": landing.Id})
	var refFound, refResolves bool
	for _, s := range sections {
		entries, _ := app.FindRecordsByFilter("page_section_entries", "section = {:section}", "", 0, 0, map[string]any{"section": s.Id})
		for _, e := range entries {
			val := e.GetString("value")
			if strings.Contains(val, "\"page\"") && strings.Contains(val, targetID) {
				refFound = true
				if _, err := app.FindRecordById("pages", targetID); err == nil {
					refResolves = true
				}
			}
		}
	}
	if !refFound {
		t.Fatalf("landing section link ref to %q not found in stored entries", targetID)
	}
	if !refResolves {
		t.Fatalf("landing section link points at %q but no such page exists (dangling after re-key)", targetID)
	}
}

// TestIdlessMoveToNewParentKeepsOnePage guards that Part 1's parent-scope guard
// in importPage does not duplicate an idless page that moves under a new parent.
// Without an _id the page is matched by name; a naive "different parent -> drop"
// would create a second page. It must remain a single (moved) page.
func TestIdlessMoveToNewParentKeepsOnePage(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	body := "name: About\npage_type: Default\nsections: []\n"

	first := baseSiteFiles()
	first["pages/about.yaml"] = body
	if _, err := processImport(app, site, zipFiles(t, first), false); err != nil {
		t.Fatalf("first import: %v", err)
	}
	before := findPageByName(t, app, site, "About")

	// Move under a new parent folder /company (no _id; matched by name).
	second := baseSiteFiles()
	delete(second, "pages/about.yaml")
	second["pages/company/index.yaml"] = "name: Company\npage_type: Default\nsections: []\n"
	second["pages/company/about.yaml"] = body
	if _, err := processImport(app, site, zipFiles(t, second), false); err != nil {
		t.Fatalf("second import: %v", err)
	}

	all, _ := app.FindRecordsByFilter("pages", "site = {:site} && name = 'About'", "", 0, 0, map[string]any{"site": site.Id})
	if len(all) != 1 {
		t.Fatalf("idless move should keep ONE About page, got %d", len(all))
	}
	// The remaining record must be the SAME one, re-parented — not a fresh
	// record that merely happens to net one page.
	moved := all[0]
	if moved.Id != before.Id {
		t.Fatalf("moved page identity changed: before=%s after=%s (delete+recreate, not a move)", before.Id, moved.Id)
	}
	company := findPageByName(t, app, site, "Company")
	if moved.GetString("parent") != company.Id {
		t.Fatalf("moved page not re-parented: parent=%q want %q (Company)", moved.GetString("parent"), company.Id)
	}
}

// TestSiteContentUrlLinkResolvesAfterRekey covers CodeRabbit's exact concern:
// a site-content link authored as `url: /pricing` is converted to a page ref
// during import. If that conversion ran against pre-rekey page ids, the stored
// ref would dangle after the pricing page is re-keyed to its exported _id. The
// stored site_entries value must carry the FINAL exported id and point at a
// live page.
func TestSiteContentUrlLinkResolvesAfterRekey(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	const pricingID = "pricingpage0001"

	build := func(withPricingID bool) map[string]string {
		f := baseSiteFiles()
		f["site/fields.yaml"] = "- name: home_cta\n  label: Home CTA\n  type: link\n"
		// Authored as a URL link; the importer converts it to a page ref.
		f["site/content.yaml"] = "home_cta:\n  label: See pricing\n  url: /pricing\n"
		idLine := ""
		if withPricingID {
			idLine = "_id: " + pricingID + "\n"
		}
		f["pages/pricing.yaml"] = idLine + "name: Pricing\npage_type: Default\nsections: []\n"
		return f
	}

	// First import: pricing has no _id -> random id; url:/pricing converts to it.
	if _, err := processImport(app, site, zipFiles(t, build(false)), false); err != nil {
		t.Fatalf("first import: %v", err)
	}
	// Second import: pricing now carries its _id -> re-key.
	if _, err := processImport(app, site, zipFiles(t, build(true)), false); err != nil {
		t.Fatalf("second import: %v", err)
	}

	// The pricing page exists under its exported _id.
	if _, err := app.FindRecordById("pages", pricingID); err != nil {
		t.Fatalf("pricing not present under exported _id: %v", err)
	}

	// The stored site_entries link value must reference the FINAL id (pricingID),
	// not a stale pre-rekey id, and that id must resolve to a live page.
	entries, err := app.FindRecordsByFilter(
		"site_entries",
		"field.site = {:site}",
		"", 0, 0, map[string]any{"site": site.Id},
	)
	if err != nil {
		t.Fatalf("load site entries: %v", err)
	}
	var found bool
	for _, e := range entries {
		val := e.GetString("value")
		if strings.Contains(val, "\"page\"") {
			found = true
			if !strings.Contains(val, pricingID) {
				t.Fatalf("site link ref does not point at final id %q; value=%s", pricingID, val)
			}
		}
	}
	if !found {
		t.Fatalf("no page ref stored for the site url link (conversion did not run); entries=%d", len(entries))
	}
}

// A site repeater item shaped like {label, url} with a `url`-typed subfield
// is not a link value. Converting the whole content map to page refs used to
// rewrite such items to {label, page} whenever the path matched a page, so the
// url subfield imported as null and every internal nav link was lost.
func TestSiteRepeaterUrlSubfieldKeepsPagePaths(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	f := baseSiteFiles()
	f["site/fields.yaml"] = "- name: nav\n  label: Nav\n  type: repeater\n  subfields:\n" +
		"    - name: label\n      label: Label\n      type: text\n" +
		"    - name: url\n      label: URL\n      type: url\n" +
		"- name: cta\n  label: CTA\n  type: link\n"
	f["site/content.yaml"] = "nav:\n  - label: Home\n    url: /\n  - label: Tours\n    url: /tours\n" +
		"cta:\n  label: Book\n  url: /tours\n"
	f["pages/tours.yaml"] = "name: Tours\npage_type: Default\nsections: []\n"
	if _, err := processImport(app, site, zipFiles(t, f), false); err != nil {
		t.Fatalf("import: %v", err)
	}

	entries, err := app.FindRecordsByFilter("site_entries", "field.site = {:site}", "", 0, 0, map[string]any{"site": site.Id})
	if err != nil {
		t.Fatalf("load site entries: %v", err)
	}
	values := map[string]bool{}
	var ctaIsPageRef bool
	for _, e := range entries {
		v := e.GetString("value")
		values[v] = true
		if strings.Contains(v, "\"page\"") && strings.Contains(v, "Book") {
			ctaIsPageRef = true
		}
	}
	for _, want := range []string{`"/"`, `"/tours"`} {
		if !values[want] {
			t.Errorf("url subfield value %s was not stored; values=%v", want, values)
		}
	}
	// Real link fields still convert to page refs.
	if !ctaIsPageRef {
		t.Errorf("link field url:/tours was not converted to a page ref; values=%v", values)
	}
}

// A repeater whose definitions are nested under `fields:` instead of
// `subfields:` used to import "successfully" as a repeater with no fields,
// with no warning of any kind (the only guard, missing_subfields, fires when
// *content* items exist, so a fresh block was completely silent).
func TestWarnFieldDefinitionIssues(t *testing.T) {
	const file = "blocks/feature/fields.yaml"
	input := []byte(`
- name: items
  label: Feature Items
  type: repeater
  fields:
    - name: title
      type: text
- name: empty_group
  type: group
- name: fine
  type: repeater
  subfields:
    - name: title
      type: text
`)

	parsed, err := parseBareFieldList(input, file)
	if err != nil {
		t.Fatalf("parse fields.yaml: %v", err)
	}

	var warnings []ImportWarning
	warnFieldDefinitionIssues(parsed, file, "Feature", true, &warnings)

	kinds := map[string][]ImportWarning{}
	for _, w := range warnings {
		kinds[w.Kind] = append(kinds[w.Kind], w)
	}

	unknown := kinds["unknown_field_key"]
	if len(unknown) != 1 {
		t.Fatalf("expected 1 unknown_field_key warning, got %d (%+v)", len(unknown), warnings)
	}
	if !strings.Contains(unknown[0].Message, "`fields:`") || !strings.Contains(unknown[0].Message, "`subfields:`") {
		t.Errorf("unknown-key warning should name the key and suggest subfields: %q", unknown[0].Message)
	}
	if unknown[0].Field != "items" {
		t.Errorf("warning should attribute the key to the `items` field, got %q", unknown[0].Field)
	}

	// `items` (repeater, no subfields) and `empty_group` (group, no subfields).
	if missing := kinds["missing_subfields"]; len(missing) != 2 {
		t.Errorf("expected 2 missing_subfields warnings, got %d (%+v)", len(missing), missing)
	}

	// A well-formed file must stay quiet.
	clean, err := parseBareFieldList([]byte(`
- name: title
  type: text
- name: fine
  type: repeater
  subfields:
    - name: title
      type: text
`), file)
	if err != nil {
		t.Fatalf("parse clean fields.yaml: %v", err)
	}
	var quiet []ImportWarning
	warnFieldDefinitionIssues(clean, file, "Feature", true, &quiet)
	if len(quiet) != 0 {
		t.Errorf("well-formed fields.yaml should produce no warnings, got %+v", quiet)
	}
}

func TestWarnFieldDefinitionIssuesAcceptsSystemIDs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		nested bool
		input  string
	}{
		{"block_and_site", true, `
- _id: systemparent001
  name: items
  type: repeater
  subfields:
    - _id: systemchild0001
      name: title
      type: text
      lable: Title
`},
		{"page_type", false, `
- _id: systemfield001
  name: title
  type: text
  lable: Title
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := parseBareFieldList([]byte(tc.input), "fields.yaml")
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			var warnings []ImportWarning
			warnFieldDefinitionIssues(parsed, "fields.yaml", "Example", tc.nested, &warnings)
			// Exported system IDs must be quiet without hiding an actual typo,
			// including in a nested field definition.
			if len(warnings) != 1 || warnings[0].Kind != "unknown_field_key" ||
				!strings.Contains(warnings[0].Message, "`lable:`") {
				t.Fatalf("expected only the typo warning, got %+v", warnings)
			}
		})
	}
}

// Page-type fields don't support nesting yet, so `subfields:` there must be
// reported rather than accepted (the importer reads neither `subfields` nor
// `parent` for page_type_fields).
func TestWarnFieldDefinitionIssuesPageTypesRejectNesting(t *testing.T) {
	parsed, err := parseBareFieldList([]byte(`
- name: items
  type: repeater
  subfields:
    - name: title
      type: text
`), "page-types/landing/fields.yaml")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	var warnings []ImportWarning
	warnFieldDefinitionIssues(parsed, "page-types/landing/fields.yaml", "Landing", false, &warnings)

	var kinds []string
	for _, w := range warnings {
		kinds = append(kinds, w.Kind)
	}
	if len(warnings) != 1 || warnings[0].Kind != "unsupported_subfields" {
		t.Fatalf("expected exactly one unsupported_subfields warning, got %v (%+v)", kinds, warnings)
	}
	if !strings.Contains(warnings[0].Message, "don't support") {
		t.Errorf("warning should say nesting is unsupported: %q", warnings[0].Message)
	}
}

// TestParentRekeyKeepsNestedChildren reproduces the `primo push` failure
// "failed to import page services/ev-charging: page: Failed to find all
// relation records with the provided ids." A parent first imported idless (random
// id) and then re-imported WITH a valid _id gets re-keyed to that _id. The re-key
// used to delete the old parent record, and the pages.parent cascade silently
// deleted every child with it — while the importer still held the preloaded
// child records and "updated" them, so saving their sections failed on a
// dangling page relation. Children (in the export or server-only) must survive
// the re-key under the new parent id with their ids, content, and sections.
func TestParentRekeyKeepsNestedChildren(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	const (
		parentID     = "servicespage001"
		childID      = "evchargingpg001"
		grandchildID = "evchargefaq0001"
	)

	build := func(withParentID, withLegacy bool) map[string]string {
		f := baseSiteFiles()
		idLine := ""
		if withParentID {
			idLine = "_id: " + parentID + "\n"
		}
		f["pages/services/index.yaml"] = idLine + "" +
			"name: Services\npage_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      heading: Our services\n"
		f["pages/services/ev-charging/index.yaml"] = "" +
			"_id: " + childID + "\nname: EV Charging\npage_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      heading: Charge at home\n"
		f["pages/services/ev-charging/faq.yaml"] = "" +
			"_id: " + grandchildID + "\nname: EV FAQ\npage_type: Default\n" +
			"sections:\n" +
			"  - block: hero\n" +
			"    content:\n" +
			"      heading: Charging questions\n"
		if withLegacy {
			f["pages/services/legacy.yaml"] = "name: Legacy\npage_type: Default\nsections: []\n"
		}
		return f
	}

	// First import: parent has NO _id -> random id. Includes a child that the
	// second push omits, standing in for a server-only child.
	if _, err := processImport(app, site, zipFiles(t, build(false, true)), false); err != nil {
		t.Fatalf("first import: %v", err)
	}
	oldParentID := findPageByName(t, app, site, "Services").Id
	if oldParentID == parentID {
		t.Fatalf("precondition: idless parent unexpectedly got id %q", parentID)
	}

	// Second import: parent now carries a different, valid _id -> re-key.
	if _, err := processImport(app, site, zipFiles(t, build(true, false)), false); err != nil {
		t.Fatalf("second import (parent re-key): %v", err)
	}

	if _, err := app.FindRecordById("pages", parentID); err != nil {
		t.Fatalf("parent not present under exported _id %q: %v", parentID, err)
	}
	if _, err := app.FindRecordById("pages", oldParentID); err == nil {
		t.Fatalf("old parent record %q still exists after re-key", oldParentID)
	}
	if n := countPagesNamed(t, app, site, "Services"); n != 1 {
		t.Fatalf("expected exactly one Services page after re-key, got %d", n)
	}

	assertPage := func(id, wantParent, wantHeading string) {
		t.Helper()
		page, err := app.FindRecordById("pages", id)
		if err != nil {
			t.Fatalf("page %q missing after parent re-key: %v", id, err)
		}
		if got := page.GetString("parent"); got != wantParent {
			t.Fatalf("page %q parent = %q, want %q", id, got, wantParent)
		}
		sections, err := existingPageSectionIds(app, id)
		if err != nil {
			t.Fatalf("sections of %q: %v", id, err)
		}
		if len(sections) != 1 {
			t.Fatalf("page %q has %d sections, want 1", id, len(sections))
		}
		findEntryWithValue(t, app, id, `"`+wantHeading+`"`)
	}
	assertPage(parentID, findPageByName(t, app, site, "Home").Id, "Our services")
	assertPage(childID, parentID, "Charge at home")
	assertPage(grandchildID, childID, "Charging questions")

	// Push is upsert-only: a child absent from this push must not be deleted
	// as a side effect of its parent's re-key; it follows the parent instead.
	legacy := findPageByName(t, app, site, "Legacy")
	if got := legacy.GetString("parent"); got != parentID {
		t.Fatalf("server-only child parent = %q, want re-keyed parent %q", got, parentID)
	}

	// Third, byte-identical import: everything is a no-op skip.
	result, err := processImport(app, site, zipFiles(t, build(true, false)), false)
	if err != nil {
		t.Fatalf("third import (unchanged): %v", err)
	}
	if len(result.Diff.Pages.Added) != 0 || len(result.Diff.Pages.Modified) != 0 {
		t.Fatalf("unchanged re-push after re-key should be a no-op, got Added=%v Modified=%v",
			result.Diff.Pages.Added, result.Diff.Pages.Modified)
	}
	assertPage(childID, parentID, "Charge at home")
}

// TestImportPageTreatsDeletedExistingAsNew guards the reload at the top of
// importPage: a preloaded `existing` record that was deleted earlier in the same
// import (e.g. by a cascade) must be recreated, not "updated" into nothing.
func TestImportPageTreatsDeletedExistingAsNew(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	if _, err := processImport(app, site, zipFiles(t, baseSiteFiles()), false); err != nil {
		t.Fatalf("first import: %v", err)
	}
	stale := findPageByName(t, app, site, "Vs WordPress")
	homeId := findPageByName(t, app, site, "Home").Id
	if err := app.Delete(stale); err != nil {
		t.Fatalf("delete: %v", err)
	}

	pageData := ExportedPage{
		Name:     "Vs WordPress",
		PageType: "Default",
		Sections: []map[string]interface{}{{
			"block":   "hero",
			"content": map[string]interface{}{"heading": "Back"},
		}},
	}
	symbol, err := app.FindFirstRecordByFilter("site_symbols", "site = {:site} && folder = 'hero'", map[string]any{"site": site.Id})
	if err != nil {
		t.Fatal(err)
	}
	pageId, sectionIds, err := importPage(app, site, pageData, nil, stale, importReferenceLookup{byName: map[string]string{"hero": symbol.Id}}, importReferenceLookup{byName: map[string]string{"Default": stale.GetString("page_type")}}, homeId, "wordpress", nil)
	if err != nil {
		t.Fatalf("importPage with deleted existing: %v", err)
	}
	if _, err := app.FindRecordById("pages", pageId); err != nil {
		t.Fatalf("page not recreated: %v", err)
	}
	if len(sectionIds) != 1 {
		t.Fatalf("expected 1 section, got %d", len(sectionIds))
	}
}

func countPagesNamed(t *testing.T, app core.App, site *core.Record, name string) int {
	t.Helper()
	recs, err := app.FindRecordsByFilter("pages", "site = {:site} && name = {:name}", "", 0, 0, map[string]any{"site": site.Id, "name": name})
	if err != nil {
		t.Fatalf("find pages named %q: %v", name, err)
	}
	return len(recs)
}

// Blocks and page types are addressed by folder in the file format. Export
// used to rebuild folders from display names, so a block in blocks/hours-cta/
// named "Hours & CTA Strip" came back as blocks/hours-&-cta-strip/ on pull
// (with allowed_blocks and page references rewritten to match). Export must
// reproduce the imported folders, emit allowed_blocks in a stable order, and
// write page-list page types as folder names rather than server ids.
func TestExportPreservesFolderKeysAndStableReferences(t *testing.T) {
	app := newImportTestApp(t)
	defer app.ResetBootstrapState()
	site := createImportTestSite(t, app)

	f := baseSiteFiles()
	f["blocks/zeta-cta/config.yaml"] = "name: Hours & CTA Strip\n"
	f["blocks/zeta-cta/component.svelte"] = "<p>{note}</p>\n"
	f["blocks/zeta-cta/fields.yaml"] = "- name: note\n  label: Note\n  type: text\n"
	f["blocks/zeta-cta/content.yaml"] = "note: Open daily\n"
	f["blocks/post-listing/config.yaml"] = "name: Post Listing\n"
	f["blocks/post-listing/component.svelte"] = "<ul></ul>\n"
	f["blocks/post-listing/fields.yaml"] = "- name: posts\n  label: Posts\n  type: page-list\n  config:\n    page_type: blog-post\n"
	f["blocks/post-listing/content.yaml"] = "{}\n"
	f["page-types/default/config.yaml"] = "name: Default\nallowed_blocks:\n  - zeta-cta\n  - post-listing\n  - hero\n"
	f["page-types/blog-post/config.yaml"] = "name: Blog Posts & News\nallowed_blocks:\n  - hero\n"
	f["page-types/blog-post/fields.yaml"] = "[]\n"
	f["page-types/blog-post/layout.yaml"] = "{}\n"
	f["pages/news.yaml"] = "name: News\npage_type: blog-post\nsections:\n  - block: zeta-cta\n    content:\n      note: Closed Sundays\n"
	if _, err := processImport(app, site, zipFiles(t, f), false); err != nil {
		t.Fatalf("import: %v", err)
	}

	exported, err := exportSiteToZip(app, site)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	for _, path := range []string{"blocks/zeta-cta/config.yaml", "page-types/blog-post/config.yaml"} {
		if readZipFile(t, exported, path) == "" {
			t.Errorf("%s missing from export (folder renamed from display name?)", path)
		}
	}
	if pt := readZipFile(t, exported, "page-types/default/config.yaml"); !strings.Contains(pt, "- hero\n    - post-listing\n    - zeta-cta") && !strings.Contains(pt, "- hero\n  - post-listing\n  - zeta-cta") {
		t.Errorf("allowed_blocks not sorted by folder:\n%s", pt)
	}
	if fields := readZipFile(t, exported, "blocks/post-listing/fields.yaml"); !strings.Contains(fields, "page_type: blog-post") {
		t.Errorf("page-list page_type not exported as folder name:\n%s", fields)
	}
	if page := readZipFile(t, exported, "pages/news.yaml"); !strings.Contains(page, "page_type: blog-post") || !strings.Contains(page, "block: zeta-cta") {
		t.Errorf("page references not exported as folders:\n%s", page)
	}

	// Full round trip: the export imports cleanly into another server and
	// exports again with the same folders. (Record ids are global, so this
	// has to be a separate database, as a pull/push to another server is.)
	other := newImportTestApp(t)
	defer other.ResetBootstrapState()
	second := createImportTestSite(t, other)
	if _, err := processImport(other, second, exported, false); err != nil {
		t.Fatalf("re-import: %v", err)
	}
	again, err := exportSiteToZip(other, second)
	if err != nil {
		t.Fatalf("second export: %v", err)
	}
	for _, path := range []string{"blocks/zeta-cta/config.yaml", "page-types/blog-post/config.yaml", "pages/news.yaml"} {
		if readZipFile(t, again, path) == "" {
			t.Errorf("%s missing after round trip", path)
		}
	}
}
