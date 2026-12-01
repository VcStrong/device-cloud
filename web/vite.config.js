import { defineConfig } from 'vite';

// 开发时 /api、/ws 代理到 Hub（默认 :8080，可用 DC_HUB 覆盖）
const hub = process.env.DC_HUB || 'http://localhost:8080';

export default defineConfig({
  server: {
    port: 5173,
    proxy: {
      '/api': { target: hub, changeOrigin: true },
      '/ws': { target: hub.replace(/^http/, 'ws'), ws: true, changeOrigin: true },
    },
  },
  build: { outDir: 'dist', target: 'es2022' },
  test: { environment: 'jsdom', include: ['tests/**/*.test.js'] },
});
