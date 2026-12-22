import { defineConfig } from 'vite';

export default defineConfig({
  // Each render is a short-lived process. Bundle the PDF writer so Node
  // need not open hundreds of CommonJS files for a single-page export.
  ssr: { noExternal: ['pdf-lib', '@pdf-lib/standard-fonts', '@pdf-lib/upng', 'pako', 'tslib'] },
  build: {
    ssr: 'renderer/render.ts',
    outDir: 'renderer-dist',
    target: 'node24',
    rollupOptions: { output: { entryFileNames: 'render.mjs', chunkFileNames: '[name]-[hash].mjs' } },
  },
});
