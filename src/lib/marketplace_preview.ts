import type { Site } from '$lib/common/models/Site'
import { marketplace_url } from '$lib/pocketbase/instances'

// Read only the public, stored homepage snapshot. Never fetch arbitrary live
// site URLs or change their frame-ancestors policy to make thumbnails work.
export function marketplace_preview_url(site: Pick<Site, 'id' | 'preview'>) {
	return typeof site.preview === 'string' && site.preview
		? `${marketplace_url}/api/files/sites/${encodeURIComponent(site.id)}/${encodeURIComponent(site.preview)}`
		: undefined
}

// This document must only be displayed in an iframe with an empty sandbox
// attribute (no scripts, same-origin access, forms, popups, or top navigation).
// CSP also blocks active resources; the snapshot only needs styles and images.
export function marketplace_preview_document(html: string, site_url: string) {
	const policy = document.createElement('meta')
	policy.httpEquiv = 'Content-Security-Policy'
	policy.content = "default-src 'none'; script-src 'none'; style-src https: http: 'unsafe-inline'; img-src https: http: data:; font-src https: http: data:; form-action 'none'; base-uri https: http:"
	const referrer = document.createElement('meta')
	referrer.name = 'referrer'
	referrer.content = 'no-referrer'
	const base = document.createElement('base')
	base.href = site_url
	const site = new URL(site_url)
	const site_id = site.searchParams.get('_site')
	// Install our policy and first base before the sandbox parses the snapshot.
	// Its automatic-features restriction also blocks meta refresh navigation.
	return `<!DOCTYPE html><html><head>${policy.outerHTML}${referrer.outerHTML}${base.outerHTML}</head>${site_id ? routePreviewUploads(html, site, site_id) : html}</html>`
}

function routePreviewUploads(html: string, site: URL, site_id: string) {
	const uploadURL = (value: string) => {
		const asset = new URL(value, site)
		if (asset.origin !== site.origin || !asset.pathname.startsWith('/_uploads/')) return value
		asset.searchParams.set('_site', site_id)
		return asset.pathname + asset.search + asset.hash
	}
	const routeCSS = (css: string) => css.replace(/(url\(\s*['"]?)(\/_uploads\/[^\s'")]+)(['"]?\s*\))/gi,
		(_, start, url, end) => start + uploadURL(url) + end)

	// Template contents have no browsing context. They cannot fetch assets or
	// execute scripts while we update these URLs before sandboxed rendering.
	const template = document.createElement('template')
	template.innerHTML = html
	for (const attribute of ['src', 'href', 'poster']) {
		for (const element of template.content.querySelectorAll(`[${attribute}^="/_uploads/"]`)) {
			element.setAttribute(attribute, uploadURL(element.getAttribute(attribute)!))
		}
	}
	for (const element of template.content.querySelectorAll('[srcset]')) {
		const srcset = element.getAttribute('srcset')!
		element.setAttribute('srcset', srcset.replace(/(^|[\s,])(\/_uploads\/[^\s,]+)/g,
			(_, start, url) => start + uploadURL(url)))
	}
	for (const element of template.content.querySelectorAll('[style]')) {
		element.setAttribute('style', routeCSS(element.getAttribute('style')!))
	}
	for (const element of template.content.querySelectorAll('style')) {
		element.textContent = routeCSS(element.textContent ?? '')
	}
	return template.innerHTML
}
