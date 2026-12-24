package internal

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
)

func TestSiteLimitAcrossCreationPaths(t *testing.T) {
	t.Setenv("PRIMO_SITE_CAP", "2")
	app := newPushTestApp(t)
	defer app.ResetBootstrapState()
	// The stored cap takes precedence over later environment changes.
	t.Setenv("PRIMO_SITE_CAP", "10")
	if err := RegisterSiteLimit(app); err != nil {
		t.Fatal(err)
	}
	if err := RegisterCloneSiteEndpoint(app); err != nil {
		t.Fatal(err)
	}
	handler, token := pushTestHTTP(t, app)
	site, _, archive := pushFixture(t, app)
	group := site.GetString("group")
	clone := func(name string) *http.Request {
		return publicationRequest("POST", "/api/primo/clone-site", token,
			fmt.Sprintf(`{"source_site_id":%q,"group_id":%q,"name":%q}`, site.Id, group, name))
	}
	pushHTTP(t, handler, clone("Last slot"), 200)
	for _, tc := range []struct {
		name string
		req  *http.Request
	}{
		{"collection", publicationRequest("POST", "/api/collections/sites/records", token,
			fmt.Sprintf(`{"name":"Extra","host":"extra.example.test","group":%q}`, group))},
		{"clone", clone("Over limit")},
		{"new site import", pushRequest(t, "/api/primo/import/anotherexample1", token, "", false, zipFiles(t, map[string]string{"site.yaml": "name: Extra import\n"}))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := pushHTTP(t, handler, tc.req, 400)
			if !strings.Contains(res.Body.String(), "Site limit reached") {
				t.Fatal(res.Body.String())
			}
		})
	}
	t.Run("snapshot", func(t *testing.T) {
		snapshot := &Snapshot{Records: SnapshotRecords{Sites: []map[string]any{{"id": site.Id}}}}
		err := app.RunInTransaction(func(tx core.App) error {
			_, err := importSnapshotRecords(tx, snapshot, "From snapshot", "snapshot.example.test", group)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "Site limit reached") {
			t.Fatalf("snapshot creation at limit: %v", err)
		}
	})
	revision := mustPushState(t, app, site.Id).Revision
	pushHTTP(t, handler, pushRequest(t, "/api/primo/import/"+site.Id, token, revision, false, archive), 200)
	if count, err := app.CountRecords("sites"); err != nil || count != 2 {
		t.Fatalf("site count = %d, want 2: %v", count, err)
	}
}

func TestSiteLimitConcurrentCreates(t *testing.T) {
	t.Setenv("PRIMO_SITE_CAP", "1")
	app := newPushTestApp(t)
	defer app.ResetBootstrapState()
	if err := RegisterSiteLimit(app); err != nil {
		t.Fatal(err)
	}
	handler, token := pushTestHTTP(t, app)
	group, err := ensureDefaultGroup(app)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan *httptest.ResponseRecorder, 2)
	for i := range 2 {
		go func() {
			req := publicationRequest("POST", "/api/collections/sites/records", token,
				fmt.Sprintf(`{"name":"Site %d","host":"site%d.example.test","group":%q}`, i, i, group))
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			results <- res
		}()
	}
	a, b := <-results, <-results
	if a.Code == 400 {
		a, b = b, a
	}
	if a.Code != 200 || b.Code != 400 || !strings.Contains(b.Body.String(), "Site limit reached") {
		t.Fatalf("expected only one successful creation: %d %s, %d %s", a.Code, a.Body, b.Code, b.Body)
	}
}

func TestSiteLimitBatchRollbackAndUnlimited(t *testing.T) {
	t.Setenv("PRIMO_SITE_CAP", "")
	app := newPushTestApp(t)
	defer app.ResetBootstrapState()
	if err := RegisterSiteLimit(app); err != nil {
		t.Fatal(err)
	}
	app.Settings().Batch.Enabled = true
	if err := app.Save(app.Settings()); err != nil {
		t.Fatal(err)
	}
	handler, token := pushTestHTTP(t, app)
	group, err := ensureDefaultGroup(app)
	if err != nil {
		t.Fatal(err)
	}
	batch := func() *http.Request {
		return publicationRequest("POST", "/api/batch", token, fmt.Sprintf(`{"requests":[
			{"method":"POST","url":"/api/collections/sites/records","body":{"name":"First","host":"first.example.test","group":%q}},
			{"method":"POST","url":"/api/collections/sites/records","body":{"name":"Second","host":"second.example.test","group":%q}}
		]}`, group, group))
	}
	// A stored zero still defers to the environment limit.
	permissionRecord(t, app, "config_values", map[string]any{"key": "site_cap", "value": "0"})
	t.Setenv("PRIMO_SITE_CAP", "1")
	// The second write must count the first and roll the batch back at the limit.
	res := pushHTTP(t, handler, batch(), 400)
	if !strings.Contains(res.Body.String(), "Site limit reached") {
		t.Fatal(res.Body.String())
	}
	if count, err := app.CountRecords("sites"); err != nil || count != 0 {
		t.Fatalf("batch left %d sites: %v", count, err)
	}
	t.Setenv("PRIMO_SITE_CAP", "0")
	pushHTTP(t, handler, batch(), 200)
	if count, err := app.CountRecords("sites"); err != nil || count != 2 {
		t.Fatalf("unlimited batch created %d sites: %v", count, err)
	}
}
