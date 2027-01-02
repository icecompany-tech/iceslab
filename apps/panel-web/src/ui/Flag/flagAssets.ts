export const FLAG_ASSETS = Object.entries(import.meta.glob<string>('/node_modules/flag-icons/flags/4x3/*.svg', {
  eager: true,
  import: 'default',
  query: '?url&no-inline',
})).reduce<Record<string, string>>((assets, [path, url]) => {
  const code = path.slice(path.lastIndexOf('/') + 1, -4).toUpperCase()
  assets[code] = url
  return assets
}, {})

export const TEXT_FALLBACK_CODES = new Set(['XX', 'ZZ'])
