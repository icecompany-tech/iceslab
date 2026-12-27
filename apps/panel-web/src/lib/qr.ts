import { qrcodegen } from 'virtual:iceslab-qrcodegen'

export interface StaticQrCode {
  readonly size: number
  getModule(x: number, y: number): boolean
}

export interface QrSvg {
  readonly side: number
  readonly path: string
}

const QUIET_MODULES = 4

export function qrSvg(text: string): QrSvg {
  const qr = qrcodegen.QrCode.encodeText(text, qrcodegen.QrCode.Ecc.MEDIUM) as StaticQrCode
  const side = qr.size + QUIET_MODULES * 2
  const parts: string[] = []
  for (let y = 0; y < qr.size; y += 1) {
    for (let x = 0; x < qr.size; x += 1) {
      if (qr.getModule(x, y)) parts.push(`M${x + QUIET_MODULES},${y + QUIET_MODULES}h1v1h-1z`)
    }
  }
  return { side, path: parts.join('') }
}
