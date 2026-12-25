import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

export default defineConfig({
  plugins: [react()],
  // Everything stays a same-origin file, which the server's CSP requires.
  build: { assetsInlineLimit: 0, emptyOutDir: true },
  server: { fs: { allow: ['..'] }, proxy: { '^/(tidegate.v1.AdminService|healthz|demo.json)': process.env.TIDEGATE_URL ?? 'http://localhost:8080' } },
})
