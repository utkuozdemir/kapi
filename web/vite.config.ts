import { preact } from '@preact/preset-vite'
import { defineConfig } from 'vite'

const devAPI = process.env.KAPI_DEV_API || 'http://127.0.0.1:19090'

export default defineConfig({
  plugins: [preact()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
  },
  server: {
    proxy: {
      '/api': devAPI,
      '/static': devAPI,
      '/metrics': devAPI,
      '/healthz': devAPI,
      '/manifest.webmanifest': devAPI,
      '/favicon.ico': devAPI,
      '/apple-touch-icon.png': devAPI,
    },
  },
})
