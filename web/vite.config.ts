import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// The build goes into the Go package that embeds it (internal/webui), and is
// committed: the Go module builds without Node. Rebuild with `make web`.
export default defineConfig({
  plugins: [react(), tailwindcss()],
  build: {
    outDir: '../internal/webui/dist',
    emptyOutDir: true,
    chunkSizeWarningLimit: 2048,
  },
  server: {
    // `pnpm dev` talks to a Controller on :2017 (example/resident).
    proxy: { '/api': 'http://localhost:2017' },
  },
})
