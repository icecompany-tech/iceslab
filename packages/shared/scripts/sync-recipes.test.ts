import assert from 'node:assert/strict';
import test from 'node:test';
import { RECIPES_REGISTRY } from '../src/index.ts';
import { buildRecipeSnapshot, serializeRecipeSnapshot, sha256Hex } from './recipe-snapshot.ts';

test('shared recipe sync keeps deterministic serialization and validates the schema', () => {
    const index = new TextEncoder().encode(JSON.stringify([{ schemaVersion: 2, id: 'demo', engine: 'native', protocol: 'hysteria2', emoji: '🧪', name: 'Demo', description: 'Demo', details: 'Demo', dpiResistance: 1, speed: 1, apply: {} }]));
    const pin = { ...RECIPES_REGISTRY, indexSha256: sha256Hex(index) };
    const snapshot = buildRecipeSnapshot(index, pin);
    assert.equal(serializeRecipeSnapshot(snapshot), `${JSON.stringify(snapshot, null, 2)}\n`);
});
