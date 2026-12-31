import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import { runInNewContext } from 'node:vm';
import { createRequire } from 'node:module';
import ts from 'typescript';

const require = createRequire(import.meta.url);

test('membership mode opens on sending rules and finds paused and fallback rules by search', async () => {
  const { ruleSections, ruleSection, rulePurpose } = await componentModule('AddressModel');
  const send = { r: { enabled: 1 }, s: { Direct: 1, Accounts: 2, Valid: 2, Sources: {} } };
  const back = { r: { enabled: 1 }, s: { Direct: 0, Accounts: 1, Valid: 1, Sources: { 全站分组: 1 } } };
  const paused = { r: { enabled: 0 } };
  const list = [send, back, paused];
  assert.deepEqual(list.filter(ruleSections(list, '', '', '').accepts), [send]);
  assert.deepEqual(list.filter(ruleSections(list, '', '', 'name').accepts), list);
  assert.deepEqual(list.filter(ruleSections(list, '回退', '', '').accepts), [back]);
  assert.equal(ruleSection({ ...send, r: { ...send.r, archived_at: 10 } }), '已归档');
  assert.equal(rulePurpose(back), '全站覆盖');
  assert.equal(rulePurpose({ ...back, s: { ...back.s, Accounts: 0, Valid: 0 } }), '预留范围');
  assert.equal(ruleSection({ ...back, r: { enabled: 1, extra_nodes: ['n'] } }), '其他');
});

test('ordinary groups open first and zero direct selectors stay in the fallback view', async () => {
  const { chooseGroup, ruleSections, ruleNavigation, deliverySummary } = await componentModule('AddressModel');
  const fixed = { id: 2, enabled: 1, fixed_host: 'fixed.example', bindings: [{}] };
  const ordinary = { id: 3, enabled: 1, bindings: [{}] };
  assert.equal(chooseGroup([fixed, ordinary]).id, 3);
  assert.equal(chooseGroup([fixed, ordinary], 2).id, 2);
  const rows = [{ r: { enabled: 1 }, s: { Direct: 0, Sources: { 全站分组: 1 } } }];
  const d = { Enabled: true, Total: 50, Scope: {}, SourceUsers: { 全站分组: 2, 业务分组: 47, 节点原址: 1 } };
  assert.equal(ruleSections(rows, '', '', '').selected, '回退');
  assert.equal(ruleSections(rows, '直发中', '', '').selected, '回退');
  assert.equal(ruleNavigation(ordinary, d, rows).primary, false);
  assert.equal(ruleNavigation(fixed, d, rows).label, '保留规则');
  assert.equal(deliverySummary(d).map(([k,, n]) => k + '=' + n).join(','), '有效订阅=50,业务分组=47,全站分组=2,节点原址=1');
  rows[0].s.Direct = 1;
  assert.equal(ruleNavigation(ordinary, d, rows).primary, true);
  assert.equal(ruleNavigation(ordinary, d, rows).count, 1);
  assert.equal(ruleSections(rows, '回退', '', '').selected, '直发中');
});

test('cross-group inventory defaults to live users and searches retained references too', async () => {
  const { filterEntrances } = await componentModule('AddressModel');
  const rows = [{ Users: 7 }, { Users: 0 }, { Users: 2 }];
  const result = filterEntrances(rows, 'live', '');
  assert.equal(result.live, 2);
  assert.equal(result.reserve, 1);
  assert.equal(result.selected.length, 2);
  assert.equal(filterEntrances(rows, 'reserve', '').selected[0].Users, 0);
  assert.equal(filterEntrances(rows, 'live', 'domain').selected.length, 3);
});

test('the business subtotal explains the two ways people reach a business group', async () => {
  const { businessBreakdown } = await componentModule('AddressModel');
  const d = { Scope: { Assigned: 1010, Overridden: 20 }, SourceUsers: { 业务分组: 1028, 全站分组: 100 } };
  assert.equal(businessBreakdown(d), '业务分组的 1,028 人中，1,010 人跟随成员归属，另 18 人按原入口匹配。');
  assert.equal(businessBreakdown({ ...d, PathMode: true, Conditional: 18 }), '业务分组共 1,028 人，其中 1,010 人按成员归属下发，18 人按节点条件匹配现有分组。');
  assert.equal(businessBreakdown({ ...d, PathMode: true }), '');
  assert.equal(businessBreakdown({ ...d, Scope: undefined }), '');
  assert.equal(businessBreakdown({ ...d, SourceUsers: undefined }), '');
  assert.equal(businessBreakdown({ ...d, SourceUsers: { 业务分组: 1010 } }), '');
  assert.equal(businessBreakdown({ ...d, Scope: { Assigned: 1029 } }), '');
});

test('fallback counts and drill-down exclude mixed direct rules, hidden users and extra nodes', async () => {
  const { fallbackBreakdown } = await componentModule('AddressModel');
  const row = (id, Accounts, Valid, Direct = 0) => ({
    r: { id, enabled: 1 },
    s: { Accounts, Valid, Direct, Sources: {} },
  });
  const hidden = row(7, 1, 1);
  hidden.s.Sources['无可见节点'] = 1;
  const extra = row(8, 1, 1);
  extra.r.extra_nodes = ['example'];
  const rows = [
    row(1, 3, 2),
    row(2, 2, 1),
    row(3, 3, 0),
    row(4, 0, 0),
    row(5, 8, 8, 3),
    { r: { enabled: 0 } },
    hidden,
    extra,
    { r: { enabled: 1, archived_at: 1 } },
  ];
  const stats = fallbackBreakdown(rows);
  assert.equal(stats.valid, 3);
  assert.equal(stats.accounts, 8);
  assert.equal(stats.rules, '1,2');
  assert.equal(stats.labels, '2 条有有效用户，1 条仅有无效订阅，1 条暂无匹配账号');
  assert.equal(fallbackBreakdown([rows[3]]).labels, '1 条暂无匹配账号');
});

test('a shared endpoint never sends the operator to an arbitrary allocation', async () => {
  const { entryAction } = await componentModule('AddressModel');
  const single = {
    Total: 17,
    Direct: 0,
    groups: [['319', 17]],
    sources: [['业务分组', 17]],
    directRules: [],
  };
  assert.equal(entryAction(single, false).group, 319);
  assert.equal(entryAction(single, true).group, undefined);
  assert.equal(
    entryAction(
      {
        ...single,
        groups: [
          ['319', 15],
          ['14', 2],
        ],
      },
      false,
    ).label,
    '详情',
  );
  assert.equal(
    entryAction({ ...single, groups: [], Direct: 17, directRules: [['4297', 17]] }, false).rule,
    4297,
  );
});

test('number lookup separates current allocation, member source and group root', async () => {
  const { allocationReasons } = await componentModule('EntryOperations', {
    './AddressModel': { nfmt: String },
  });
  const g = { ID: 41, Root: 311, Roots: { 311: 2, 407: 7 }, Scope: 'business' };
  assert.deepEqual([...allocationReasons(g, 41)], ['分配编号']);
  assert.deepEqual([...allocationReasons(g, 311)], ['成员来源 2 人', '现组归属']);
  assert.deepEqual([...allocationReasons(g, 407)], ['成员来源 7 人']);
  assert.deepEqual([...allocationReasons(g, 4)], []);
  assert.deepEqual([...allocationReasons({ ...g, Scope: 'global' }, 407)], []);
});

test('same-host issue rows identify the exact allocation and retain missing IDs', async () => {
  const { allocationLabel } = await componentModule('EntryOperations');
  const first = { ID: 92, Name: '稳定组', Host: 'same.test' };
  const second = { ID: 474, Name: '老实人', Host: 'same.test' };
  assert.equal(allocationLabel(92, first), '#92 · 稳定组');
  assert.equal(allocationLabel(474, second), '#474 · 老实人');
  assert.equal(allocationLabel(9), '#9');
  assert.equal(allocationLabel(92, second), '#92');
  assert.equal(allocationLabel(0), '');
});

test('entry commands keep batch, whole, maintenance and incident scopes separate', async () => {
  const { entryCommand } = await componentModule('EntryOperations');
  const cmd = (action) => entryCommand({ action, group: 42 }, 9, 2, 311, 3, ' review ', true);
  const batch = cmd('batch');
  assert.equal(batch.Root, 311);
  assert.equal(batch.Address, 9);
  assert.equal(batch.Pool, 2);
  assert.equal(batch.Partial, false);
  const whole = cmd('whole');
  assert.equal(whole.Address, 0);
  assert.equal(whole.Root, 0);
  assert.equal(whole.Hours, 0);
  assert.equal(cmd('maintain').Hours, 3);
  assert.equal(cmd('return').Pool, 0);
  const restore = entryCommand({ action: 'restore', group: 42, event: 241 }, 9, 2, 311, 3, ' review ', true);
  assert.deepEqual(JSON.parse(JSON.stringify(restore)), {
    Action: 'restore',
    Group: 42,
    Event: 241,
    Address: 0,
    Root: 0,
    Pool: 0,
    Hours: 0,
    Note: 'review',
    Partial: true,
  });
});

// Keep these tests independent of a live admin backend. Render JSX elements with
// the real JSX runtime and stub only the form, state and network interfaces.
async function componentModule(name, stubs = {}) {
  const source = await readFile(
    new URL('../src/pages/' + name + (name === 'AddressModel' ? '.ts' : '.tsx'), import.meta.url),
    'utf8',
  );
  const js = ts.transpileModule(source, {
    compilerOptions: {
      target: ts.ScriptTarget.ES2020,
      module: ts.ModuleKind.CommonJS,
      jsx: ts.JsxEmit.ReactJSX,
    },
  }).outputText;
  const exports = {};
  runInNewContext(js, {
    exports,
    URLSearchParams,
    require: (id) => {
      if (id in stubs) return stubs[id];
      if (['react', 'react/jsx-runtime', 'antd'].includes(id)) return require(id);
      return {};
    },
  });
  return exports;
}

test('the single-rule editor actually renders a review, and cancel retains the editor', async () => {
  const antd = require('antd');
  let pending;
  let closeCount = 0;
  const values = {
    name: ' Draft ',
    host: ' unit.example ',
    enabled: true,
    match_user_ids: ['21'],
    sort: 1,
  };
  const ui = await componentModule('AddressChange', {
    react: {
      useState: () => [
        pending,
        (value) => {
          pending = value;
        },
      ],
    },
    antd: {
      ...antd,
      Form: Object.assign(() => null, {
        Item: antd.Form.Item,
        useForm: () => [{ validateFields: async () => values }],
      }),
    },
    './AddressPicker': { UserEmailSelect: () => null, splitList: (x) => x || [], splitLines: (x) => x || [] },
    '../lib/api': { apiPost: () => assert.fail('the editor must not save before review') },
  });
  for (const rule of [undefined, { id: 11, enabled: 1, host: 'old.example' }]) {
    const render = () =>
      ui.RuleEditor({
        group: { id: 3, name: 'Example', revision: 'rev' },
        rule,
        canPreview: true,
        changed: () => assert.fail('unexpected save'),
        close: () => {
          closeCount++;
        },
      });
    const review = () =>
      require('react')
        .Children.toArray(render().props.children)
        .find((el) => el.type === ui.Review);
    assert.equal(review(), undefined);
    await render().props.extra.props.onClick();
    assert.ok(review(), 'the review modal must be mounted after clicking 核对变更');
    const { action, canPreview, close } = review().props;
    assert.equal(action.group, 3);
    assert.equal(action.rule, rule?.id || 0);
    assert.equal(action.revision, 'rev');
    assert.equal(action.value.host, 'unit.example');
    assert.equal(action.value.enabled, 1);
    assert.equal(canPreview, true);
    close();
    assert.equal(review(), undefined);
    assert.equal(closeCount, 0);
  }
});

test('rule state distinguishes no match, hidden node, override and archive', async () => {
  const { status } = await componentModule('AddressShared');
  const rule = { enabled: 1 };
  const stats = { Accounts: 3, Valid: 2, Direct: 0, Sources: { 业务分组: 2 } };
  assert.equal(status(rule, stats), '全部覆盖');
  assert.equal(status(rule, { ...stats, Direct: 1 }), '部分直发');
  assert.equal(status(rule, { ...stats, Direct: 2 }), '全部直发');
  assert.equal(status(rule, { ...stats, Accounts: 0, Valid: 0 }), '无匹配用户');
  assert.equal(status(rule, { ...stats, Valid: 0 }), '无有效用户');
  assert.equal(status(rule, { ...stats, Sources: { 无可见节点: 2 } }), '无可见节点');
  assert.equal(status(rule, { ...stats, Sources: { 无可见节点: 1, 业务分组: 1 } }), '部分无可见节点');
  assert.equal(status({ enabled: 0, archived_at: 1 }), '已归档');
  assert.equal(status({ enabled: 0 }), '规则已停用');
  assert.equal(status(rule), '地址组已停用');
});

test('daily checks separate missing probes and retained configuration from failures', async () => {
  const { checkCategory } = await componentModule('AddressModel');
  for (const key of ['异常', '无可见节点']) assert.equal(checkCategory(key), '下发异常');
  for (const key of ['已删除', '未监控', '数据不足']) assert.equal(checkCategory(key), '监控缺失');
  for (const key of ['全部覆盖', '恢复依赖', '优先级重叠', '可审查归档', '未命中'])
    assert.equal(checkCategory(key), '配置检查');
});

test('each rule has one destination category even if it also has blockers or no history', async () => {
  const { ruleKind, ruleFacts, collapseRules, matchesRule } = await componentModule('AddressModel');
  const r = { id: 44, name: 'Plan', host: 'origin.example', enabled: 1, match_user_id_ranges: ['1-100'] };
  const s = {
    Accounts: 30,
    Valid: 22,
    Direct: 1,
    Overlap: [12],
    Sources: { 直接下发: 1, 业务分组: 21 },
    Dependencies: { 8: 21 },
    Destinations: { 'final.example': 21, 'origin.example': 1 },
  };
  assert.equal(ruleKind(r, s, true), '有直发');
  assert.equal(ruleKind(r, { ...s, Direct: 0, Sources: { 业务分组: 22 } }, true), '已覆盖');
  assert.equal(ruleKind(r, { ...s, Direct: 0, Valid: 0 }, true), '无有效用户');
  assert.equal(ruleKind(r, { ...s, Direct: 0, Sources: { 无可见节点: 22 } }, true), '无可见节点');
  assert.equal(ruleKind(r, { ...s, Direct: 0, Sources: { 额外节点: 10 } }, true), '额外节点');
  assert.equal(ruleKind(r, undefined, false), '组已停用');
  assert.equal(ruleKind(r, undefined, true), '未统计');
  assert.equal(ruleKind({ ...r, enabled: 0 }, undefined, true), '已停用');
  assert.equal(ruleKind({ ...r, enabled: 0, archived_at: 123 }, undefined, true), '已归档');
  const group = { rules: [{ ...r, id: 441, enabled: 0 }, r, { ...r, id: 55 }] };
  const data = {
    Enabled: true,
    Rules: { 44: s, 55: { ...s, Direct: 0 } },
    Recovery: { 'origin.example': [8, 9] },
    Usage: {},
    Health: { 'final.example': '数据不足', 'origin.example': '已删除' },
  };
  const facts = collapseRules(ruleFacts(group, data)).map((x) => x.part);
  assert.equal(facts.map((x) => x.r.id).join(','), '44,55,441');
  assert.equal(facts[0].deps, 2);
  assert.ok(facts[0].checks.includes('监控不全'));
  assert.ok(!facts[0].checks.includes('探针异常'));
  assert.ok(facts[1].checks.includes('零直发'));
  assert.ok(!facts[2].checks.includes('零直发'));
  assert.equal(matchesRule(facts[0], ' FINAL.Example '), true);
  assert.equal(matchesRule(facts[0], '#44'), true);
  assert.equal(matchesRule(facts[2], '#44'), false);
  assert.equal(matchesRule(facts[0], '1-100'), true);
});

test('the default view only lists delivered hosts and uses the report total rather than adding sources', async () => {
  const { hostFacts } = await componentModule('AddressModel');
  const counts = { Total: 2, Direct: 1, Covered: 2 };
  const facts = hostFacts({
    Hosts: { 'empty.example': { Total: 0 }, b: counts, c: { Total: 15, Direct: 0, Covered: 0 } },
    Origins: {
      b: { Groups: { 12: 2 }, Sources: { 业务分组: 2, 直接下发: 1 }, DirectRules: { 4: 1 }, Unmatched: 0 },
    },
    Health: { b: '已删除', c: '数据不足' },
  });
  assert.equal(facts.map((x) => x.host).join(','), 'c,b');
  assert.equal(facts[1].Total, 2);
  assert.equal(facts[1].health, '监控已删除');
  assert.equal(facts[1].sources[0].join(','), '业务分组,2');
  assert.equal(facts[1].directRules[0].join(','), '4,1');
  assert.equal(facts[1].groups[0].join(','), '12,2');
  assert.equal(facts[1].unmatched, 0);
});
test('group selection persists through list updates and chooses an enabled group if the selection disappears', async () => {
  const { chooseGroup } = await componentModule('AddressModel');
  const groups = [
    { id: 1, enabled: 0 },
    { id: 2, enabled: 1 },
  ];
  assert.equal(chooseGroup(groups).id, 2);
  assert.equal(chooseGroup(groups, 1).id, 1);
  assert.equal(chooseGroup(groups, 6).id, 2);
  assert.equal(chooseGroup(groups.slice(0, 1)).id, 1);
  assert.equal(chooseGroup([]), undefined);
});
test('the entry details open users for the clicked source and the selected host together', async () => {
  const model = await componentModule('AddressModel');
  const ui = await componentModule('AddressDetails', {
    './AddressModel': model,
    './AddressShared': { link: () => null },
    './AddressLists': { Health: () => null },
    '@ant-design/icons': require('@ant-design/icons'),
  });
  const rows = model.hostFacts({
    Hosts: { example: { Total: 7, Direct: 1, Covered: 6 } },
    Health: {},
    Origins: {
      example: {
        Sources: { 全站分组: 6, 直接下发: 1 },
        DirectRules: { 44: 1 },
        Groups: { 22: 6 },
        Unmatched: 0,
      },
    },
  });
  let query;
  const root = ui.EntryDetail({
    d: { Roles: {} },
    row: rows[0],
    rows: [],
    close: () => {},
    inspect: (q) => {
      query = q;
    },
  });
  function flatten(el) {
    if (!el || typeof el !== 'object') return [];
    if (Array.isArray(el)) return el.flatMap(flatten);
    return [el, ...flatten(el.props?.children)];
  }
  const link = flatten(root).find((el) => el.type === 'button' && el.key === '全站分组');
  assert.ok(link);
  link.props.onClick();
  assert.equal(query.host, 'example');
  assert.equal(query.filter, '全站分组');
});

test('only same-address rules with the same state fold together, with unique destinations and exact member scopes', async () => {
  const { ruleFacts, collapseRules, shortScope, matchesRule } = await componentModule('AddressModel');
  const base = { host: 'a.example', enabled: 1 };
  const rules = [
    { ...base, id: 1, match_user_id_ranges: ['1-10'] },
    { ...base, id: 2, match_user_ids: ['12', '19'] },
    { ...base, id: 3 },
    { ...base, id: 4, enabled: 0 },
    { ...base, id: 5, extra_nodes: ['sample'] },
    { ...base, id: 6, host: '' },
  ];
  const stats = { Accounts: 2, Valid: 2, Direct: 0, Destinations: { z: 1, y: 1 }, Sources: { 业务分组: 2 } };
  const facts = ruleFacts(
    { rules },
    {
      Enabled: true,
      Rules: {
        1: stats,
        2: { ...stats, Valid: 3, Destinations: { z: 2, x: 1 } },
        3: { ...stats, Direct: 1 },
        5: stats,
        6: stats,
      },
      Health: {},
      Usage: {},
      Recovery: {},
    },
  );
  const items = collapseRules(facts);
  assert.equal(items.length, 5);
  const group = items.find((x) => x.group);
  assert.equal(group.group.length, 2);
  assert.equal(group.children[0].part.r.id, 1);
  assert.equal(group.children[1].part.r.id, 2);
  assert.equal(group.valid, 5);
  assert.equal(group.direct, 0);
  assert.equal(group.destinations, 3);
  assert.equal(group.scope.rules, '1,2');
  assert.equal(shortScope(rules[0]), 'ID 1-10');
  assert.equal(shortScope(rules[1]), '指定 2 人');
  assert.equal(collapseRules(facts.filter((f) => matchesRule(f, '#2')))[0].scope.rule, 2);
  assert.equal(rules.length, 6);
});

test('aggregate totals order the list, but expanding shows the original configuration order', async () => {
  const { ruleFacts, collapseRules } = await componentModule('AddressModel');
  const rules = [
    { ID: 5, n: 2, h: 'shared' },
    { ID: 3, n: 5, h: 'single' },
    { ID: 1, n: 4, h: 'shared' },
  ];
  const config = rules.map(({ ID, h }) => ({ id: ID, enabled: 1, host: h }));
  const data = {
    Enabled: true,
    Usage: {},
    Health: {},
    Recovery: {},
    Rules: Object.fromEntries(
      rules.map(({ ID, n }) => [
        ID,
        { Accounts: n, Valid: n, Direct: 0, Sources: { 业务分组: n }, Destinations: { x: n } },
      ]),
    ),
  };
  const list = collapseRules(ruleFacts({ rules: config }, data));
  assert.equal(list.map((x) => x.valid).join(','), '6,5');
  assert.equal(list[0].children.map((x) => x.part.r.id).join(','), '5,1');
});

test('incident chaining, partial restore and monitor revalidation only travel with their own actions', async () => {
  const { entryCommand } = await componentModule('EntryOperations');
  for (const action of ['batch', 'whole', 'maintain', 'return', 'keep', 'mark', 'restore', 'dismiss']) {
    const cmd = entryCommand({ action, group: 19 }, 4, 7, 311, 2, ' note ', true, true, true);
    assert.equal(cmd.Chain, action === 'mark' ? true : undefined);
    assert.equal(cmd.Rebind, action === 'return' ? true : undefined);
    assert.equal(cmd.Partial, action === 'restore');
  }
});

test('both permanent and temporary addresses still find an allocation during maintenance', async () => {
  const { matchesAllocation } = await componentModule('EntryOperations', {
    './AddressModel': { nfmt: String },
  });
  const g = {
    ID: 3,
    Host: 'relay.example',
    Usual: 'USUAL.example',
    Scope: 'business',
    Root: 311,
    Roots: { 500: 7 },
  };
  for (const host of ['relay.example', 'usual.example']) assert.equal(matchesAllocation(g, host, 0), true);
  for (const n of [3, 311, 500]) assert.equal(matchesAllocation(g, '#' + n, n), true);
  assert.equal(matchesAllocation(g, '#31', 31), false);
  assert.equal(matchesAllocation(g, 'elsewhere', 0), false);
});

function viewText(element) {
  if (element == null || typeof element === 'boolean') return '';
  if (Array.isArray(element)) return element.map(viewText).join('');
  if (typeof element !== 'object') return String(element);
  return viewText(element.props?.children);
}

test('change history handles no entries and keeps partial delivery, drift and prior records distinct', async () => {
  const { Checks } = await componentModule('EntryOperations', {
    './AddressModel': { nfmt: String },
    './AddressShared': { fmt: String },
  });
  for (const items of [null, []]) assert.equal(Checks({ items }).props.description, '暂无变更');
  const item = {
    ID: 3,
    Action: 'return',
    At: 1,
    Expected: 8,
    Match: 7,
    Responded: 2,
    Partial: 3,
    Waiting: 2,
    Drift: 1,
    Differences: { 最终入口变化: 1 },
    Superseded: 5,
  };
  const output = viewText(Checks({ items: [item] }));
  for (const phrase of [
    '预计一致 7/8',
    '全部写出 2',
    '部分写出 3',
    '待确认 2',
    '偏差 1',
    '最终入口变化 · 1 人',
    '5 人已有后续变更',
  ])
    assert.ok(output.includes(phrase), phrase);
  assert.match(viewText(Checks({ items: [{ ...item, Legacy: true }] })), /旧记录缺少节点版本/);
});

test('entry links reject unsafe or ambiguous ids and leave host filters on the originating group', async () => {
  const { addressTarget } = await componentModule('AddressModel');
  const input = '/server/address?address=3&allocation=520&host=one.example';
  const found = addressTarget(input);
  assert.equal(found.address, 3);
  assert.equal(found.allocation, 520);
  assert.equal(found.host, 'one.example');
  for (const term of ['address=0', 'allocation=-2', 'address=3&address=4', 'allocation=1e4', 'address=9007199254740993','host=one&host=other','host=one%00','allocation=5?address=4']) {
    assert.equal(addressTarget('/server/address?' + term).invalid, true);
  }
  const { link } = await componentModule('AddressShared');
  assert.equal(link(520, undefined, 3).props.href, '#/server/address?address=3&allocation=520');
  assert.equal(link(520, undefined, 3, true).type, 'span');
});

test('exact ID and range search handles interior IDs without partial string matches', async () => {
  const { matchesRule } = await componentModule('AddressModel');
  const item = { r: { id: 41, match_user_ids: ['9146'], match_user_id_ranges: ['150-220','9007199254740994-9007199254740998'] }, hosts: [] };
  for (const q of ['150','170','220','9146','#41','9007199254740997']) assert.ok(matchesRule(item,q),q);
  for (const q of ['15','914','149','221','9007199254740993']) assert.equal(matchesRule(item,q),false,q);
});

test('same address and different rules use their own recovery links and protected warnings', async () => {
  const { ruleFacts, rulePurpose, fallbackBreakdown, collapseRules } = await componentModule('AddressModel');
  const data = {
    Enabled: true, Usage: {}, Health: {}, Recovery: { shared: [93] }, RuleRecovery: { 1: [93] },
    Rules: { 1: { Accounts: 0, Valid: 0, Direct: 0, Sources: {}, Destinations: {} },
      2: { Accounts: 0, Valid: 0, Direct: 0, Sources: {}, Protected: true, Destinations: {} } },
  };
  const facts = ruleFacts({ rules: [1,2].map(id => ({ id, host: 'shared', enabled: 1 })) }, data);
  assert.equal(facts[0].deps,1);
  assert.equal(facts[1].deps,0);
  assert.equal(rulePurpose(facts[1]),'保留回退');
  assert.ok(!facts[1].checks.includes('无匹配用户'));
  assert.match(fallbackBreakdown(facts).labels,/1 条保留回退配置/);
  assert.equal(collapseRules([facts[1]])[0].protected,true);
});

test('group member counts drill into one host and one assignment, even in read-only preview', async () => {
  const model = await componentModule('AddressModel');
  const ui = await componentModule('AddressDetails', { './AddressModel': model, './AddressShared': { link: () => null },
    './AddressLists': { Health: () => null }, '@ant-design/icons': require('@ant-design/icons') });
  const row = model.hostFacts({
    Hosts: { shared: { Total: 9, Direct: 0, Covered: 9 } }, Health: {},
    Origins: { shared: { Groups: { 92: 6, 474: 3 }, Sources: { 业务分组: 9 } } },
  })[0];
  let scope;
  const tree = ui.EntryDetail({ address: 3, d:{ Preview:true, Roles:{} }, row, rows:[], close: () => {}, inspect: s => {scope=s;} });
  function flatten(el) {
    if (!el || typeof el !== 'object') return [];
    if (Array.isArray(el)) return el.flatMap(flatten);
    return [el,...flatten(el.props?.children)];
  }
  const nodes = flatten(tree);
  const btn = nodes.find(n=>n.props?.['aria-label']?.includes('#474'));
  assert.ok(btn);
  btn.props.onClick();
  assert.equal(scope.host, 'shared');
  assert.equal(scope.allocation,474);
  assert.equal(scope.filter,'分组覆盖');
  assert.ok(!viewText(tree).includes('管理分组'));
});

test('address deletion uses the server decision, stale revisions and blocked changes cannot be confirmed', async () => {
  const cases = [];
  let revision = 'v1';
  const { confirmChange } = await componentModule('AddressShared', {
    '../lib/api': { apiPost: async (_path, payload) => {
      cases.push(payload);
      return { data: { Revision: revision, Blocked: ['保留成员归属'], Changes: [{}] } };
    } },
    antd: { Modal: { confirm: (m) => { assert.equal(m.okButtonProps.disabled,true); m.onOk(); } } },
  });
  const group = { id: 3, revision:'v1', enabled:1 };
  assert.equal(await confirmChange(group,'删除'),false);
  assert.equal(cases[0].mode,'inspect');
  assert.equal(cases[0].operation,'deleteGroup');
  revision='v2';
  await assert.rejects(confirmChange(group,'停用'),/配置已变化/);
});

test('member edits compare distinct IDs and are independent of roster order', async () => {
  const { memberDelta } = await componentModule('DispatchInvestigationPanel');
  const delta = memberDelta(['11','13','14'],['13','12','11','12']);
  assert.equal(delta.added.join(','),'12');
  assert.equal(delta.removed.join(','),'14');
  const same = memberDelta(['11','12'],['12','11']);
  assert.equal(same.added.length + same.removed.length,0);
});

test('zero-delivery removal uses explicit site-wide eligibility and the filtered set across pages', async () => {
  const { allocationFilter, allocationStatus, entryCommand, removalTargets, matchesRemoval } = await componentModule('EntryOperations');
  const mixed = [
    { ID: 2726, Current: 0, Effective: 3878, Removable: true },
    { ID: 522, Effective: 0, Roster: 9, Fixed: [{ Address: 2, Count: 4 }], Removable: true },
    { ID: 46, Effective: 0, Roster: 0, Protected: true, Removable: true },
    { ID: 52, Effective: 0, Roster: 0, Removable: true, RemovalBlock: '接收组' },
    { ID: 21, Effective: 0, Roster: 0, Removable: true },
    { ID: 23, Effective: 0, Empty: true },
    { ID: 13, Current: 0, Removable: true },
  ];
  for (const [key, n] of [['live', 1], ['zero', 5], ['all', 7]]) {
    assert.equal(mixed.filter(g => allocationFilter(g, key)).length, n);
  }
  assert.match(allocationStatus(mixed[1]), /统一入口/);
  assert.match(allocationStatus(mixed[2]), /保护/);
  assert.equal(removalTargets([...mixed, mixed[2]]).join(','), '21,46,522');
  assert.equal(removalTargets(mixed.slice(0,2)).join(','), '522');
  const targets = removalTargets(mixed);
  const c = entryCommand({ action: 'deleteUnused', group: 21, targets, event: 8 }, 2, 3, 5, 1, 'x', true, true, true);
  assert.equal(c.Group, 21);
  assert.equal(c.Targets.join(','), '21,46,522');
  assert.equal(c.Address + c.Pool + c.Root + c.Event + c.Hours, 0);
  assert.equal(c.Note, '');
  assert.equal(c.Partial, false);
  assert.equal(c.Chain, undefined);
  assert.equal(c.Rebind, undefined);
  assert.equal(matchesRemoval(targets, c), false);
  for (const groups of [[], [21], [21,22,522], [21,46,522,523]]) {
    assert.equal(matchesRemoval(targets, { ...c, Removal: { Groups: groups } }), false);
  }
  assert.equal(matchesRemoval(targets, { ...c, Removal: { Groups: targets } }), true);
  assert.equal(entryCommand({ action: 'whole', group: 21, targets }, 0, 1, 0, 0, '', false).Targets, undefined);
});

test('release selects only explicitly requested IDs from the chosen roster', async () => {
  const { parseReleaseSelection } = await componentModule('DispatchInvestigationPanel');
  assert.equal(parseReleaseSelection('', ['11', '12']).ids.length, 0);
  const selected = parseReleaseSelection('11 11，12\n13', ['11', '12']);
  assert.equal(selected.ids.join(','), '11,12,13');
  assert.equal(selected.invalid, 1);
  assert.equal(parseReleaseSelection('12', ['12']).invalid, 0);
});

test('a cross-group search distinguishes the origin, the current allocation and the whole entrance', async () => {
  const { entryNumberSources } = await componentModule('AddressOverview');
  const row = { Groups: [2], Owners: [{ Group: 2, Rule: 91 }], Links: [
    { Group: 520, Root: 92 }, { Group: 520, Root: 92 }, { Group: 522, Root: 522 },
  ] };
  const label = n => entryNumberSources(row, n).join(',');
  assert.equal(label('#2'), '地址组 #2');
  assert.equal(label('#91'), '规则 #91');
  assert.equal(label('#92'), '原始组 #92');
  assert.equal(label('#520'), '分配 #520');
  assert.equal(label('#522'), '分配 #522');
  row.Links[2].Kind = '原入口';
  assert.equal(label('#522'), '分配 #522（原入口）');
  row.Links.push({ Group: 522, Root: 522, Kind: '业务' }, { Group: 522, Root: 522, Kind: '原入口' });
  assert.equal(label('#522'), '分配 #522（原入口、业务）');
  for (const n of ['#52', '#0002', '#-2', '#0', '92', 'a2']) assert.equal(label(n), '');
  row.Owners.push({ Group: 92, Rule: 92 });
  assert.equal(label('#92'), '地址组 #92,规则 #92,原始组 #92');
});

test('the automatic-processing drawer does not show disabled switches, zero groups or a blank history while loading', async () => {
  const antd = require('antd');
  const { default: Panel } = await componentModule('DispatchInvestigationPanel', {
    react: { useState: initial => [initial, () => {}], useEffect: () => {}, useRef: current => ({ current }) },
    antd: { ...antd, Form: { ...antd.Form, useForm: () => [{}], useWatch: () => undefined } },
  });
  function visibleText(n) {
    if (n == null || typeof n === 'boolean') return '';
    if (Array.isArray(n)) return n.map(visibleText).join('');
    if (typeof n !== 'object') return String(n);
    if (n.props?.hidden || n.props?.open === false) return '';
    return visibleText(n.props?.children);
  }
  const history = visibleText(Panel({}));
  assert.match(history, /正在读取自动处理设置与历史/);
  assert.doesNotMatch(history, /已关闭|0 个启用分组|暂无记录|0 条记录|历史记录/);
  const detail = visibleText(Panel({ allocation: 520 }));
  assert.match(detail, /正在读取分配/);
  assert.doesNotMatch(detail, /历史记录|不存在|已关闭/);
});

test('automatic processing separates loading, policy, stage limits and pending history', async () => {
  const { promotionSummary } = await componentModule('DispatchInvestigationPanel');
  const active = { enabled: true, lifecycle_enabled: true };
  assert.equal(promotionSummary(), '');
  assert.match(promotionSummary({ ...active, enabled: false }), /总开关已关闭/);
  assert.match(promotionSummary({ ...active, lifecycle_enabled: false }), /稳定与老实人已关闭/);
  assert.match(promotionSummary(active, true), /历史记录待核对/);
  assert.match(promotionSummary({ ...active, promotion_observation_only: true }), /仅未冻结的普通观察组/);
  assert.match(promotionSummary({ ...active, promotion_observation_only: true, promotion_paused: true }), /自动晋级已暂停/);
  assert.match(promotionSummary(active), /可继续晋级/);
});

test('a frozen ordinary roster with a stable-sounding name cannot bypass its configured promotion scope', async () => {
  const { allocationPolicy } = await componentModule('DispatchInvestigationPanel');
  const ordinary = { name: '3天稳定', policy: 'smart', kind: 'observation', lifecycle_role: 'ordinary', roster_frozen: true };
  const mode = { enabled: true, lifecycle_enabled: true, promotion_observation_only: true };
  const explain = (g, flags = mode) => allocationPolicy({ ...ordinary, ...g }, flags);
  assert.match(explain({}), /名单已冻结.*不自动晋级/);
  assert.match(explain({ lifecycle_role: 'stable' }), /稳定组保留当前阶段/);
  assert.match(explain({ lifecycle_role: 'whitelist' }), /已在老实人阶段/);
  assert.match(explain({ roster_frozen: false, kind: 'candidate' }), /不在当前/);
  assert.match(explain({ roster_frozen: false }), /个人拉取记录/);
  assert.match(explain({ manual_only: true, route_scope: 'global', policy: 'fixed' }), /手动反馈.*仅人工维护.*故障自动细分和人工触发.*不自动接收或晋级.*移出后不自动恢复/);
  assert.match(explain({ manual_only: true, route_scope: 'global', policy: 'fixed', roster_frozen: false }), /保留原业务归属/);
  assert.doesNotMatch(explain({ manual_only: true, route_scope: 'global', policy: 'fixed', kind: 'confirmed' }), /手动反馈/);
  assert.match(explain({}, { ...mode, promotion_paused: true }), /自动晋级已暂停/);
  assert.match(explain({ lifecycle_role: 'stable' }, { ...mode, promotion_observation_only: false }), /还需核对/);
});

test('manual roster confirmation describes only the changes being saved', async () => {
  const { feedbackImpact } = await componentModule('DispatchInvestigationPanel');
  assert.equal(feedbackImpact(0, 0), '');
  assert.match(feedbackImpact(1, 0), /退出原业务分组.*人工维护.*不参与自动接收/);
  assert.doesNotMatch(feedbackImpact(1, 0), /移出后/);
  assert.match(feedbackImpact(0, 2), /移出后不恢复原业务分组.*直发规则.*节点默认/);
  assert.doesNotMatch(feedbackImpact(0, 2), /加入后/);
  assert.match(feedbackImpact(1, 2), /加入后.*移出后不恢复/);
});

test('drafts survive background refresh and stale revisions cannot silently replace settings', async () => {
  const { settingsSync, settingsChanged } = await componentModule('DispatchInvestigationPanel');
  const current = { enabled: true, lifecycle_enabled: true, scope: 'all', global_max: 6, revision: 6 };
  assert.equal(settingsChanged(current, { ...current, revision: 7 }), false);
  for (const value of [{ enabled: false }, { scope: 'multi_range' }, { lifecycle_enabled: false }, { global_max: 2 }, { entry_window_minutes: 4 }, { global_window_minutes: 8 }])
    assert.equal(settingsChanged(current, { ...current, ...value }), true);
  assert.equal(settingsSync(false, 0, 12), 'apply');
  assert.equal(settingsSync(false, 12, 14), 'apply');
  assert.equal(settingsSync(true, 12, 12), 'preserve');
  assert.equal(settingsSync(true, 12, 14), 'conflict');
});

test('the settings review mirrors server timer resets and ignores quota-only edits', async () => {
  const { settingsImpact } = await componentModule('DispatchInvestigationPanel');
  const settings = { enabled: true, scope: 'all', lifecycle_enabled: true, global_max: 3 };
  const impact = x => settingsImpact(settings, { ...settings, ...x });
  assert.equal(impact({ global_max: 1 }).length, 0);
  assert.equal(impact({ lifecycle_enabled: false }).length, 0);
  assert.match(impact({ scope: 'multi_range' })[0], /重置全部启用分组/);
  assert.match(impact({ enabled: false })[0], /观察计时/);
  assert.equal(settingsImpact({ ...settings, enabled: false }, settings).length, 2);
  assert.match(settingsImpact({ ...settings, lifecycle_enabled: false }, settings)[0], /观察起点/);
});

test('cross-group ID matches cover bindings, configurations and roots without prefix matches', async () => {
  const { matchesEntryNumber } = await componentModule('AddressOverview');
  const row = { Groups: [2], Origins: [{ Group: 3 }], Owners: [{ Group: 4, Rule: 5100 }], Links: [{ Group: 520, Root: 92 }] };
  for (const n of [2,3,4,5100,520,92]) assert.equal(matchesEntryNumber(row, '#' + n), true);
  for (const n of [5,51,52,9]) assert.equal(matchesEntryNumber(row, '#' + n), false);
});

test('only manual feedback with a current capability report exposes the split controls', async () => {
  const { investigationActions, feedbackTriggerText } = await componentModule('DispatchInvestigationPanel');
  const g = { route_scope:'global', lifecycle_role:'ordinary', kind:'observation', manual_only:true,
    roster_frozen:true, policy:'fixed', valid_subscription_count:8, user_ids:['1','2'] };
  const split = { preview:'checked', can_trigger:true, can_confirm:false, available:3, required:2, port:443, reason:'' };
  const f = { ...g, feedback_split:split };
  assert.equal(investigationActions(g, true).visible, false);
  assert.equal(investigationActions(f, true).trigger, true);
  assert.equal(investigationActions({ ...f, feedback_split:{ ...split, preview:'' } }, true).trigger, false);
  assert.equal(investigationActions(f, true).confirm, false);
  assert.equal(investigationActions(f, false).trigger, false);
  assert.equal(investigationActions({ ...f, valid_subscription_count:0 }, true).trigger, false);
  assert.equal(investigationActions({ ...f, kind:'confirmed' }, true).visible, false);
  assert.equal(investigationActions({ ...f, route_scope:'business' }, true).visible, false);
  assert.equal(investigationActions({ ...f, ordinary_entry:{} }, true).visible, false);
  assert.equal(investigationActions({ ...f, feedback_split:{ ...split, can_trigger:false, can_confirm:true } }, true).confirm, true);
  assert.equal(investigationActions({ ...f, feedback_split:{ ...split, can_trigger:false, can_confirm:true } }, true).trigger, false);
  assert.match(feedbackTriggerText(f), /8 人.*2 个手动反馈组.*人工维护.*可继续细分.*留在原组.*改变/);
  assert.match(feedbackTriggerText({ ...f, feedback_split:{ ...split, required:1 } }), /不新增分组/);
  assert.match(feedbackTriggerText({ ...f, feedback_split:{ ...split, whole:true } }), /记录不完整.*仅整组换址/);
  assert.doesNotMatch(feedbackTriggerText(f), /实锤/);
  assert.equal(investigationActions({ ...g, manual_only:false, policy:'smart' }, true).trigger, true);
});

test('feedback confirmation identifies the retained branch and distinguishes replacing a single entrance', async () => {
  const { feedbackBranchLines, triggerLabel, releaseWarning } = await componentModule('DispatchInvestigationPanel');
  const g = { id:520, manual_roster_user_ids:[], feedback_split:{ required:3, branches:[
    { kind:'recent', members:32, original:false }, { kind:'candidate', members:20, original:false },
    { kind:'observation', members:35, original:true },
  ] } };
  assert.equal(triggerLabel(g), '人工细分');
  assert.deepEqual(Array.from(feedbackBranchLines(g)), [
    '120 分钟内拉取 · 32 人 · 新建反馈组', '更早拉取 · 20 人 · 新建反馈组', '未拉取 · 35 人 · 保留 #520',
  ]);
  assert.equal(triggerLabel({ feedback_split:{ required:0 } }), '人工细分');
  assert.equal(triggerLabel({}), '人工触发');
  for (const kind of ['incomplete','no_pulls','single']) {
    const one = { ...g, feedback_split:{ required:1, branches:[{ kind, members:1, original:true }] } };
    assert.equal(triggerLabel(one), '人工换址');
    assert.match(feedbackBranchLines(one)[0], /^(拉取记录不完整|无人拉取|仅一人有效).*保留 #520/);
  }
  const halves = feedbackBranchLines({ ...g, feedback_split:{ branches:[
    { kind:'bisected', members:3, original:true }, { kind:'bisected', members:2, original:false },
  ] } });
  assert.match(halves[0], /第 1 组.*3 人.*保留 #520/);
  assert.match(halves[1], /第 2 组.*2 人.*新建反馈组/);
  assert.match(releaseWarning(g, 2), /#520.*2 人.*不恢复原业务分组/);
  assert.doesNotMatch(releaseWarning(g, 2), /开始新一轮观察/);
  assert.match(releaseWarning({ id:23 }, 4), /#23.*4 人.*开始新一轮观察/);
});
