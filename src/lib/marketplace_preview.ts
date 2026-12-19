import type { DefaultTreeAdapterTypes } from 'parse5'
import type { Site } from '$lib/common/models/Site'
import { marketplace_url } from '$lib/pocketbase/instances'

// Read only the public, stored homepage snapshot. Never fetch arbitrary live
// site URLs or change their frame-ancestors policy to make thumbnails work.
export function marketplace_preview_url(site: Pick<Site, 'id' | 'preview'>) {
	return typeof site.preview === 'string' && site.preview
		? `${marketplace_url}/api/files/sites/${encodeURIComponent(site.id)}/${encodeURIComponent(site.preview)}`
		: undefined
}

// This document must only be rendered in an iframe with an empty sandbox.
export async function marketplace_preview_document(html: string, site_url: string, signal: AbortSignal) {
	const policy = document.createElement('meta')
	policy.httpEquiv = 'Content-Security-Policy'
	policy.content = "default-src 'none'; script-src 'none'; style-src https: http: 'unsafe-inline'; img-src https: http: data:; font-src https: http: data:; form-action 'none'; base-uri https: http:"
	const referrer = document.createElement('meta')
	referrer.name = 'referrer'
	referrer.content = 'no-referrer'
	const base = document.createElement('base')
	base.href = site_url
	const preamble = policy.outerHTML + referrer.outerHTML + base.outerHTML
	const site = new URL(site_url)
	const site_id = site.searchParams.get('_site')
	if (!site_id) return `<!DOCTYPE html><html><head>${preamble}</head>${html}</html>`

	// A plain syntax tree cannot activate the snapshot's resources. It also
	// keeps html/body attributes such as lang and id used by published styles.
	const { parse, parseFragment, serialize, defaultTreeAdapter: tree, html: syntax } = await import('parse5')
	const snapshot = parse(html)
	const linked_styles: DefaultTreeAdapterTypes.Element[] = []
	const elements = (root: DefaultTreeAdapterTypes.ParentNode) => {
		const result: DefaultTreeAdapterTypes.Element[] = []
		const pending = [root]
		while (pending.length) {
			for (const node of pending.pop()!.childNodes) {
				if (tree.isElementNode(node)) {
					result.push(node)
					pending.push(node)
				}
			}
		}
		return result
	}

	const assetURL = (value: string, from: URL, absolute = false) => {
		let target: URL
		try {
			target = new URL(value, from)
		} catch {
			return value
		}
		if (target.origin === site.origin && target.pathname.startsWith('/_uploads/')) {
			target.searchParams.set('_site', site_id)
			return target.href
		}
		return absolute ? target.href : value
	}

	const [{ default: postcss }, { default: valueParser }] = await Promise.all([import('postcss'), import('postcss-value-parser')])
	const routeCSS = (css: string, from: URL, absolute = false, inline = false) => {
		const routeValue = (value: string, importRule = false) => {
			const parsed = valueParser(value)
			const first = parsed.nodes.find(node => node.type !== 'space' && node.type !== 'comment')
			parsed.walk(node => {
				if (node.type === 'function' && node.value.toLowerCase() === 'url') {
					const url = node.nodes.find(child => child.type === 'word' || child.type === 'string')
					if (url?.value && !url.value.startsWith('#')) {
						const routed = assetURL(url.value, from, absolute)
						if (routed !== url.value) node.nodes = [{ ...url, type: 'string', quote: '"', value: routed }]
					}
					return false
				}
				if (importRule && node.type === 'string' && node === first) {
					node.value = assetURL(node.value, from, absolute)
				}
			})
			return parsed.toString()
		}
		try {
			const cssTree = postcss.parse(inline ? `x{${css}}` : css)
			cssTree.walkDecls(rule => { rule.value = routeValue(rule.value) })
			cssTree.walkAtRules(/^import$/i, rule => { rule.params = routeValue(rule.params, true) })
			const updated = cssTree.toString()
			return inline ? updated.slice(2, -1) : updated
		} catch {
			return css
		}
	}

	let head: DefaultTreeAdapterTypes.Element | undefined
	for (const element of elements(snapshot)) {
		if (element.tagName === 'head') head = element
		if (element.tagName === 'style') {
			for (const child of element.childNodes) {
				if (tree.isTextNode(child)) child.value = routeCSS(child.value, site)
			}
		}
		for (const attribute of element.attrs) {
			if (['src', 'href', 'poster'].includes(attribute.name) && element.tagName !== 'base') {
				attribute.value = assetURL(attribute.value, site)
			} else if (attribute.name === 'srcset') {
				attribute.value = attribute.value.replace(/(^|[\s,])((?:\/|\.\/)?_uploads\/[^\s,]+)/g,
					(_, start, url) => start + assetURL(url, site))
			} else if (attribute.name === 'style') {
				attribute.value = routeCSS(attribute.value, site, false, true)
			}
		}
		if (element.tagName === 'link' && element.attrs.some(attr => attr.name === 'rel' && attr.value.toLowerCase() === 'stylesheet')) {
			linked_styles.push(element)
		}
	}

	await Promise.all(linked_styles.map(async link => {
		const href = link.attrs.find(attr => attr.name === 'href')?.value
		if (!href?.startsWith(site.origin + '/_uploads/') || link.attrs.some(attr => ['integrity', 'disabled', 'title'].includes(attr.name))) return
		const response = await fetch(href, { credentials: 'omit', referrerPolicy: 'no-referrer', redirect: 'error', signal })
		if (!response.ok || !response.headers.get('content-type')?.toLowerCase().startsWith('text/css')) {
			throw new Error('Snapshot stylesheet unavailable')
		}
		const css = routeCSS(await response.text(), new URL(href), true).replace(/<(?=\/style)/gi, '\\3c ')
		const style = tree.createElement('style', syntax.NS.HTML, link.attrs.filter(attr => attr.name === 'media'))
		tree.insertText(style, css)
		tree.insertBefore(link.parentNode!, style, link)
		tree.detachNode(link)
	}))

	// The document parser always supplies a head element.
	if (!head) throw new Error('Snapshot has no document head')
	const first = head.childNodes[0]
	for (const node of parseFragment(preamble).childNodes) {
		if (first) tree.insertBefore(head, node, first)
		else tree.appendChild(head, node)
	}
	// Policy must precede all author elements, including any author <base>.
	return serialize(snapshot)
}
