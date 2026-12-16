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

test('the business subtotal explains the two ways people reach a business group', async () => {
  const { businessBreakdown } = await componentModule('AddressModel');
  const d = { Scope: { Assigned: 1010, Overridden: 20 }, SourceUsers: { 业务分组: 1028, 全站分组: 100 } };
  assert.equal(businessBreakdown(d), '业务分组的 1,028 人中，1,010 人跟随成员归属，另 18 人按原入口匹配。');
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
