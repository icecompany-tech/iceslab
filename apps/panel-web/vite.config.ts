import { gzipAsync } from '@gfx/zopfli'
import optimizeLocales from '@react-aria/optimize-locales-plugin'
import react from '@vitejs/plugin-react'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { defineConfig } from 'vite'

const here = import.meta.dirname
const pkg = JSON.parse(readFileSync(resolve(here, 'package.json'), 'utf-8')) as {
  version: string
}

const network = ['nodes', 'hosts', 'cascades']
const traffic = ['traffic', 'subscription']
const admin = ['account', 'settings', 'core-releases', 'queues']

function screenGroup(name: string, contours: string[], wordsOnly = false) {
  return {
    name,
    priority: wordsOnly ? 1 : 0,
    test(id: string) {
      // The shell reads each manifest before any screen is opened.
      if (id.endsWith('/manifest.ts')) return false
      if (wordsOnly && !/\/(?:dict|\w+Dict|cfgWords|routingWords|templateWords|operationLabels)\.ts$/.test(id)) return false
      return contours.some((contour) => id.includes(`/contours/${contour}/`))
    },
  }
}

const panelScreens = screenGroup('panel-screens', [...network, ...traffic, ...admin, 'insights', 'users', 'squads', 'profiles'])

const QR_VIRTUAL_ID = 'virtual:iceslab-qrcodegen'
const QR_RESOLVED_ID = `\0${QR_VIRTUAL_ID}`

export function qrcodegenVirtualModule() {
  return {
    name: 'panel-qrcodegen-static',
    enforce: 'pre' as const,
    resolveId(id: string) {
      return id === QR_VIRTUAL_ID ? QR_RESOLVED_ID : undefined
    },
    load(id: string) {
      if (id !== QR_RESOLVED_ID) return undefined
      const lines = JSON.parse(readFileSync(resolve(here, '../../packages/shared/src/subpage/qrcodegen-min.json'), 'utf8')) as string[]
      const source = lines[1]
      if (typeof source !== 'string' || !source.includes('var qrcodegen;')) throw new Error('qrcodegen-min.json is missing the expected static encoder source')
      return source.replace('var qrcodegen;', 'let qrcodegen;') + '\nexport { qrcodegen };\n'
    },
  }
}

export default defineConfig(({ mode }) => ({
  plugins: [
    qrcodegenVirtualModule(),
    // React Aria ships its strings for every language it knows; the panel speaks two.
    { ...optimizeLocales.vite({ locales: ['ru-RU', 'en-US'] }), enforce: 'pre' },
    {
      name: 'panel-calendar-locales',
      apply: 'build',
      enforce: 'pre',
      resolveId(id, importer) {
        // Specialize React Aria's factory for the same locales as its translated strings.
        if (id === '@internationalized/date' && importer && /[/\\](?:react-aria-components|react-aria|react-stately|@react-aria|@react-stately)[/\\]/.test(importer))
          return resolve(here, 'src/ui/DateTimeField/panelCalendar.ts')
      },
    },
    {
      name: 'precompress-panel-assets',
      apply: 'build',
      enforce: 'post',
      generateBundle: {
        order: 'post',
        async handler(_, bundle) {
          for (const asset of Object.values(bundle)) {
            if (!/\.(?:js|css)$/.test(asset.fileName)) continue
            const bytes = asset.type === 'chunk' ? asset.code : asset.source
            const source = await gzipAsync(bytes, { numiterations: 15 })
            this.emitFile({ type: 'asset', fileName: asset.fileName + '.gz', source })
          }
        },
      },
    },
    react({ jsxImportSource: mode === 'production' ? '@/lib' : 'react' }),
  ],
  // Scope CSS modules with the same Lightning CSS engine Vite uses for minification.
  css: { transformer: 'lightningcss' },
  resolve: {
    alias: { '@': resolve(here, 'src') },
  },
  define: {
    __APP_VERSION__: JSON.stringify(pkg.version),
  },
  // Read by scripts/budget.mjs: which files a screen loads. The image leaves it out.
  build: {
    manifest: true,
    ...(mode === 'production' && {
      minify: 'terser' as const,
      terserOptions: { module: true, compress: { passes: 3 }, maxWorkers: 2 },
    }),
    rolldownOptions: {
      output: {
        // Compact each production chunk before Terser optimizes the delivered program.
        ...(mode === 'production' && { minify: true }),
        codeSplitting: mode === 'production' ? {
          // Compress related lazy screens together. Keep their shared dependencies
          // independently loadable by the shell, login and profile editor.
          includeDependenciesRecursively: false,
          groups: [
            // Recipe defaults read the version catalog during module initialization.
            { name: 'core-catalog-data', test: /\/packages\/shared\/(?:src|dist)\/core-(?:versions(?:\.catalog)?|install-recipes)\.(?:[jt]s|json)$/ },
            // Share the basic form controls without pulling the searchable country picker into login.
            { name: 'form-controls', test: /\/ui\/(?:Field|Button|Banner|Command|Icon)\/|\/ui\/Select\/Select\./ },
            { name: 'query', test: /\/node_modules\/@tanstack\// },
            screenGroup('panel-words', [...network, ...traffic, ...admin, 'users', 'profiles', 'squads', 'insights', 'overview', 'audit'], true),
            { name: 'overlays', test: /\/(?:ui\/(?:Dialog|Confirm|Popover|Menu)\/|useDialogPortal\.ts$)/ },
            { name: 'registry-ui', test: /\/ui\/(?:Check|Flag|Meter|StatCard|Chip|RegistryIcon|Segmented|Switch|Step|HopMeter|CascadeFlow|CoreChip|RadioRow)\// },
            // Calendar and squad picker share the lazy accessibility controls.
            { name: 'aria-controls', test: /\/node_modules\/(?:@internationalized|@react-aria|@react-stately|react-aria-components|react-aria|react-stately)\/|\/ui\/(?:DateTimeField\/DateTimeField|SquadSelect\/SquadSelect|Select\/SearchList)\.tsx$/ },
            {
              ...panelScreens,
              test(id: string) {
                return panelScreens.test(id) ||
                  /\/lib\/(?:storage|net\/portCheck|domain\/nodes)\.ts$/.test(id) ||
                  /\/lib\/old\/(?:nodes|routingPresets|adapterSlot|geoSets)\.ts$/.test(id) ||
                  /\/lib\/domain\/(?:hostInventory|nodeUsers|expiringUsers|squads)\.ts$/.test(id) ||
                  /\/(?:lib\/old|ui\/CodeArea|contours\/(?:audit|overview)\/(?:screens|components|hooks|lib))\//.test(id)
              },
            },
          ],
        } : true,
      },
    },
  },
  server: {
    // Same origin in development too: the session is a SameSite=Strict cookie.
    proxy: {
      '/api': process.env.PANEL_API ?? 'http://127.0.0.1:2515',
      '/admin': process.env.PANEL_API ?? 'http://127.0.0.1:2515',
      '/health': process.env.PANEL_API ?? 'http://127.0.0.1:2515',
      // A regex: a bare /sub would swallow the /subscription screens.
      '^/sub/': process.env.PANEL_API ?? 'http://127.0.0.1:2515',
    },
  },
}))
