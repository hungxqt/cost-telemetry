import react from '@vitejs/plugin-react'
import { loadEnv } from 'vite'
import { defineConfig } from 'vitest/config'

// The SPA calls the API on the same origin under /api (ADR-0007).
// During development Vite proxies /api to the local API server; override the
// target with CT_WEB_API_TARGET (environment variable or web/.env.local).
export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, '.', 'CT_WEB_')
  return {
    plugins: [react()],
    server: {
      port: 5173,
      strictPort: true,
      proxy: {
        '/api': { target: env.CT_WEB_API_TARGET || 'http://localhost:8080', changeOrigin: false },
      },
    },
    build: {
      outDir: 'dist',
      sourcemap: true,
    },
    test: {
      environment: 'jsdom',
      restoreMocks: true,
    },
  }
})
