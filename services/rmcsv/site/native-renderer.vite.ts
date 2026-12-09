import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, join } from 'node:path';
import type { Plugin } from 'vite';

// The package's default ESM entry imports Node's PNG/JPEG encoders. Its published
// browser distribution contains exactly the scene parser and SVG renderer we use.
export function nativeRenderer(): Plugin {
  const require = createRequire(import.meta.url);
  const browser = join(dirname(require.resolve('remarkable-rm')), 'index.global.js');
  const id = '\0rmcsv-native-renderer';
  return {
    name: 'rmcsv-native-renderer',
    enforce: 'pre',
    resolveId(source) {
      if (source === 'remarkable-rm') return id;
    },
    load(source) {
      if (source !== id) return;
      const bundle = readFileSync(browser, 'utf8').replace(/^\/\/# sourceMappingURL=.*$/m, '');
      return bundle + '\nexport const { parse, renderToSvg } = RemarkableRM;\n';
    },
  };
}
