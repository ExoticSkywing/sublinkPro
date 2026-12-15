import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  CN_DOMESTIC_PROXY_LINK,
  PROXY_DOWNLOAD_PRESETS,
  QUICK_USER_AGENT_OPTIONS,
  USER_AGENT_OPTIONS,
  filterUserAgentOptions,
  getAirportTestState,
  parseAirportPriority
} from './utils.js';

test('airport sort priority accepts signed integers and uses zero for a blank field', () => {
  assert.equal(parseAirportPriority(''), 0);
  assert.equal(parseAirportPriority('0'), 0);
  assert.equal(parseAirportPriority(' 10 '), 10);
  assert.equal(parseAirportPriority('-1'), -1);
  assert.equal(parseAirportPriority('-2147483648'), -2147483648);
  assert.equal(parseAirportPriority('2147483647'), 2147483647);
});

test('airport sort priority rejects invalid inputs and values outside the API range', () => {
  for (const value of ['1.5', '1e3', '-', 'abc', '-2147483649', '2147483648']) {
    assert.equal(parseAirportPriority(value), null, value);
  }
});

test('airport checks distinguish recorded failures from never tested nodes', () => {
  assert.equal(getAirportTestState({ hasTestedNodes: true, delayPassCount: 0, speedPassCount: 0 }, 2), 'tested');
  assert.equal(getAirportTestState({ hasTestedNodes: false, delayPassCount: 0, speedPassCount: 0 }, 2), 'untested');
  assert.equal(getAirportTestState(undefined, 2), 'untested');
});

test('zero nodes have a separate empty state', () => {
  assert.equal(getAirportTestState({ hasTestedNodes: false, delayPassCount: 0, speedPassCount: 0 }, 0), 'empty');
});

test('latency only, partial success and older successful responses retain pass counts', () => {
  assert.equal(getAirportTestState({ hasTestedNodes: true, delayPassCount: 1, speedPassCount: 0 }, 4), 'tested');
  assert.equal(getAirportTestState({ delayPassCount: 42, speedPassCount: 0 }, 45), 'tested');
  assert.equal(getAirportTestState({ delayPassCount: 0, speedPassCount: 1 }, 2), 'tested');
});

test('user-agent presets expose authentic mainstream clients and filter without hiding presets on exact match', () => {
  const values = USER_AGENT_OPTIONS.map((item) => item.value);
  assert.ok(values.includes('clash-verge/v2.2.3'));
  assert.ok(values.includes('FlClash/v0.8.86 clash.meta'));
  assert.ok(values.includes('mihomo.party/v1.7.6 (clash.meta)'));
  assert.ok(values.includes('ClashMetaForAndroid/2.11.5.Meta'));
  assert.ok(values.includes('Stash/3.0.0 Clash/1.18.0'));
  assert.ok(values.includes('Shadowrocket/2556 CFNetwork/3826.400.120 Darwin/24.3.0'));
  assert.ok(values.includes('v2rayN/7.10.5'));
  assert.ok(QUICK_USER_AGENT_OPTIONS.length >= 6);

  // Exact match to selected preset returns full preset list so dropdown stays switchable
  assert.equal(
    filterUserAgentOptions(USER_AGENT_OPTIONS, 'clash-verge/v2.2.3', 'clash-verge/v2.2.3').length,
    USER_AGENT_OPTIONS.length
  );
  // Typing partial custom query filters matching presets
  const filtered = filterUserAgentOptions(USER_AGENT_OPTIONS, 'shadowrocket', '');
  assert.equal(filtered.length, 1);
  assert.equal(filtered[0].id, 'shadowrocket');
});

test('proxy download presets expose domestic Wuhan home-broadband gateway tunnel and auto-best option', () => {
  assert.equal(CN_DOMESTIC_PROXY_LINK, 'socks5://cn-exit-proxy:18661');
  assert.equal(PROXY_DOWNLOAD_PRESETS.length, 2);
  assert.equal(PROXY_DOWNLOAD_PRESETS[0].value, 'socks5://cn-exit-proxy:18661');
  assert.equal(PROXY_DOWNLOAD_PRESETS[0].domestic, true);
  assert.equal(PROXY_DOWNLOAD_PRESETS[1].value, '');
});
