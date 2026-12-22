import { defineConfig } from 'vite';

export default defineConfig({
  build: {
    ssr: 'renderer/render.ts',
    outDir: 'renderer-dist',
    target: 'node24',
    rollupOptions: { output: { entryFileNames: 'render.mjs', chunkFileNames: '[name]-[hash].mjs' } },
  },
});
