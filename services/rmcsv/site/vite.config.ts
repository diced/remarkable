import { cpSync, readFileSync, writeFileSync } from 'node:fs';
import { basename, join } from 'node:path';
import { brotliCompressSync, constants } from 'node:zlib';
import { randomBytes } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { nativeRenderer } from './native-renderer.vite';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';
import { defineConfig } from 'vite';

export default defineConfig(({ command, isPreview }) => {
  // Vite tags its development scripts and injected styles with this nonce.
  const nonce = command === 'serve' && !isPreview ? randomBytes(18).toString('base64') : undefined;
  return {
    base: './',
    html: { cspNonce: nonce },
    plugins: [
      react(),
      tailwindcss(),
      nativeRenderer(),
      {
        name: 'reader-compressed-assets',
        apply: 'build',
        writeBundle({ dir = 'dist' }, bundle) {
          // Only the reader's public, fingerprinted code has encoded variants.
          for (const name of Object.keys(bundle)) {
            if (!/^assets\/[^/]+-[A-Za-z0-9_-]{8}\.(m?js|css)$/.test(name)) continue;
            const file = join(dir, name);
            const data = readFileSync(file);
            if (data.length < 4096) continue;
            const encoded = brotliCompressSync(data, {
              params: {
                [constants.BROTLI_PARAM_QUALITY]: 8,
                [constants.BROTLI_PARAM_MODE]: constants.BROTLI_MODE_TEXT,
              },
            });
            if (encoded.length < data.length) writeFileSync(file + '.br', encoded);
          }
        },
      },
      {
        name: 'pdf-reader-assets',
        apply: 'build',
        writeBundle({ dir = 'dist' }) {
          for (const name of ['cmaps', 'standard_fonts', 'wasm', 'iccs']) {
            cpSync(join('node_modules/pdfjs-dist', name), join(dir, 'pdfjs', name), {
              recursive: true,
              filter: (path) => basename(path) === name || /\.(bcmap|ttf|pfb|wasm|js|icc)$/.test(path),
            });
          }
        },
      },
      nonce !== undefined && {
        name: 'reader-dev-csp',
        transformIndexHtml(html) {
          return html
            .replace("script-src 'self'", `script-src 'self' 'nonce-${nonce}'`)
            .replace("style-src 'self'", `style-src 'self' 'nonce-${nonce}'`)
            .replace(
              "connect-src 'self'",
              "connect-src 'self' ws://localhost:* ws://127.0.0.1:* ws://[::1]:*",
            );
        },
      },
    ],
    // The HPKE package also supports Node. Its fallback must use browser WebCrypto here.
    worker: { format: 'es', plugins: () => [nativeRenderer()] },
    optimizeDeps: { exclude: ['remarkable-rm'] },
    resolve: {
      alias: [
        { find: '@', replacement: fileURLToPath(new URL('./src', import.meta.url)) },
        {
          find: /^crypto$/,
          replacement: fileURLToPath(new URL('./src/protocol/webcrypto.ts', import.meta.url)),
        },
      ],
    },
  };
});
