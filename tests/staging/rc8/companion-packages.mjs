import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import fs from 'node:fs/promises'
import path from 'node:path'

const names = { mcp: 'primo-mcp', cli: 'primo-cli' }
const manifest = JSON.parse(await fs.readFile(new URL('../rc8-packages.json', import.meta.url), 'utf8'))
const useRegistry = process.env.PRIMO_TEST_REGISTRY_PACKAGES === '1'
const lockfile = useRegistry
	? JSON.parse(await fs.readFile(new URL('../../../package-lock.json', import.meta.url), 'utf8'))
	: undefined

export const companionVersions = Object.fromEntries(Object.entries(names).map(([key, name]) => [
	key,
	useRegistry ? lockfile.packages[''].devDependencies[name] : manifest[key].archive.slice(name.length + 1, -4)
]))

export async function companionArchives(directory) {
	const archives = await Promise.all(Object.entries(names).map(async ([key, name]) => {
		if (!useRegistry) {
			const item = manifest[key]
			const archive = path.resolve('release/vendor', item.archive)
			const digest = createHash('sha256').update(await fs.readFile(archive)).digest('hex')
			assert.equal(digest, item.sha256, `${name} candidate archive checksum`)
			return [key, archive]
		}

		const version = companionVersions[key]
		const entry = lockfile.packages[`node_modules/${name}`]
		assert.equal(entry.version, version, `${name} must use the exact pinned version`)
		const filename = `${name}-${version}.tgz`
		const url = `https://registry.npmjs.org/${name}/-/${filename}`
		assert.equal(entry.resolved, url, `${name} must resolve to the public npm archive`)
		const response = await fetch(url, { signal: AbortSignal.timeout(45000) })
		assert.ok(response.ok, `${name}@${version} archive returned HTTP ${response.status}`)
		const bytes = Buffer.from(await response.arrayBuffer())
		const integrity = `sha512-${createHash('sha512').update(bytes).digest('base64')}`
		assert.equal(integrity, entry.integrity, `${name} archive must match the npm lockfile integrity`)
		const archive = path.join(directory, filename)
		await fs.writeFile(archive, bytes)
		return [key, archive]
	}))
	return Object.fromEntries(archives)
}
