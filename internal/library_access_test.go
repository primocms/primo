package internal

import (
	"net/http/httptest"
	"testing"

	"github.com/pocketbase/pocketbase/core"
)

func TestLibraryExportPermissions(t *testing.T) {
	app := newPushTestApp(t)
	defer app.ResetBootstrapState()
	handler, developer := pushTestHTTP(t, app)
	site := createImportTestSite(t, app)
	member := permissionRecord(t, app, "users", map[string]any{"email": "member@example.test"})
	permissionRecord(t, app, "site_role_assignments", map[string]any{"site": site.Id, "user": member.Id, "role": "developer"})
	editor := permissionRecord(t, app, "users", map[string]any{"email": "editor@example.test", "serverRole": "editor"})
	admins, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	admin := core.NewRecord(admins)
	admin.SetEmail("admin@example.test")
	admin.SetRandomPassword()
	if err := app.Save(admin); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, token string
		dev, local  bool
		status      int
	}{
		{"anonymous", "", false, false, 401},
		{"production loopback", "", false, true, 401},
		{"remote in dev mode", "", true, false, 401},
		{"local development", "", true, true, 200},
		{"site developer", permissionToken(t, member), false, false, 403},
		{"server editor", permissionToken(t, editor), false, false, 403},
		{"local authenticated editor", permissionToken(t, editor), true, true, 403},
		{"server developer", developer, false, false, 200},
		{"superuser", permissionToken(t, admin), false, false, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := DevMode
			DevMode = tc.dev
			defer func() { DevMode = previous }()
			req := httptest.NewRequest("GET", "/api/primo/export-library", nil)
			if tc.local {
				req.RemoteAddr = "127.0.0.1:1234"
			}
			if tc.token != "" {
				req.Header.Set("Authorization", tc.token)
			}
			res := pushHTTP(t, handler, req, tc.status)
			if (res.Header().Get("Content-Type") == "application/zip") != (tc.status == 200) {
				t.Fatalf("unexpected export content type: %v", res.Header())
			}
		})
	}
}
