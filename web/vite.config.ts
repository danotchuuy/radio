import { writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { defineConfig, type PluginOption } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

const here = (p: string) => fileURLToPath(new URL(p, import.meta.url))

/**
 * The build empties dist/, which would delete the committed placeholder that lets
 * web/embed.go compile on a fresh clone. Put it back after every build.
 */
const keepDistPlaceholder = (): PluginOption => ({
  name: 'radio-keep-dist-placeholder',
  apply: 'build',
  closeBundle() {
    writeFileSync(here('./dist/.gitkeep'), '')
  },
})

export default defineConfig(async ({ command }) => {
  const plugins: PluginOption[] = [react(), tailwindcss(), keepDistPlaceholder()]
  const mock = command === 'serve' && process.env.VITE_MOCK === '1'
  if (mock) {
    // The mock back end is a dev-server middleware. It is loaded only here, so it can
    // never be part of the production bundle.
    const { mockApi } = await import('./mock/plugin.ts')
    plugins.push(mockApi())
  }
  return {
    base: '/',
    plugins,
    build: {
      outDir: 'dist',
      emptyOutDir: true,
      rollupOptions: {
        input: { app: here('./index.html'), landing: here('./landing.html') },
      },
    },
    server: {
      port: 5173,
      proxy: mock ? undefined : { '/api': 'http://localhost:8080' },
    },
    test: {
      environment: 'jsdom',
      include: ['src/**/*.test.{ts,tsx}', 'scripts/**/*.test.mjs'],
    },
  }
})
