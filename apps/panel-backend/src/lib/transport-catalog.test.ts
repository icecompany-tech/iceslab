import { describe, expect, it } from 'vitest';
import {
  DOORS,
  FORMAT_DOORS,
  PROTOCOL_NAMES,
  XRAY_SUBPROTOCOLS,
} from '@iceslab/shared';
import headCatalog from './testdata/catalog-head.json' with { type: 'json' };

describe('neutral transport catalog', () => {
  it('preserves protocol and door order and all format cells', () => {
    expect(JSON.stringify(PROTOCOL_NAMES)).toBe(JSON.stringify(headCatalog.transport.protocolNames));
    expect(JSON.stringify(DOORS)).toBe(JSON.stringify(headCatalog.transport.doors));
    expect(JSON.stringify(XRAY_SUBPROTOCOLS)).toBe(JSON.stringify(headCatalog.transport.xraySubprotocols));
    expect(JSON.stringify(FORMAT_DOORS)).toBe(JSON.stringify(headCatalog.transport.formatDoors));
    for (const [format, cells] of Object.entries(FORMAT_DOORS)) {
      expect(Object.keys(cells), format).toEqual([...DOORS]);
    }
  });

  it('retains the security exceptions and gap reasons used by admission', () => {
    expect(FORMAT_DOORS.surge.vmess).toEqual({ carried: true, exceptReality: true });
    expect(FORMAT_DOORS.outline.shadowsocks).toEqual({ carried: true, exceptSs2022: true });
    expect(FORMAT_DOORS.plain.shadowtls).toEqual({ carried: false, why: 'no-uri-standard' });
    expect(FORMAT_DOORS.singbox.naive).toEqual({ carried: false, why: 'not-yet' });
  });
});
