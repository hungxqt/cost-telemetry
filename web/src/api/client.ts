import type { components } from './schema'

export type VersionInfo = components['schemas']['VersionInfo']

// getVersion calls GET /api/v1/version. Types come from the OpenAPI contract
// (npm run gen:api), so a contract change breaks the build instead of the UI.
export async function getVersion(signal?: AbortSignal): Promise<VersionInfo> {
  const res = await fetch('/api/v1/version', {
    headers: { Accept: 'application/json' },
    credentials: 'same-origin',
    ...(signal ? { signal } : {}),
  })
  if (!res.ok) {
    throw new Error(`GET /api/v1/version failed with status ${res.status}`)
  }
  return (await res.json()) as VersionInfo
}
