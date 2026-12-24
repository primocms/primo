package internal

import (
	"database/sql"
	"errors"
	"os"
	"strconv"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
)

// Plan limits for a managed (hosted) instance. Caps are read from the
// config_values collection first (so they can be provisioned/changed per
// instance at runtime), falling back to the PRIMO_SITE_CAP / PRIMO_EDITOR_CAP
// env vars. A cap of 0 (or unset/unparseable) means unlimited — self-hosters
// and anyone who hasn't provisioned a cap are never restricted.
func getCap(app core.App, configKey, envVar string) int {
	limit, _ := readCap(app, configKey, envVar)
	return limit
}

// Preserve the environment fallback for display and editor limits. Site creation
// must distinguish an absent setting from a failed lookup of a stored limit.
func readCap(app core.App, configKey, envVar string) (int, error) {
	record, err := app.FindFirstRecordByData("config_values", "key", configKey)
	if err == nil {
		if n, err := strconv.Atoi(record.GetString("value")); err == nil && n > 0 {
			return n, nil
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}

	if n, parseErr := strconv.Atoi(os.Getenv(envVar)); parseErr == nil && n > 0 {
		return n, err
	}
	return 0, err
}

func checkSiteLimit(app core.App) error {
	limit, err := readCap(app, "site_cap", "PRIMO_SITE_CAP")
	if err != nil || limit == 0 {
		return err
	}
	count, err := app.CountRecords("sites")
	if err != nil {
		return err
	}
	if count >= int64(limit) {
		return apis.NewBadRequestError("Site limit reached for your plan. Upgrade to add more sites.", nil)
	}
	return nil
}

// RegisterSiteLimit covers both collection requests and internal saves from
// clones, imports and bootstrap. Serialize the count and insert on the same
// write transaction, reusing the caller's transaction when one already exists.
func RegisterSiteLimit(pb *pocketbase.PocketBase) error {
	pb.OnRecordCreateExecute("sites").BindFunc(func(e *core.RecordEvent) error {
		return e.App.RunInTransaction(func(tx core.App) error {
			if err := checkSiteLimit(tx); err != nil {
				return err
			}
			previous := e.App
			e.App = tx
			defer func() { e.App = previous }()
			return e.Next()
		})
	})
	return nil
}

// Keep the plan error visible to CLI callers without exposing database errors.
func siteCreateError(e *core.RequestEvent, err error) error {
	var apiErr *router.ApiError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	return e.InternalServerError("Failed to create site", err)
}

// RegisterEditorLimit rejects adding another editor to a site once that site is
// at its plan's per-site editor cap — matching the pricing copy ("N editors per
// site"). Editors are users linked to a site through a site_role_assignments
// record with role "editor"; the invite flow creates exactly that record (see
// invitation.go), so guarding its creation covers both email invites and
// generated links. Only the "editor" role counts — developers/owners are not
// billed editor seats. Cap of 0 means unlimited. Low risk regardless: an
// over-cap assignment is trivially reversible.
func RegisterEditorLimit(pb *pocketbase.PocketBase) error {
	registerOwnerOnly(pb)
	pb.OnRecordCreateRequest("site_role_assignments").BindFunc(func(e *core.RecordRequestEvent) error {
		cap := getCap(pb, "editor_cap", "PRIMO_EDITOR_CAP")
		if cap > 0 && e.Record.GetString("role") == "editor" {
			siteId := e.Record.GetString("site")
			count, err := pb.CountRecords("site_role_assignments",
				dbx.HashExp{"site": siteId, "role": "editor"})
			if err != nil {
				return err
			}
			if count >= int64(cap) {
				return apis.NewBadRequestError(
					"Editor limit reached for this site on your plan. Upgrade to add more editors.", nil)
			}
		}
		return e.Next()
	})

	return nil
}
