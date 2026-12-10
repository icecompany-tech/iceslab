import { componentsOfEngine, CORE_ARCHES, CORE_RECIPE_DEFAULTS, CORE_VERSIONS, ENGINE_NAMES, type EngineName } from '@iceslab/shared';

type Locale = 'ru' | 'en';
type Core = EngineName | 'tproxy-server';
type Description = {
  name: string;
  purpose: [string, string];
  delivery: [string, string];
  sources: string[];
};

const descriptions: Record<Core, Description> = {
  xray: {
    name: 'Xray', purpose: ['VLESS, VMess, Trojan, Shadowsocks, SOCKS и HTTP.', 'VLESS, VMess, Trojan, Shadowsocks, SOCKS and HTTP.'],
    delivery: ['Архив ZIP', 'ZIP archive'], sources: ['XTLS/Xray-core'],
  },
  hysteria: {
    name: 'Hysteria 2', purpose: ['Прокси поверх QUIC для клиентов Hysteria 2.', 'QUIC proxy for Hysteria 2 clients.'],
    delivery: ['Бинарный файл', 'Standalone binary'], sources: ['HyNetworks/hysteria'],
  },
  singbox: {
    name: 'sing-box', purpose: ['Мультипротокольное ядро для профилей и межнодовых соединений.', 'Multi-protocol core for profiles and links between nodes.'],
    delivery: ['Архив tar.gz', 'tar.gz archive'], sources: ['SagerNet/sing-box'],
  },
  amneziawg: {
    name: 'AmneziaWG', purpose: ['VPN с модулем ядра Linux и утилитами awg и awg-quick.', 'VPN using a Linux kernel module and the awg and awg-quick tools.'],
    delivery: ['Сборка из исходников', 'Built from source'], sources: ['amnezia-vpn/amneziawg-linux-kernel-module', 'amnezia-vpn/amneziawg-tools'],
  },
  naive: {
    name: 'NaiveProxy', purpose: ['HTTPS-прокси на Caddy с модулем forwardproxy.', 'HTTPS proxy using Caddy with the forwardproxy module.'],
    delivery: ['Сборка на ноде через xcaddy', 'Built on the node with xcaddy'], sources: ['caddyserver/caddy', 'caddyserver/xcaddy', 'klzgrad/forwardproxy'],
  },
  mieru: {
    name: 'Mieru', purpose: ['Сервер mita для подключений клиентов Mieru.', 'The mita server for Mieru clients.'],
    delivery: ['Пакет DEB', 'DEB package'], sources: ['enfein/mieru'],
  },
  mtproto: {
    name: 'MTProto (mtg)', purpose: ['Прокси для приложений Telegram.', 'Proxy for Telegram apps.'],
    delivery: ['Архив tar.gz', 'tar.gz archive'], sources: ['9seconds/mtg'],
  },
  'tproxy-server': {
    name: 'Telegram WEB', purpose: ['WebSocket для Telegram Web через Caddy, tproxy-server и MTProxy.', 'WebSocket access for Telegram Web through Caddy, tproxy-server and MTProxy.'],
    delivery: ['Установка комплекта из исходников', 'Install the service kit from source'], sources: ['telegramdesktop/tproxy-server'],
  },
};

interface RecommendedBuild { label: string; repository: string | null; arches: string[] }

export function coreInventory(locale: Locale, hysteria: RecommendedBuild | null) {
  const language = locale === 'ru' ? 0 : 1;
  const engines: Core[] = [...ENGINE_NAMES, 'tproxy-server'];
  return engines.map(id => {
    const info = descriptions[id];
    const versions: string[] = [];
    const arches = new Set<string>();
    let sources = info.sources;
    if (id === 'hysteria' && hysteria) {
      versions.push(hysteria.label);
      for (const arch of hysteria.arches) arches.add(arch);
      sources = [hysteria.repository ?? (locale === 'ru' ? 'Своя сборка' : 'Custom build')];
    } else {
      for (const component of componentsOfEngine(id)) {
        const entry = CORE_VERSIONS[component];
        const pin = entry.releases.find(r => r.version === entry.pinned);
        if (!pin) continue;
        const part = component === 'amneziawg-module' ? (locale === 'ru' ? 'Модуль' : 'Module')
          : component === 'amneziawg-tools' ? (locale === 'ru' ? 'Утилиты' : 'Tools') : '';
        versions.push(part ? part + ' · ' + pin.version : pin.version);
        for (const arch of Object.keys(pin.assets ?? {})) arches.add(arch);
        if (pin.repo) sources = [pin.repo];
      }
    }
    if (id === 'naive') {
      versions.push('Caddy ' + CORE_RECIPE_DEFAULTS.naive.caddy);
      arches.add('amd64');
      arches.add('arm64');
    } else if (id === 'tproxy-server') {
      versions.push(CORE_RECIPE_DEFAULTS['tproxy-server'].commit);
      arches.add('amd64');
    } else if (id === 'amneziawg') {
      for (const arch of CORE_ARCHES) arches.add(arch);
    }
    return { id, name: info.name, purpose: info.purpose[language], delivery: info.delivery[language], versions, arches: [...arches], sources };
  });
}
