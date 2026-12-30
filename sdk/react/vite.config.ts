import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

// voice.js 在构建时直接从 internal/rtc 打进产物，这里不留副本。
export default defineConfig({
  plugins: [react()],
  build: {
    target: 'es2023',
    minify: false,
    lib: { entry: { index: 'src/index.ts', media: 'src/media.ts', electron: 'src/electron.ts' }, formats: ['es'] },
    rollupOptions: { external: [/^react($|\/)/, 'lucide-react', 'electron'] },
  },
  test: { include: ['test/**/*.test.{ts,tsx}'], environment: 'happy-dom', restoreMocks: true },
})
