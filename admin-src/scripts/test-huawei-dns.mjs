import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { createContext, runInContext } from 'node:vm';
import ts from 'typescript';

async function load(name, extra = {}) {
  const source = await readFile(new URL('../src/lib/' + name + '.ts', import.meta.url), 'utf8');
  const ctx = createContext({ exports: {}, ...extra });
  const { outputText } = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2020, module: ts.ModuleKind.CommonJS } });
  runInContext(outputText, ctx);
  return ctx.exports;
}

const { huaweiReference, huaweiPayload, huaweiLineOptions, huaweiLineLabel, huaweiRecordsForFilter,
  huaweiDNSPath, huaweiNeedsRefresh, matchesHuaweiLine } = await load('huaweiDNS');
const zone = { id: '900719925474099312345678900', name: 'example.com' };
const row = { id: '0000abc123', version: 'v2' };
const form = { sub_domain: 'www', record_type: 'A', ttl: 10, value: '192.0.2.1\r\n192.0.2.2\n', weight: 0 };

test('Huawei preserves string IDs, all answers, zero weight and revision', () => {
  const payload = huaweiPayload(zone, row, { ...form, record_line_id: 'Dianxin' });
  assert.deepEqual(JSON.parse(JSON.stringify(payload)), {
    domain: zone.name, domain_id: zone.id, record_id: row.id, version: row.version,
    sub_domain: 'www', record_type: 'A', record_line_id: 'Dianxin', ttl: 10,
    records: ['192.0.2.1', '192.0.2.2'], weight: 0,
  });
  assert.throws(() => huaweiReference(zone, { id: row.id }), /版本/);
  assert.throws(() => huaweiReference({ ...zone, id: 123 }), /域名/);
  assert.throws(() => huaweiReference(zone, { ...row, id: 123 }), /记录/);
});

test('Huawei creates on the default line, keeps MX preferences inline and preserves TXT whitespace', () => {
  const payload = huaweiPayload(zone, null, { ...form, weight: null, record_type: 'MX', value: '10 a.example.com.\n20 b.example.com.' });
  assert.equal('record_id' in payload, false);
  assert.equal(payload.record_line_id, 'default_view');
  assert.equal(payload.weight, undefined);
  assert.equal(payload.records[1], '20 b.example.com.');
  assert.equal(huaweiPayload(zone, null, { ...form, record_type: 'TXT', value: '"hello  world"' }).records[0], '"hello  world"');
  assert.throws(() => huaweiPayload(zone, null, { ...form, value: '\n ' }), /记录值/);
  assert.throws(() => huaweiPayload(zone, null, { ...form, value: '1\n1' }), /重复/);
  assert.throws(() => huaweiPayload(zone, null, { ...form, record_type: 'CNAME' }), /CNAME/);
});

test('Huawei re-reads stale lists after a write and stops on the expected result or error', () => {
  const current = { ...row, status: 'ACTIVE' };
  const disabled = { ...row, status: 'DISABLE' };
  const change = { id: row.id, previous: row.version };
  for (const [action, before, after] of [
    ['create', [], [current]], ['delete', [current], []],
    ['edit', [current], [{ ...current, version: 'v3' }]],
    ['ENABLE', [disabled], [current]], ['DISABLE', [current], [disabled]],
  ]) {
    assert.equal(huaweiNeedsRefresh(before, { ...change, action }), true);
    assert.equal(huaweiNeedsRefresh(after, { ...change, action }), false);
    assert.equal(huaweiNeedsRefresh([{ ...current, status: 'ERROR' }], { ...change, action }), false);
  }
  assert.equal(huaweiNeedsRefresh([{ ...current, status: 'PENDING_UPDATE' }]), true);
  assert.equal(huaweiNeedsRefresh([current]), false);
});

test('Huawei line tree deduplicates IDs and tolerates loops', () => {
  const lines = huaweiLineOptions([
    { id: 'cn', name: '中国', father_id: 'default_view' },
    { id: 'ct', name: '电信', father_id: 'cn' },
    { id: 'ct', name: '重复的线路' },
    { id: 'loop', name: '自定义', father_id: 'loop' },
    { id: 'default_view', name: '默认' },
  ]);
  assert.equal(lines.length, 4);
  assert.equal(lines[0].value, 'default_view');
  assert.equal(lines.find(item => item.value === 'ct').label, '中国 / 电信');
  assert.equal(lines.find(item => item.value === 'loop').group, 'other');
});

test('Huawei separates ISP provinces from regions by ancestry without rewriting IDs', () => {
  const lines = huaweiLineOptions([
    { id: 'Dianxin', name: '已用电信' },
    { id: 'Dianxin_Guangdong', father_id: 'Dianxin_Huanan', name: '电信_广东' },
    { id: 'Guangdong', father_id: 'Huanan', name: '中国大陆_广东' },
    { id: 'Dianxin', father_id: 'ISP', name: '电信' },
    { id: 'Dianxin_Huanan', father_id: 'Dianxin', name: '电信_华南地区' },
    { id: 'Huanan', father_id: 'CN', name: '中国大陆_华南地区' },
    { id: 'CN', father_id: 'REGION', name: '中国大陆' },
    { id: 'custom', name: '广东电信', source: 'custom' },
    { id: 'group', name: '广东', source: 'group' },
    { id: 'unknown', name: '其他线路', father_id: 'missing' },
  ]);
  const options = new Map(lines.map(line => [line.value, line]));
  assert.equal(lines.length, 10);
  assert.equal(options.get('default_view').group, 'default');
  assert.equal(options.get('Dianxin').group, 'isp');
  assert.equal(huaweiLineLabel(options.get('Dianxin_Guangdong')), '运营商 · 电信 / 华南地区 / 广东');
  assert.equal(huaweiLineLabel(options.get('Guangdong')), '地域 · 中国大陆 / 华南地区 / 广东');
  for (const keyword of ['广东电信', '电信广东', '电信_广东', 'dianxin_guangdong']) {
    assert.ok(matchesHuaweiLine(keyword, options.get('Dianxin_Guangdong')));
    assert.equal(matchesHuaweiLine(keyword, options.get('Guangdong')), false);
  }
  assert.equal(huaweiLineLabel(undefined, 'not-loaded'), 'not-loaded');
  for (const id of ['custom', 'group', 'unknown']) assert.equal(options.get(id).group, 'other');
  for (const id of ['Dianxin_Guangdong', 'Guangdong']) {
    assert.equal(huaweiPayload(zone, null, { ...form, record_line_id: options.get(id).value }).record_line_id, id);
  }
});

test('Huawei filters include later pages and reject inconsistent results', async () => {
  const data = Array.from({ length: 201 }, (_, index) => ({ id: String(index), line: index === 200 ? 'Guangdong' : 'Dianxin' }));
  const result = await huaweiRecordsForFilter(async (page, size) => ({
    total: data.length, data: data.slice((page - 1) * size, page * size),
  }));
  assert.equal(result.data.length, 201);
  assert.equal(result.data[200].line, 'Guangdong');
  const calls = [];
  const recovered = await huaweiRecordsForFilter(async (page, size) => {
    calls.push(page);
    return { total: calls.length === 1 ? 200 : 201, data: data.slice((page - 1) * size, page * size) };
  });
  assert.deepEqual(calls, [1, 2, 1, 2, 3]);
  assert.equal(recovered.data[200].line, 'Guangdong');
  assert.equal((await huaweiRecordsForFilter(async () => ({ data: [], total: 0 }))).total, 0);
  await assert.rejects(huaweiRecordsForFilter(async () => ({ data: data.slice(0, 100), total: 200 })), /刷新/);
  await assert.rejects(huaweiRecordsForFilter(async () => ({ data: [], total: 101 })), /刷新/);
});

test('Huawei config only posts keys in JSON and uses the administrator authorization header', async () => {
  const calls = [];
  const api = await load('api', {
    window: { settings: { secure_path: 'panel' } },
    localStorage: { getItem: key => key === 'forest_admin_auth_data' ? 'test-session' : null },
    URLSearchParams,
    fetch: async (url, init) => {
      calls.push({ url, init });
      return { ok: true, status: 200, text: async () => '{"data":true}' };
    },
  });
  await api.apiJsonPost(huaweiDNSPath + '/config/test', { ak: 'test-ak', sk: 'test-sk' });
  await api.apiGet(huaweiDNSPath + '/record/list', { domain_id: zone.id });
  assert.equal(calls[0].url, '/api/v1/panel/dns/huawei/config/test');
  assert.equal(calls[1].url, '/api/v1/panel/dns/huawei/record/list?domain_id=' + zone.id);
  for (const c of calls) assert.equal(c.init.headers.Authorization, 'test-session');
  assert.deepEqual(JSON.parse(calls[0].init.body), { ak: 'test-ak', sk: 'test-sk' });
});
