import { realpathSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath, URL } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// Use the same physical path for the HTML entry and @ imports. Windows
// short names for the temp directory otherwise duplicate React in the bundle.
const root = realpathSync.native(fileURLToPath(new URL('.', import.meta.url)))
// Chunk hashes also use paths relative to the bundler's working directory.
if (process.platform === 'win32' && process.cwd() !== root && realpathSync.native(process.cwd()) === root) {
  process.chdir(root)
}

export default defineConfig({
  root,
  plugins: [react(), tailwindcss()],
  base: '/',
  resolve: { alias: { '@': join(root, 'src') } },
  build: {
    outDir: '../public',
    emptyOutDir: true,
    assetsInlineLimit: 0,
    license: { fileName: 'dependencies.txt' },
  },
  server: { proxy: { '/v1': 'http://127.0.0.1:8790' } },
})
