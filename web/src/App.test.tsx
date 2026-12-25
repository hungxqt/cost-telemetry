import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { App } from './App'

afterEach(cleanup)

function mockFetch(response: Response) {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
}

describe('App', () => {
  it('shows the API version from the contract endpoint', async () => {
    mockFetch(
      new Response(JSON.stringify({ version: '0.1.0', commit: 'abc', go_version: 'go1.27' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    render(<App />)
    expect(await screen.findByText('0.1.0')).toBeDefined()
    expect(fetch).toHaveBeenCalledWith('/api/v1/version', expect.objectContaining({ credentials: 'same-origin' }))
  })

  it('reports an unreachable API and switches language', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    mockFetch(new Response('unavailable', { status: 503 }))
    render(<App />)
    expect(await screen.findByText(/Không kết nối được API/)).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'English' }))
    expect(screen.getByText(/Cannot reach the API/)).toBeDefined()
  })
})
