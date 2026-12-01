import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

const upstream = {
  target: process.env.PMC_DEV_API_TARGET || 'http://127.0.0.1:8080',
  changeOrigin: false,
}

export default defineConfig({
  plugins: [react()],
  server: {
    host: '127.0.0.1',
    proxy: { '/api': upstream, '/healthz': upstream },
  },
})
