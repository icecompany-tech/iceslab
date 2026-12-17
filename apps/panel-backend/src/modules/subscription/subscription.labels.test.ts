import { describe, expect, it } from 'vitest';
import { L, type Labels } from '@iceslab/shared/subpage/subscription.page-text';

describe('subscription label source adapter', () => {
  it('keeps the typed function API for both locales', () => {
    const locales: Record<'ru' | 'en', Labels> = L;
    expect(locales.en.stoppedCard.volume('1', '2')).toBe('1 of 2 GiB');
    expect(locales.ru.stoppedCard.volume('1', '2')).toBe('1 из 2 ГиБ');
    expect(locales.en.protocolsEmpty('<x>&"')).toBe(
      'No servers in this subscription support <x>&". Choose another protocol above or select all protocols.',
    );
    expect(locales.ru.protocolsEmpty('<x>&"')).toBe(
      'В этой подписке нет серверов с поддержкой <x>&". Выберите выше другой протокол или отметьте все протоколы.',
    );
  });

  it('serializes exactly the old JSON shape without function helpers', () => {
    for (const lang of ['ru', 'en'] as const) {
      const serialized = JSON.parse(JSON.stringify({
        ...L[lang],
        protocolsEmpty: L[lang].protocolsEmpty('__PROTOCOLS__'),
      })) as Record<string, unknown>;
      const stoppedCard = serialized.stoppedCard as Record<string, unknown>;
      expect(stoppedCard.volume).toBeUndefined();
      expect(stoppedCard.volumeTemplate).toBeUndefined();
      expect(serialized.protocolsEmptyTemplate).toBeUndefined();
      expect(serialized.protocolsEmpty).toEqual(expect.stringContaining('__PROTOCOLS__'));
    }
  });
});
