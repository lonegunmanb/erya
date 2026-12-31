import { accessSync, constants, existsSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, URL } from 'node:url'
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

const EMBEDDED_OUT_DIR = '../internal/webui/dist'

function isWritable(target: string): boolean {
  try {
    accessSync(target, constants.W_OK)
    return true
  } catch {
    return false
  }
}

function resolveOutDir(): string {
  const embeddedDir = fileURLToPath(new URL(EMBEDDED_OUT_DIR, import.meta.url))
  const parentDir = fileURLToPath(new URL('../internal/webui', import.meta.url))
  if (isWritable(embeddedDir) || (!existsSync(embeddedDir) && isWritable(parentDir))) {
    return EMBEDDED_OUT_DIR
  }
  return join(tmpdir(), 'erya-webui-dist')
}

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  build: {
    outDir: resolveOutDir(),
    emptyOutDir: true,
  },
  server: {
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: false,
        ws: true,
      },
      '/healthz': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: false,
      },
    },
  },
})
