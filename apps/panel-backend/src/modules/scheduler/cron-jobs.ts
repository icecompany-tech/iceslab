export interface CronJobSpec {
  name: string;
  pattern: string; // cron-выражение
}

export const CRON_JOBS: CronJobSpec[] = [
  { name: 'reset-traffic-daily',            pattern: '5 0 * * *'  }, // 00:05 каждый день
  { name: 'reset-traffic-monthly-rolling',  pattern: '10 0 * * *' }, // 00:10 каждый день (rolling 30d)
  { name: 'reset-traffic-weekly',           pattern: '15 0 * * 1' }, // понедельник 00:15
  { name: 'reset-traffic-monthly',          pattern: '20 0 1 * *' }, // 1-е число 00:20
  { name: 'review-find-expired',            pattern: '*/30 * * * * *' }, // каждые 30 секунд
  { name: 'review-find-exceeded-traffic',   pattern: '*/45 * * * * *' }, // каждые 45 секунд
  { name: 'node-healthcheck-poll',          pattern: '*/30 * * * * *' }, // каждые 30 секунд
  { name: 'node-metrics-poll',              pattern: '*/15 * * * * *' }, // каждые 15 секунд
  { name: 'torrent-observations', pattern: '15,45 * * * * *' },
  { name: 'node-stats-poll',                pattern: '*/30 * * * * *' }, // каждые 30 секунд - per-user/per-node traffic
  { name: 'reconcile-orphan-users',         pattern: '*/10 * * * *' },   // каждые 10 минут - catch-up for status-flip crashes / dropped jobs
  { name: 'prune-node-minute-traffic',      pattern: '5 * * * *' },    // remove minute buckets older than 24 hours
  { name: 'prune-history',                  pattern: '30 3 * * *' },     // 03:30 каждый день - B2 retention для append-only history-таблиц
  { name: 'alert-near-expiry',              pattern: '0 9 * * *'  },     // 09:00 каждый день - K3 near-expiry/near-cap дайджест в Telegram
  { name: 'xray-release-import', pattern: '*/10 * * * *' },
  { name: 'reconcile-core-installations', pattern: '* * * * *' },
  { name: 'core-release-import', pattern: '*/10 * * * *' },
  { name: 'geo-url-refresh',                pattern: '*/10 * * * *' },   // каждые 10 минут - Ф9.4: гео-наборы по URL, у которых вышел refreshHours
  { name: 'node-cert-renew',                pattern: '20 * * * *' },     // каждый час в :20 - A-124: сертификат ноды за 30 дней до конца
  { name: 'node-drawing-check',             pattern: '40 * * * *' },     // каждый час в :40 - нода, чей рисунок сменился без события (новая панель, правка базы), получает пуш
];
