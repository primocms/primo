import { test, expect, type Page, type Locator } from '@playwright/test'
import { loginAsDeveloperAtDashboard } from './helpers/editor'

const marketplace = 'https://main.marketplace.primo.page'
const liveSite = 'https://starter-preview.test'
const group = { id: 'previewgroup001', name: 'Featured', index: 0 }
const starter = { id: 'previewsite0001', name: 'Snapshot Starter', group: group.id, host: 'starter-preview.test', preview: 'index.html', head: '', foot: '', description: '', index: 0 }
const noPreview = { ...starter, id: 'previewsite0002', name: 'Missing Preview', preview: '', index: 1 }
const failedPreview = { ...starter, id: 'previewsite0003', name: 'Failed Preview', index: 2 }
const unassigned = { ...starter, id: 'previewsite0004', name: 'Unassigned Preview', host: 'previewsite0004', index: 3 }
const uploadSVG = '<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24"><rect width="24" height="24" fill="red"/></svg>'
const snapshot = `<!DOCTYPE html><html><head>
<base href="https://wrong-base.test/">
<meta http-equiv="refresh" content="0;url=https://unexpected-navigation.test/">
<style>h1 { color: rgb(123, 45, 67); }</style>
<script>window.previewScriptRan = true; parent.previewScriptRan = true;</script>
</head><body><h1>Stored starter preview</h1><img src="/preview-image.svg" alt="Starter artwork" onload="window.previewScriptRan = true">
<iframe src="https://unexpected-frame.test/"></iframe>
</body></html>`

const unassignedSnapshot = `<!doctype html><html lang="fr"><head>
<style>#page { color: rgb(20, 40, 60) }</style><link rel="stylesheet" href="./_uploads/starter.css">
</head><body id="page"><h1>Stored starter preview</h1>
<img src="_uploads/fallback.svg" srcset="./_uploads/artwork.svg?v=1 1x" alt="Starter artwork">
<img src="_uploads/relative.svg" alt="Relative artwork">
<div style="background-image: url(/_uploads/background.svg)">Inline artwork</div>
<div id="linked">Linked artwork</div><div id="nested">Imported artwork</div></body></html>`

async function mockMarketplace(page: Page, { failStylesheet = false, cycleStylesheet = false } = {}) {
	const liveNavigations: string[] = []
	const credentialLeaks: string[] = []
	const activeRequests: string[] = []
	let notePendingStylesheet!: () => void
	const pendingStylesheetRequested = new Promise<void>(resolve => { notePendingStylesheet = resolve })
	await page.route(/https:\/\/unexpected-/, route => {
		activeRequests.push(route.request().url())
		return route.fulfill({ body: 'Unexpected active resource' })
	})
	await page.route(`${marketplace}/api/**`, async route => {
		const request = route.request()
		const url = new URL(request.url())
		if (url.pathname.startsWith('/api/files/')) {
			if (request.headers().authorization || request.headers().cookie) credentialLeaks.push(request.url())
			return route.fulfill({
				status: url.pathname.includes(failedPreview.id) ? 404 : 200,
				contentType: 'text/html', body: url.pathname.includes(unassigned.id)
					? failStylesheet
						? unassignedSnapshot.replace('</head>', '<link rel="stylesheet" href="./_uploads/slow.css"></head>')
						: unassignedSnapshot
					: snapshot,
				headers: { 'Access-Control-Allow-Origin': '*', 'Content-Security-Policy': "frame-ancestors 'self'" }
			})
		}
		const collection = url.pathname.split('/')[3]
		const items = collection === 'site_groups' ? [group] : collection === 'sites' ? [starter, noPreview, failedPreview, unassigned] : []
		await route.fulfill({ json: { page: 1, perPage: 500, totalItems: items.length, totalPages: 1, items } })
	})
	const uploadRequests: { path: string; site: string | null; referrer: string | undefined }[] = []
	await page.route(`${marketplace}/_uploads/**`, async route => {
		const request = route.request()
		const url = new URL(request.url())
		uploadRequests.push({ path: url.pathname + (url.searchParams.has('v') ? '?v=' + url.searchParams.get('v') : ''), site: url.searchParams.get('_site'), referrer: request.headers().referer })
		const status = url.searchParams.get('_site') === unassigned.id ? 200 : 404
		if (url.pathname.endsWith('/slow.css')) {
			notePendingStylesheet()
			return // Leave this request in flight until the preview aborts it.
		}
		if (url.pathname.endsWith('.css')) {
			if (failStylesheet) await pendingStylesheetRequested
			return route.fulfill({
				status: failStylesheet ? 503 : status,
				contentType: 'text/css',
				body: url.pathname.endsWith('/case.css')
					? cycleStylesheet
						? '@import "/_uploads/starter.css";'
						: '#linked { color: rgb(11, 22, 33) } #nested { background-image: url(/_uploads/imported.svg) }'
					: '@IMPORT "/_uploads/case.css"; /*' + 'url('.repeat(16000) + '*/ #linked { background-image: url(/_uploads/linked.svg); filter: url(#shadow); }',
				headers: { 'Access-Control-Allow-Origin': '*' }
			})
		}
		return route.fulfill({ status, contentType: 'image/svg+xml', body: uploadSVG })
	})
	await page.route(`${liveSite}/**`, route => {
		if (route.request().isNavigationRequest()) liveNavigations.push(route.request().url())
		return route.fulfill({ contentType: 'image/svg+xml', body: uploadSVG, headers: { 'Content-Security-Policy': "frame-ancestors 'self'" } })
	})
	return { liveNavigations, credentialLeaks, activeRequests, uploadRequests }
}

async function assertSafePreview(iframe: Locator) {
	await expect(iframe).toHaveAttribute('sandbox', '')
	await expect(iframe).not.toHaveAttribute('src')
	const frame = iframe.contentFrame()
	await expect(frame.getByRole('heading', { name: 'Stored starter preview' })).toHaveCSS('color', 'rgb(123, 45, 67)')
	await expect.poll(() => frame.getByAltText('Starter artwork').evaluate((image: HTMLImageElement) => image.naturalWidth)).toBe(24)
	expect(await frame.locator('body').evaluate(() => {
		let parentBlocked = false
		try { void parent.document.body } catch { parentBlocked = true }
		return { parentBlocked, scriptRan: Boolean((window as any).previewScriptRan), image: document.querySelector('img')?.src }
	})).toEqual({ parentBlocked: true, scriptRan: false, image: `${liveSite}/preview-image.svg` })
}

test('Marketplace cards render isolated snapshots and keep live links and failure fallbacks', async ({ page }) => {
	const probes = await mockMarketplace(page)
	await loginAsDeveloperAtDashboard(page)
	await page.getByRole('button', { name: 'Marketplace', exact: true }).click()
	const card = page.getByRole('link', { name: 'Preview Snapshot Starter (opens in a new tab)' })
	await expect(card).toHaveAttribute('href', liveSite)
	await assertSafePreview(card.locator('iframe'))
	for (const name of [noPreview.name, failedPreview.name]) {
		const unavailable = page.getByRole('link', { name: `Preview ${name} (opens in a new tab)` })
		await expect(unavailable.getByRole('status')).toHaveText('Preview unavailable')
		await expect(unavailable.locator('iframe')).toHaveCount(0)
	}
	expect(probes.liveNavigations).toEqual([])
	expect(probes.credentialLeaks).toEqual([])
	expect(probes.activeRequests).toEqual([])
})

test('Unassigned starters load their uploads without sending a referrer', async ({ page }) => {
	const { uploadRequests } = await mockMarketplace(page)
	await loginAsDeveloperAtDashboard(page)
	await page.getByRole('button', { name: 'Marketplace', exact: true }).click()
	const card = page.getByRole('link', { name: 'Preview Unassigned Preview (opens in a new tab)' })
	await expect(card).toHaveAttribute('href', `${marketplace}/?_site=${unassigned.id}`)
	const iframe = card.locator('iframe')
	await expect(iframe).toHaveAttribute('sandbox', '')
	const frame = iframe.contentFrame()
	await expect(frame.locator('html')).toHaveAttribute('lang', 'fr')
	await expect(frame.locator('body')).toHaveAttribute('id', 'page')
	await expect(frame.getByRole('heading')).toHaveCSS('color', 'rgb(20, 40, 60)')
	for (const alt of ['Starter artwork', 'Relative artwork']) {
		await expect.poll(() => frame.getByAltText(alt).evaluate((image: HTMLImageElement) => image.naturalWidth)).toBe(24)
	}
	await expect.poll(() => uploadRequests.filter(request => request.site === unassigned.id).map(request => request.path)).toEqual(
		expect.arrayContaining(['/_uploads/artwork.svg?v=1', '/_uploads/relative.svg', '/_uploads/background.svg', '/_uploads/starter.css', '/_uploads/linked.svg', '/_uploads/case.css', '/_uploads/imported.svg'])
	)
	await expect(frame.locator('#linked')).toHaveCSS('color', 'rgb(11, 22, 33)')
	expect(await frame.locator('style').evaluateAll(styles => styles.some(style => style.textContent?.includes('filter: url(#shadow)')))).toBe(true)
	expect(uploadRequests.every(request => request.site === unassigned.id && !request.referrer)).toBe(true)
})

test('An unavailable uploaded stylesheet falls back to the live preview link', async ({ page }) => {
	await mockMarketplace(page, { failStylesheet: true })
	const canceled = page.waitForEvent('requestfailed', request => new URL(request.url()).pathname.endsWith('/_uploads/slow.css'))
	await loginAsDeveloperAtDashboard(page)
	await page.getByRole('button', { name: 'Marketplace', exact: true }).click()
	const card = page.getByRole('link', { name: 'Preview Unassigned Preview (opens in a new tab)' })
	await expect(card.getByRole('status')).toHaveText('Preview unavailable')
	await expect(card.locator('iframe')).toHaveCount(0)
	await expect(card).toHaveAttribute('href', `${marketplace}/?_site=${unassigned.id}`)
	await canceled
})

test('A stylesheet import cycle falls back without refetching the cycle', async ({ page }) => {
	const { uploadRequests } = await mockMarketplace(page, { cycleStylesheet: true })
	await loginAsDeveloperAtDashboard(page)
	await page.getByRole('button', { name: 'Marketplace', exact: true }).click()
	const card = page.getByRole('link', { name: 'Preview Unassigned Preview (opens in a new tab)' })
	await expect(card.getByRole('status')).toHaveText('Preview unavailable')
	expect(uploadRequests.map(request => request.path)).toEqual(['/_uploads/starter.css', '/_uploads/case.css'])
})

test('Create Site uses snapshots for both starter cards and the selected preview', async ({ page }) => {
	const probes = await mockMarketplace(page)
	await loginAsDeveloperAtDashboard(page)
	await page.getByRole('button', { name: 'Create Site', exact: true }).first().click()
	await page.getByLabel('Site Name', { exact: true }).fill('Preview regression')
	await page.getByRole('button', { name: 'Next', exact: true }).click()
	await page.getByRole('tab', { name: 'Marketplace', exact: true }).click()
	const starterCard = page.getByRole('button', { name: /Snapshot Starter/ })
	await assertSafePreview(starterCard.locator('iframe'))
	await starterCard.click()
	await assertSafePreview(page.locator('.wizard-preview iframe'))
	await expect(page.getByRole('link', { name: 'Open live preview' })).toHaveAttribute('href', liveSite)
	// Replacing a selected snapshot must not leave the previous site's content.
	await page.getByRole('button', { name: /Missing Preview/ }).click()
	await expect(page.locator('.wizard-preview iframe')).toHaveCount(0)
	await expect(page.locator('.wizard-preview').getByRole('status')).toHaveText('Preview unavailable')
	await starterCard.click()
	await assertSafePreview(page.locator('.wizard-preview iframe'))
	expect(probes.liveNavigations).toEqual([])
	expect(probes.credentialLeaks).toEqual([])
	expect(probes.activeRequests).toEqual([])
})
