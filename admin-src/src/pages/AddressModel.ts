import type { Group, Rule, Report, Stats } from './AddressShared';

// Keep a missing or invalid link from quietly opening an unrelated group.
export function addressTarget(path: string) {
  const params = new URLSearchParams(path.includes('?') ? path.slice(path.indexOf('?') + 1) : '');
  const readID = (key: string) => {
    if (!params.has(key)) return 0;
    const value = params.get(key) || '';
    const n = Number(value);
    return params.getAll(key).length === 1 && /^[1-9]\d*$/.test(value) && Number.isSafeInteger(n) ? n : -1;
  };
  const address = readID('address');
  const allocation = readID('allocation');
  const host = (params.get('host') || '').trim();
  return { address, allocation, host, invalid: address < 0 || allocation < 0 || params.getAll('host').length > 1 || host.length > 253 || /[\u0000-\u001f]/.test(host) };
}

export function ruleRecovery(d: Report, r: Rule) {
  return d.RuleRecovery ? d.RuleRecovery[r.id] || [] : d.Recovery[r.host] || [];
}

export const nfmt = (n: number) => n.toLocaleString('zh-CN');
export const healthText = (v?: string) => (v === '已删除' ? '监控已删除' : v || '未监控');
export const sourceText = (v: string) =>
  v === '直接下发' ? '规则直发' : v === '节点原址' ? '节点默认' : v;
export const ordered = (items?: Record<string, number>) =>
  Object.entries(items || {}).sort(
    ([a, x], [b, y]) => y - x || a.localeCompare(b, 'zh-CN', { numeric: true }),
  );

export type View = 'entries' | 'rules' | 'issues';
export const priority = [
  '有直发',
  '已覆盖',
  '额外节点',
  '部分无可见节点',
  '无可见节点',
  '无有效用户',
  '组已停用',
  '未统计',
  '已停用',
  '已归档',
] as const;
export type RuleKind = (typeof priority)[number];
export function ruleKind(r: Rule, s: Stats | undefined, calculated: boolean): RuleKind {
  if (r.archived_at) return '已归档';
  if (!Number(r.enabled)) return '已停用';
  if (!calculated) return '组已停用';
  if (!s) return '未统计';
  if (!s.Valid) return '无有效用户';
  if (s.Sources['无可见节点'] === s.Valid) return '无可见节点';
  if (s.Sources['无可见节点']) return '部分无可见节点';
  if (s.Direct > 0) return '有直发';
  if (s.Sources['额外节点']) return '额外节点';
  return '已覆盖';
}

export function ruleFacts(group: Group, d: Report) {
  return (group.rules || []).map((r, index) => {
    const s = d.Rules[r.id];
    const deps = new Set([...Object.keys(s?.Dependencies || {}).map(Number), ...ruleRecovery(d, r)]);
    const hosts = ordered(s?.Destinations);
    const checks = [
      ...(s && !s.Direct ? ['零直发'] : []),
      ...(deps.size ? ['有恢复依赖'] : []),
      ...(s?.Overlap?.length ? ['优先级重叠'] : []),
      ...(s?.Sources['无可见节点'] ? ['存在无可见节点用户'] : []),
      ...(hosts.some(([h]) => ['异常', '局部异常'].includes(d.Health[h])) ? ['探针异常'] : []),
      ...(hosts.some(([h]) => !['正常', '异常', '局部异常'].includes(d.Health[h])) ? ['监控不全'] : []),
      ...(d.Usage[r.id]?.Future ? ['预留未来范围'] : []),
      ...(d.Usage[r.id]?.Eligible ? ['可审查归档'] : []),
      ...(s?.Protected ? ['含保留配置'] : []),
      ...(s && !s.Accounts && !s.Protected ? ['无匹配用户'] : []),
      ...(s?.Direct ? [s.Direct === s.Valid ? '全部直发' : '部分直发'] : []),
    ];
    return { r, s, index, kind: ruleKind(r, s, d.Enabled || d.Preview), deps: deps.size, checks, hosts };
  });
}
export type RuleFact = ReturnType<typeof ruleFacts>[number];
export function ruleSection(f: RuleFact) {
  if (f.r.archived_at) return '已归档';
  if (!f.r.enabled) return '已停用';
  if (f.s?.Direct) return '直发中';
  if (f.r.extra_nodes?.length || f.s?.Sources['无可见节点'] || !f.s) return '其他';
  return '回退';
}

export function rulePurpose(f: RuleFact) {
  if (ruleSection(f) !== '回退') return f.kind;
  if (!f.s.Accounts) return f.s.Protected ? '保留回退' : '预留范围';
  if (!f.s.Valid) return '等待续订';
  if (f.s.Sources['全站分组'] === f.s.Valid) return '全站覆盖';
  if (f.s.Sources['业务分组'] === f.s.Valid) return '分组接管';
  return '保留回退';
}

// Only the rows shown in the fallback section contribute to its explanation.
// Mixed rules and extra nodes can have zero-direct members elsewhere.
export function fallbackBreakdown(rows: RuleFact[]) {
  const parts = rows.filter((f) => ruleSection(f) === '回退');
  const active = parts.filter((f) => f.s.Valid > 0);
  const empty = parts.filter((f) => !f.s.Accounts && !f.s.Protected).length;
  const retained = parts.filter((f) => !f.s.Accounts && f.s.Protected).length;
  const inactive = parts.length - active.length - empty - retained;
  return {
    accounts: parts.reduce((n, f) => n + f.s.Accounts, 0),
    valid: active.reduce((n, f) => n + f.s.Valid, 0),
    rules: active.map((f) => f.r.id).join(','),
    labels: [
      active.length && nfmt(active.length) + ' 条有有效用户',
      inactive && nfmt(inactive) + ' 条仅有无效订阅',
      retained && nfmt(retained) + ' 条保留回退配置',
      empty && nfmt(empty) + ' 条暂无匹配账号',
    ]
      .filter(Boolean)
      .join('，'),
  };
}

// Count memberships and condition selections from actual winning routes.
// Older backends did not expose a branch count.
export function businessBreakdown(d: Report) {
  const business = d.SourceUsers?.['业务分组'];
  if (d.PathMode) {
    if (!business || !d.Conditional) return '';
    const via = nfmt(d.Conditional) + ' 人按节点条件匹配现有分组';
    if (d.Scope && d.Scope.Assigned + d.Conditional === business)
      return '业务分组共 ' + nfmt(business) + ' 人，其中 ' + nfmt(d.Scope.Assigned) + ' 人按成员归属下发，' + via + '。';
    return via + '。同一用户在不同节点可能有不同的分配依据。';
  }
  if (!d.Scope || !business || business <= d.Scope.Assigned) return '';
  return (
    '业务分组的 ' +
    nfmt(business) +
    ' 人中，' +
    nfmt(d.Scope.Assigned) +
    ' 人跟随成员归属，另 ' +
    nfmt(business - d.Scope.Assigned) +
    ' 人按原入口匹配。'
  );
}

// A search always covers enabled and paused rules, even when the default
// view is the short list of rules that send an address directly.
export function ruleSections(rows: RuleFact[], kind: string, check: string, q: string) {
  const labels = ['直发中', '回退', '其他', '已停用'];
  const choices = labels
    .map((label) => ({ label, n: rows.filter((r) => ruleSection(r) === label).length }))
    .filter((x) => x.n);
  const selected = check || q.trim()
    ? ''
    : choices.find((x) => x.label === kind)?.label || choices[0]?.label || '';
  return { choices, selected, accepts: (r: RuleFact) => !selected || ruleSection(r) === selected };
}

export function entryAction(row: HostFact, preview: boolean) {
  if (!preview && row.groups.length === 1 && row.groups[0][1] === row.Total && row.sources.length === 1) {
    return { label: '管理分组', group: Number(row.groups[0][0]) };
  }
  if (row.directRules.length === 1 && row.Direct === row.Total && row.sources.length === 1) {
    return { label: '直发规则', rule: Number(row.directRules[0][0]) };
  }
  return { label: '详情' };
}
export function matchesRule({ r, hosts }: RuleFact, query: string) {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  if (/^#\d+$/.test(q)) return r.id === Number(q.slice(1));
  if (/^\d+$/.test(q)) {
    const id = BigInt(q);
    if (r.id === Number(q) || r.match_user_ids?.includes(q)) return true;
    return (r.match_user_id_ranges || []).some((range) => {
      const span = /^\s*(\d+)\s*-\s*(\d+)\s*$/.exec(range);
      return !!span && BigInt(span[1]) <= id && id <= BigInt(span[2]);
    });
  }
  return [
    r.name,
    '#' + r.id,
    r.host,
    ...hosts.map(([h]) => h),
    ...(r.match_user_id_ranges || []),
    ...(r.match_user_ids || []),
  ].some((v) =>
    String(v || '')
      .toLowerCase()
      .includes(q),
  );
}

export function hostFacts(d: Report) {
  return Object.entries(d.Hosts || {})
    .filter(([, x]) => x.Total > 0)
    .map(([host, c]) => {
      const origin = d.Origins?.[host];
      const sources = ordered(origin?.Sources);
      const groups = ordered(origin?.Groups);
      const directRules = ordered(origin?.DirectRules);
      const health = healthText(d.Health[host]);
      return { host, ...c, sources, groups, directRules, unmatched: origin?.Unmatched, health };
    })
    .sort((a, b) => b.Total - a.Total || a.host.localeCompare(b.host, 'en', { numeric: true }));
}
export type HostFact = ReturnType<typeof hostFacts>[number];

export function checkCategory(kind: string) {
  if (kind === '异常' || kind === '局部异常' || kind === '无可见节点') return '下发异常';
  if (['数据不足', '未监控', '已删除'].includes(kind)) return '监控缺失';
  return '配置检查';
}
export function chooseGroup(groups: Group[], current?: number) {
  return (
    groups.find((g) => g.id === current) ||
    groups.find((g) => Number(g.enabled) && !g.fixed_host && g.bindings?.length) ||
    groups.find((g) => Number(g.enabled)) ||
    groups[0]
  );
}

// A rule hit is not a delivery. Keep independent direct/extra routes easy
// to find, including on sites that have not converted their membership yet.
export function ruleNavigation(group: Group, d: Report, rows: RuleFact[]) {
  const configured = rows.filter(({ r }) => !r.archived_at);
  const sending = configured.filter(({ r, s }) =>
    Number(r.enabled) && (s?.Direct || s?.Sources?.['额外节点']),
  );
  if (!d.Enabled && !d.Preview) return { primary: true, label: '保留规则', count: configured.length };
  if (sending.length) {
    return {
      primary: true,
      label: sending.some(({ r }) => r.extra_nodes?.length) ? '指定规则' : '直发规则',
      count: sending.length,
    };
  }
  const label = group.fixed_host ? '保留规则' : d.Scope ? '回退配置' : '规则设置';
  return { primary: false, label, count: configured.length };
}

export function deliverySummary(d: Report): [string, string, number][] {
  const rows: [string, string, number][] = [['有效订阅', '有效订阅', d.Total]];
  for (const key of ['业务分组', '全站分组', '统一入口', '直接下发', '节点原址', '额外节点']) {
    const n = d.SourceUsers?.[key];
    if (n) rows.push([key, sourceText(key), n]);
  }
  if (d.Hidden) rows.push(['无可见节点', '无可见节点', d.Hidden]);
  return rows;
}

export function filterEntrances<T extends { Users: number }>(rows: T[], filter: string, query: string) {
  const live = rows.filter((x) => x.Users > 0);
  const reserve = rows.filter((x) => !x.Users);
  const mode = query.trim() ? 'all' : filter;
  return {
    live: live.length,
    reserve: reserve.length,
    selected: mode === 'all' ? rows : mode === 'reserve' ? reserve : live,
  };
}

export function shortScope(r: Rule) {
  const ranges = r.match_user_id_ranges || [],
    ids = r.match_user_ids || [];
  const rangesText = ranges.length
    ? 'ID ' + ranges[0] + (ranges.length > 1 ? ' 等 ' + ranges.length + ' 段' : '')
    : '';
  const userText = ids.length ? (ids.length === 1 ? 'ID ' + ids[0] : '指定 ' + ids.length + ' 人') : '';
  return [rangesText, userText].filter(Boolean).join('、') || '';
}

export type RuleRow = {
  key: string;
  part: RuleFact;
  group?: RuleFact[];
  children?: RuleRow[];
  nested?: boolean;
  valid?: number;
  direct?: number;
  destinations: number;
  protected: boolean;
  scope: { rule?: number; rules?: string };
};

// Group only identical host configurations with the same delivery state. The
// resolver attributes each account to a single winning rule in this group.
export function collapseRules(items: RuleFact[]): RuleRow[] {
  const buckets = new Map<string, RuleFact[]>();
  for (const f of items) {
    const separate = !f.r.host || f.r.extra_nodes?.length || f.r.archived_at;
    const key = separate ? 'rule:' + f.r.id : JSON.stringify([f.kind, f.r.host.trim().toLowerCase()]);
    const list = buckets.get(key) || [];
    list.push(f);
    buckets.set(key, list);
  }
  const single = (f: RuleFact, nested = false): RuleRow => ({
    key: 'r' + f.r.id,
    part: f,
    nested,
    valid: f.s?.Valid,
    direct: f.s?.Direct,
    destinations: f.hosts.length,
    protected: !!f.deps || !!f.s?.Protected,
    scope: { rule: f.r.id },
  });
  return Array.from(buckets, ([key, group]): RuleRow => {
    if (group.length === 1) return single(group[0]);
    const calculated = group.every((f) => !!f.s);
    const parts = group;
    return {
      key,
      part: group[0],
      group: parts,
      children: parts.map((f) => single(f, true)),
      valid: calculated ? group.reduce((t, f) => t + f.s.Valid, 0) : undefined,
      direct: calculated ? group.reduce((t, f) => t + f.s.Direct, 0) : undefined,
      destinations: new Set(group.flatMap((f) => f.hosts.map(([h]) => h))).size,
      protected: group.some((f) => f.deps > 0 || f.s?.Protected),
      scope: { rules: parts.map((f) => f.r.id).join(',') },
    };
  }).sort(
    (a, b) =>
      priority.indexOf(a.part.kind) - priority.indexOf(b.part.kind) ||
      (b.direct ?? 0) - (a.direct ?? 0) ||
      (b.valid ?? 0) - (a.valid ?? 0) ||
      a.part.index - b.part.index,
  );
}
