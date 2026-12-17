/**
 * Клиентский скрипт страницы подписки.
 *
 * Отдельным файлом по той же причине, что и стили: 280 строк, которые
 * сборка разметки только вставляет. Из страницы сюда приезжают ровно пять
 * значений, и ни одно из них не адрес конфига: тело конфига на странице не
 * печатается, за ним всегда идёт запрос.
 */
import pageScriptSource from './page-script.json' with { type: 'json' };

export interface PageScriptOpts {
  /** Адрес подписки, его копируют кнопки и показывает окно переноса. */
  subUrl: string;
  /** Платформы без камеры: у них нет кнопки переноса. */
  noTransfer: readonly string[];
  /** Слово, которым кнопка отвечает на удачное копирование. */
  copied: string;
  /** Подписи переключателя списка, свёрнуто и раскрыто. */
  hideAll: string;
  showAll: string;
  /** Порядок протоколов панели: одна выборка пишется в ссылку одним способом. */
  protocolOrder: readonly string[];
}

export function pageScript(o: PageScriptOpts): string {
  const jsonLiteral = (value: unknown): string => {
    const result = JSON.stringify(value);
    if (result === undefined) throw new Error('pageScript value is not JSON-serializable');
    return result;
  };
  let script = pageScriptSource.templateLines.join('\n')
    .replace('__PAGE_SUB_URL_JSON__', jsonLiteral(o.subUrl))
    .replace('__PAGE_NO_TRANSFER_JSON__', jsonLiteral(o.noTransfer))
    .replaceAll('__PAGE_COPIED_JSON__', jsonLiteral(o.copied))
    .replace('__PAGE_HIDE_ALL_JSON__', jsonLiteral(o.hideAll))
    .replace('__PAGE_SHOW_ALL_JSON__', jsonLiteral(o.showAll))
    .replace('__PAGE_PROTOCOL_ORDER_JSON__', jsonLiteral(o.protocolOrder))
    .replace('__PAGE_WITH_PROTOCOLS_FUNCTION__', pageScriptSource.withProtocolsFunction);
  if (script.includes('__PAGE_')) throw new Error('pageScript template has an unresolved placeholder');
  return script;
}
