import type { Locale } from '@/lib/i18n'
import { qrSvg } from '@/lib/qr'

const copy = {
  ru: {
    title: 'Новый адрес подписки',
    date: 'Дата отключения прежнего адреса',
    qr: 'QR-код подписки',
    steps: [
      'Откройте приложение и выберите добавление подписки.',
      'Отсканируйте QR-код с другого экрана или скопируйте ссылку целиком и вставьте её в приложении.',
      'Обновите новую подписку и проверьте подключение. После этого можно удалить прежний профиль.',
    ],
    private: 'Ссылка и QR-код дают доступ к вашей подписке. Храните их в тайне.',
  },
  en: {
    title: 'New subscription address',
    date: 'Old address shutdown date',
    qr: 'Subscription QR code',
    steps: [
      'Open your app and choose Add subscription.',
      'Scan the QR code from another screen or copy the entire link and paste it into the app.',
      'Refresh the new subscription and test the connection before removing the old profile.',
    ],
    private: 'The link and QR code grant access to your subscription. Keep them private.',
  },
}

export function validShutdownDate(day: string): boolean {
  if (!/^[1-9]\d{3}-\d{2}-\d{2}$/.test(day)) return false
  const time = Date.parse(day)
  return Number.isFinite(time) && new Date(time).toISOString().slice(0, 10) === day
}

// An offline document with no scripts, navigation, remote images or user metadata.
// Strictly limit both interpolated values to canonical, markup-free text.
export function subscriptionCard(address: string, day: string, locale: Locale): string {
  if (!validShutdownDate(day) || !/^https:\/\/[a-z0-9.-]+(:[0-9]+)?\/[a-zA-Z0-9_-]+\/[a-zA-Z0-9_-]{8,128}(\?protocols=[a-zA-Z0-9_-]{1,64})?$/.test(address) || new URL(address).href !== address) {
    throw new Error('Invalid subscription card')
  }
  const words = copy[locale]
  const qr = qrSvg(address)
  return `<!doctype html>
<html lang="${locale}">
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'">
<meta name="referrer" content="no-referrer">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>${words.title}</title>
<style>
:root{color-scheme:light;--accent:LinkText;--gap:2ch;--line:thin solid GrayText;--measure:60ch}
*{box-sizing:border-box}body{margin:0;background:ButtonFace;color:CanvasText;font-family:system-ui,sans-serif;line-height:1.5}
main{margin:4vh auto;padding:clamp(var(--gap),5vw,4ch);max-width:var(--measure);background:Canvas;border-top:thick solid var(--accent)}
h1{font-size:165%;line-height:1.2;margin:0 0 1ch}time{display:inline-block;color:var(--accent);font-weight:700}
svg{display:block;margin:var(--gap) auto;width:100%;max-width:calc(var(--measure) / 2)}
code{display:block;overflow-wrap:anywhere;user-select:all;padding:var(--gap);border:var(--line);border-radius:1ch}
ol{padding-left:3ch}li{margin-bottom:1ch}li::marker{color:var(--accent);font-weight:700}
footer{border-top:var(--line);padding-top:var(--gap);font-size:90%}
@media print{main{margin:0 auto;padding:0}svg{max-width:65mm}body{background:Canvas}}
</style>
</head>
<body><main>
<h1>${words.title}</h1>
${words.date} · <time datetime="${day}">${day}</time>
<svg xmlns="http://www.w3.org/2000/svg" role="img" aria-label="${words.qr}" viewBox="0 0 ${qr.side} ${qr.side}">
<rect width="100%" height="100%" fill="white"/><path d="${qr.path}" fill="black" shape-rendering="crispEdges"/>
</svg>
<code>${address}</code>
<ol>${words.steps.map((step) => `<li>${step}</li>`).join('')}</ol>
<footer>${words.private}</footer>
</main></body></html>`
}

export function downloadSubscriptionCard(html: string) {
  const blob = new Blob([html], { type: 'text/html;charset=utf-8' })
  const file = URL.createObjectURL(blob)
  try {
    const link = document.createElement('a')
    link.download = 'subscription.html'
    link.href = file
    link.click()
  } finally {
    window.setTimeout(() => URL.revokeObjectURL(file), 1000)
  }
}
