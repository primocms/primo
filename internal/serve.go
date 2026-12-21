package internal

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/filesystem"
)

func ServeSites(pb *pocketbase.PocketBase) error {
	pb.OnServe().BindFunc(func(serveEvent *core.ServeEvent) error {
		fs, err := pb.NewFilesystem()
		if err != nil {
			return err
		}

		serveEvent.Router.GET("/{path...}", func(requestEvent *core.RequestEvent) error {
			// In dev mode, redirect bare localhost to dashboard — but not when
			// the request is a site preview (dashboard iframes hit `/?_site=ID`),
			// otherwise the iframe bounces to the dashboard instead of rendering
			// the site.
			if DevMode && requestEvent.Request.URL.Query().Get("_site") == "" {
				host := requestEvent.Request.Host
				// Strip port
				if idx := strings.LastIndex(host, ":"); idx != -1 {
					host = host[:idx]
				}
				reqPath := requestEvent.Request.PathValue("path")
				// Check for bare localhost (no subdomain)
				if (host == "localhost" || host == "127.0.0.1") && (reqPath == "" || reqPath == "/") {
					return requestEvent.Redirect(302, "/admin/dashboard")
				}
			}
			// Resolve site ID (explicit param) or from referrer URL for host mapping.
			siteId := requestEvent.Request.URL.Query().Get("_site")
			referer := requestEvent.Request.Header.Get("Referer")
			if siteId == "" && referer != "" {
				refererUrl, err := url.Parse(referer)
				if err != nil {
					return err
				}

				if refererUrl.Host == requestEvent.Request.Host {
					siteId = refererUrl.Query().Get("_site")
				}
			}

			reqHost := requestEvent.Request.Host
			var site *core.Record
			if siteId != "" {
				// Request-local error: `err` in the enclosing OnServe scope is
				// shared by every concurrent request, so assigning to it races.
				var lookupErr error
				site, lookupErr = pb.FindRecordById("sites", siteId)
				if lookupErr != nil {
					return lookupErr
				}

				// Override host based on the resolved site ID
				reqHost = site.GetString("host")
			}

			if site == nil {
				var lookupErr error
				site, lookupErr = pb.FindFirstRecordByData("sites", "host", reqHost)
				if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
					return lookupErr
				}
			}
			prefix := "sites/" + reqHost
			trackedPublication := false
			if site != nil {
				publication, err := publicationRecord(pb, site.Id)
				if err != nil {
					return err
				}
				if active := publication.GetString("prefix"); active != "" {
					prefix = active
					trackedPublication = true
				}
			}
			reqPath := requestEvent.Request.PathValue("path")
			// Keep requests inside the selected immutable build directory.
			for _, segment := range strings.Split(reqPath, "/") {
				if segment == ".." || segment == "." {
					return requestEvent.NotFoundError("Invalid site path", nil)
				}
			}
			fileKey := prefix + "/" + reqPath
			fileName := path.Base(fileKey)

			isHome := false
			if reqPath == "" {
				// Rewrite home page
				isHome = true
				fileKey = fileKey + "index.html"
				fileName = "index.html"
			}

			// Static dashboard thumbnails prefer the stored homepage preview.
			// Its generated hydration script is omitted, but custom head/footer
			// code can still contain scripts, so block all script execution on
			// this response (including when falling back to the published home).
			staticPreview := isHome && siteId != "" && requestEvent.Request.URL.Query().Get("_preview") == "1"
			policy := "frame-ancestors 'self'"
			if staticPreview {
				policy += "; script-src 'none'"
			}
			requestEvent.Response.Header().Set("Content-Security-Policy", policy)
			requestEvent.Response.Header().Set("X-Content-Type-Options", "nosniff")
			requestEvent.Response.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			if site != nil && site.GetString("live_url") != "" {
				// The live copy is hosted elsewhere; only that one should be indexed.
				requestEvent.Response.Header().Set("X-Robots-Tag", "noindex, nofollow")
			}
			if staticPreview && serveSitePreview(pb, requestEvent, fs, site) {
				return nil
			}

			exists, err := fs.Exists(fileKey)
			if err != nil {
				return err
			} else if !exists && isHome {
				// No published home. For preview requests (`?_site=ID`) serve the
				// homepage preview stored on the site record instead — redirecting
				// to /admin would render the admin app inside dashboard thumbnails,
				// which reads as a broken site.
				if siteId != "" && serveSitePreview(pb, requestEvent, fs, site) {
					return nil
				}
				// Home not found, redirect to site editor
				return requestEvent.Redirect(302, "/admin")
			} else if !exists && path.Ext(fileKey) == "" {
				// Fallback to index.html
				fileKey = strings.TrimSuffix(fileKey, "/") + "/index.html"
				fileName = "index.html"
			}

			reader, err := fs.GetReader(fileKey)
			if err != nil {
				return err
			}
			defer reader.Close()

			if site != nil {
				// Agents verify that a custom-domain HTTPS request reached this
				// site's published files, rather than a CMS or another site.
				requestEvent.Response.Header().Set("X-Primo-Site", site.Id)
			}

			// Preview requests (`?_site=ID`, incl. subresources resolved via the
			// referrer) must never be served from cache: the preview iframe's
			// cache-busting `v` token changes only once per publish, so without
			// this the browser would keep showing the build it cached under the
			// new URL — making even a full dashboard refresh look stale. Real
			// (host-based) traffic revalidates before reusing published content.
			// This includes stable asset paths: query-string versions alone do
			// not invalidate HTML or unversioned references after a publish.
			if siteId != "" {
				requestEvent.Response.Header().Set("Cache-Control", "no-store")
			} else {
				requestEvent.Response.Header().Set("Cache-Control", "no-cache")
			}

			// Immutable publications retain their original sitemap. Resolve its
			// host at serving time so domain moves don't publish pending drafts
			// or mutate the qualified publication's files. Hash the response for
			// revalidation: the file's mtime does not change when the host does.
			if trackedPublication && reqPath == "sitemap.xml" {
				content, err := io.ReadAll(reader)
				if err != nil {
					return err
				}
				content, err = rewriteSitemapHost(content, site.GetString("host"))
				if err != nil {
					return err
				}
				requestEvent.Response.Header().Set("Content-Type", "application/xml; charset=utf-8")
				requestEvent.Response.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(content)))
				http.ServeContent(requestEvent.Response, requestEvent.Request, fileName, time.Time{}, bytes.NewReader(content))
				return nil
			}

			// In dev mode, inject the dev indicator into HTML files
			if DevMode && strings.HasSuffix(strings.ToLower(fileName), ".html") {
				content, err := io.ReadAll(reader)
				if err != nil {
					return err
				}
				modified := InjectDevIndicator(content)
				requestEvent.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
				requestEvent.Response.Write(modified)
				return nil
			}

			http.ServeContent(
				requestEvent.Response,
				requestEvent.Request,
				fileName,
				reader.ModTime(),
				reader,
			)
			return nil
		}).Unbind(apis.DefaultSecurityHeadersMiddlewareId)

		return serveEvent.Next()
	})

	return nil
}

// serveSitePreview serves the homepage preview file stored on a site record's
// `preview` field (written by the publish worker on every publish). Used as a
// thumbnail document for `?_site=ID&_preview=1`, and as a fallback when a
// live `?_site=ID` request finds no published home yet. The caller sets CSP.
// Returns false when the site has no preview file or it can't be served.
func serveSitePreview(pb *pocketbase.PocketBase, requestEvent *core.RequestEvent, system *filesystem.System, site *core.Record) bool {
	previewName := site.GetString("preview")
	if previewName == "" {
		return false
	}

	collection, err := pb.FindCollectionByNameOrId("sites")
	if err != nil {
		return false
	}

	reader, err := system.GetReader(collection.Id + "/" + site.Id + "/" + previewName)
	if err != nil {
		return false
	}
	defer reader.Close()

	requestEvent.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
	requestEvent.Response.Header().Set("Cache-Control", "no-store")
	http.ServeContent(
		requestEvent.Response,
		requestEvent.Request,
		previewName,
		reader.ModTime(),
		reader,
	)
	return true
}
