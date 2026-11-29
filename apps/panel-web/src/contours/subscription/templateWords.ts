import type { TemplateType } from '@/lib/old/subscriptionTemplates'

export const templateOrder: TemplateType[] = ['xray-json-array', 'xray-json', 'singbox', 'mihomo', 'stash', 'clash']

export function templateStarter(type: TemplateType): string {
  if (type === 'singbox') return '{\n  "outbounds": [\n    { "type": "selector", "tag": "Auto", "outbounds": ["direct"] },\n    { "type": "direct", "tag": "direct" }\n  ],\n  "route": { "final": "Auto" }\n}'
  if (type.startsWith('xray-')) return '{\n  "routing": { "rules": [] },\n  "outbounds": [\n    { "tag": "direct", "protocol": "freedom" }\n  ]\n}'
  return 'proxies: []\nproxy-groups:\n  - name: Auto\n    type: select\n    proxies: []\nrules:\n  - MATCH,Auto'
}

export const TEMPLATE_WORDS = {
  ru: {
    all: 'Все', own: 'Свои', unchecked: 'Ядро не проверило', unknown: 'Нет результата', failed: 'Ядро отклонило',
    search: 'Имя шаблона', rows: 'Шаблоны', template: 'Шаблон', format: 'Отдаётся форматом', used: 'В правилах', edited: 'Правлен', check: 'Проверка',
    builtIn: 'встроенный', defaults: 'Встроенные шаблоны', caption: 'шаблон это целый конфиг клиента, куда панель вставляет ваши серверы',
    noMatches: 'Подходящих шаблонов нет', clear: 'Сбросить фильтры', nameLabel: 'Имя, по нему шаблон выбирают в правиле выдачи',
    refusalHint: 'Исправьте указанную причину и повторите сухой прогон. До успешного сохранения панель продолжит выдавать прежнюю версию.', taken: 'имя занято', example: 'Например, Happ с группами', typeInfo: 'Решает каркас, место для серверов и формат ответа. После создания не меняется.',
    types: ['Массив конфигов Xray, так читает Happ', 'Один конфиг Xray с балансировкой', 'Конфиг sing-box для Hiddify и похожих', 'Clash YAML для ядра mihomo', 'Clash YAML для Stash', 'Clash YAML для старого ядра'],
    body: 'Тело шаблона', starter: 'Тело шаблона, каркас типа', onSave: 'Ядро спросим при сохранении', shortcut: 'проверит и сохранит',
    verifyInfo: 'Сохранение собирает шаблон на трёх синтетических узлах и запрашивает проверку ядра.',
    file: 'Выбрать файл', fileType: 'Тип, определён по файлу', checkImport: 'Перед сохранением нужен сухой прогон: файл писали не здесь.',
    importFail: 'Не удалось прочитать файл', copy: 'Скопировать', copied: 'Скопировано', copyFail: 'Не удалось скопировать',
    fullscreen: 'На весь экран', exitFull: 'Выйти из полного экрана', history: 'История правок', saveFirst: 'Для предпросмотра запустите сухой прогон.',
    asType: 'шаблон', emptyFailure: 'Не удалось прочитать список шаблонов. Повторите загрузку. Сохранённые шаблоны продолжают действовать.',
  },
  en: {
    all: 'All', own: 'Custom', unchecked: 'Unchecked by core', unknown: 'No result', failed: 'Rejected by core',
    search: 'Template name', rows: 'Templates', template: 'Template', format: 'Served as', used: 'Used by rules', edited: 'Edited', check: 'Check',
    builtIn: 'built-in', defaults: 'Built-in templates', caption: 'a template is the full client config where the panel inserts your servers',
    noMatches: 'No matching templates', clear: 'Clear filters', nameLabel: 'Name used to select the template in a delivery rule',
    refusalHint: 'Correct the reported problem and run the check again. Until a save succeeds, the panel continues serving the previous version.', taken: 'name is taken', example: 'For example, Happ with groups', typeInfo: 'Sets the structure, server slots and response format. Fixed after creation.',
    types: ['An array of Xray configs for Happ', 'One Xray config with balancing', 'A sing-box config for Hiddify and similar clients', 'Clash YAML for the mihomo core', 'Clash YAML for Stash', 'Clash YAML for the legacy core'],
    body: 'Template body', starter: 'Template body and starter config', onSave: 'The core will be checked on save', shortcut: 'checks and saves',
    verifyInfo: 'Saving renders the template with three synthetic nodes and requests a core check.',
    file: 'Select a file', fileType: 'Type detected from file', checkImport: 'Run a dry run before saving an imported file.',
    importFail: 'Could not read the file', copy: 'Copy', copied: 'Copied', copyFail: 'Copy failed',
    fullscreen: 'Full screen', exitFull: 'Exit full screen', history: 'Revision history', saveFirst: 'Run a dry run to preview the client config.',
    asType: 'template', emptyFailure: 'The template list could not be read. Retry loading the page. Your saved templates are still in effect.',
  },
}
