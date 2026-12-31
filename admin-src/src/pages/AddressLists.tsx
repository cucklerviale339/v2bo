import React, { useState } from 'react';
import { Button, Dropdown, Empty, Grid, Input, Select, Table, Tooltip } from 'antd';
import { MoreOutlined, PlusOutlined, SearchOutlined, RightOutlined, LockOutlined } from '@ant-design/icons';
import type { Report, Rule } from './AddressShared';
import type { Scope } from './AddressMembers';
import {
  nfmt,
  deliverySummary,
  priority,
  fallbackBreakdown,
  rulePurpose,
  ruleSections,
  entryAction,
  sourceText,
  matchesRule,
  shortScope,
  collapseRules,
  type RuleFact,
  type HostFact,
  type RuleRow,
} from './AddressModel';

type Users = (s: Scope) => void;
function Caption({ full, small }: { full: string; small: string }) {
  return (
    <>
      <span className="ar-wide-title">{full}</span>
      <span className="ar-small-title">{small}</span>
    </>
  );
}
export function useLists() {
  const [entries, setEntries] = useState({ q: '', filter: '', page: 1 });
  const [rules, setRules] = useState({ q: '', kind: '', check: '', page: 1, open: [] as string[] });
  return {
    entries: {
      ...entries,
      change: (patch: Partial<typeof entries>) => setEntries((s) => ({ ...s, page: 1, ...patch })),
    },
    rules: {
      ...rules,
      change: (patch: Partial<typeof rules>) => setRules((s) => ({ ...s, page: 1, ...patch })),
    },
  };
}
type Lists = ReturnType<typeof useLists>;

function Search({
  value,
  change,
  placeholder,
}: {
  value: string;
  change: (v: string) => void;
  placeholder: string;
}) {
  return (
    <Input
      aria-label={placeholder}
      value={value}
      className="ar-table-search"
      prefix={<SearchOutlined />}
      allowClear
      placeholder={placeholder}
      onChange={(e) => change(e.target.value)}
    />
  );
}
function countButton(n: number | undefined, scope: Scope, inspect: Users, label: string) {
  if (n === undefined) return <span className="ar-dim">—</span>;
  if (!n) return <span className="ar-dim">0</span>;
  return (
    <button
      type="button"
      className="ar-link ar-count"
      aria-label={label + ' ' + n + ' 人'}
      onClick={() => inspect(scope)}
    >
      {nfmt(n)}
    </button>
  );
}
export function Health({ value, open }: { value: string; open: () => void }) {
  return (
    <button
      type="button"
      onClick={open}
      className={
        'ar-status ar-status-btn ' +
        (value === '异常' ? 'is-risk' : value === '局部异常' ? 'is-partial' : value === '正常' ? 'is-on' : '')
      }
      title="查看探针详情"
    >
      {value}
    </button>
  );
}
export function EntryList({
  manage,
  d,
  rows,
  inspect,
  select,
  show,
  lookup,
  stats,
  preview,
  list,
  rule,
}: {
  manage: (id: number) => void;
  list: Lists['entries'];
  rule: (id: number) => void;
  d: Report;
  rows: HostFact[];
  inspect: Users;
  select: (h: HostFact) => void;
  show: (h: string) => void;
  lookup: (s: string) => void;
  stats: () => void;
  preview: boolean;
}) {
  const { q, filter, page, change } = list;
  const search = (q: string) => change({ q }),
    choose = (filter: string) => change({ filter });
  const needle = q.trim().toLowerCase();
  const visible = rows
    .filter((x) => x.host.toLowerCase().includes(needle))
    .map((row) => ({
      ...row,
      selected: filter ? (row.sources.find(([k]) => k === filter)?.[1] ?? 0) : row.Total,
    }))
    .filter((row) => row.selected > 0);
  const receipts = !filter && !preview && !!d.GroupReceipts;
  const sourceOptions = Array.from(new Set(rows.flatMap((h) => h.sources.map(([v]) => v))));
  const empty = needle ? '没有符合条件的下发入口' : '本组暂无下发入口';
  return (
    <>
      <div className="ar-list-bar">
        <div className="ar-summary">
          {deliverySummary(d).map(([key, label, n]) => (
            <button key={key} type="button" onClick={() => inspect({ filter: key })}>
              {label} <b>{nfmt(n)}</b>
            </button>
          ))}
          <button type="button" className="ar-summary-more" onClick={stats}>
            统计详情 <RightOutlined />
          </button>
        </div>
        <div className="ar-filters">
          {sourceOptions.length > 1 && (
            <Select
              aria-label="下发来源"
              className="ar-select-source"
              value={filter}
              onChange={choose}
              options={[
                { value: '', label: '全部来源' },
                ...sourceOptions.map((v) => ({ value: v, label: sourceText(v) })),
              ]}
            />
          )}
          <Search value={q} change={search} placeholder="搜索域名或 IP" />
        </div>
      </div>
      <Table<HostFact & { selected: number }>
        className="ar-clean-table ar-entries"
        rowKey="host"
        tableLayout="fixed"
        size="small"
        dataSource={visible}
        pagination={{
          current: Math.min(page, Math.max(1, Math.ceil(visible.length / 20))),
          onChange: (page) => change({ page }),
          pageSize: 20,
          hideOnSinglePage: true,
          showSizeChanger: false,
        }}
        locale={{
          emptyText: (
            <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={empty}>
              {filter && <Button onClick={() => choose('')}>清除来源筛选</Button>}
              {!!needle && !preview && (
                <Button type="link" onClick={() => lookup(q.trim())}>
                  查找配置和节点原址
                </Button>
              )}
            </Empty>
          ),
        }}
        columns={[
          {
            title: '最终入口',
            render: (_, r) => (
              <>
                <button className="ar-link ar-host-name" type="button" onClick={() => select(r)}>
                  {r.host}
                </button>
                {!!d.Temporary?.[r.host] && (
                  <div className="ar-muted">临时使用 {nfmt(d.Temporary[r.host])} 人</div>
                )}
                <div className="ar-phone-health">
                  <Health value={r.health} open={() => show(r.host)} />
                </div>
              </>
            ),
          },
          {
            title: filter ? sourceText(filter) + '人数' : '预计下发',
            width: receipts ? '17%' : '23%',
            sorter: (a, b) => a.selected - b.selected,
            defaultSortOrder: 'descend',
            showSorterTooltip: false,
            render: (_, r) => (
              <div className="ar-user-bar">
                {countButton(
                  r.selected,
                  { filter: filter || '有效订阅', host: r.host },
                  inspect,
                  r.host + ' ' + (filter || '有效用户'),
                )}
                {filter && r.Total !== r.selected && <span className="ar-muted">/ {nfmt(r.Total)}</span>}
                <span className="ar-volume" aria-hidden="true">
                  <i
                    style={{
                      width:
                        Math.min(
                          100,
                          (100 * r.selected) / Math.max(1, filter ? d.SourceUsers?.[filter] || 0 : d.Total),
                        ) + '%',
                    }}
                  />
                </span>
              </div>
            ),
          },
          {
            title: (
              <Tooltip title="当前有效用户中，近 24 小时成功返回同一分组、节点和版本的人数。按用户去重，缺少分组凭据时显示横线。">
                <span className="ar-receipt-head">分组回执 · 24h</span>
              </Tooltip>
            ),
            hidden: !receipts,
            width: '16%',
            responsive: ['lg'],
            render: (_, r) => {
              const recent = d.GroupReceipts?.[r.host];
              if (!recent) return <span className="ar-dim">—</span>;
              return countButton(
                recent.Users,
                { filter: '近24小时分组回执', host: r.host },
                inspect,
                r.host + ' 近 24 小时分组回执',
              );
            },
          },
          {
            title: '下发来源',
            width: receipts ? '20%' : '25%',
            render: (_, r) =>
              filter ? (
                <button type="button" className="ar-plain" onClick={() => inspect({ filter, host: r.host })}>
                  {sourceText(filter)}
                </button>
              ) : r.sources.length === 1 ? (
                <button
                  type="button"
                  className="ar-plain ar-source"
                  onClick={() => (r.directRules.length === 1 ? rule(Number(r.directRules[0][0])) : select(r))}
                >
                  <span>{sourceText(r.sources[0][0])}</span>
                  {r.groups.length === 1 && <span className="ar-muted"> #{r.groups[0][0]}</span>}
                  {r.groups.length > 1 && <span className="ar-muted"> · {r.groups.length} 组</span>}
                  {r.directRules.length === 1 && r.sources[0][0] === '直接下发' && (
                    <span className="ar-muted"> #{r.directRules[0][0]}</span>
                  )}
                </button>
              ) : (
                <button type="button" className="ar-plain" onClick={() => select(r)}>
                  {r.sources.length
                    ? sourceText(r.sources[0][0]) + ' 等 ' + r.sources.length + ' 种'
                    : '查看来源'}
                </button>
              ),
          },
          {
            title: '监控',
            width: receipts ? '13%' : '16%',
            responsive: ['md'],
            render: (_, r) => <Health value={r.health} open={() => show(r.host)} />,
          },
          {
            title: '操作',
            width: 106,
            align: 'right',
            responsive: ['sm'],
            render: (_, r) => {
              const action = entryAction(r, preview);
              return (
                <button
                  type="button"
                  className="ar-link"
                  onClick={() => {
                    if (action.group) manage(action.group);
                    else if (action.rule) rule(action.rule);
                    else select(r);
                  }}
                >
                  {r.groups.length > 1 ? '查看分组' : action.label} <RightOutlined />
                </button>
              );
            },
          },
        ]}
      />
    </>
  );
}

export function RuleList({
  report,
  rows,
  inspect,
  detail,
  edit,
  handle,
  preview,
  batch,
  state,
}: {
  report: Report;
  state: Lists['rules'];
  rows: RuleFact[];
  inspect: Users;
  detail: (r: Rule) => void;
  edit: (r: Rule | null) => void;
  handle: (r: Rule, op: string) => void;
  preview: boolean;
  batch: () => void;
}) {
  const { q, kind, check, page, open, change } = state;
  const screen = Grid.useBreakpoint();
  const peopleWidth = screen.sm ? '12%' : '15%';
  const scoped = report.Scope && (report.Enabled || report.Preview) ? report.Scope : undefined;
  const sections = ruleSections(rows, kind, check, q);
  const fallback = scoped && sections.selected === '回退' ? fallbackBreakdown(rows) : null;
  const search = (q: string) => change(scoped ? { q, kind: '', check: '' } : { q }),
    go = (page: number) => change({ page });
  const active = rows.filter((x) => x.kind !== '已归档');
  const archive = rows.length - active.length;
  const choices = scoped
    ? sections.choices
    : priority
        .map((label) => ({ label, n: rows.filter((x) => x.kind === label).length }))
        .filter((x) => x.n && x.label !== '已归档');
  const current = check === '已归档' ? rows.filter((x) => x.kind === '已归档') : active;
  const items = current.filter(
    (x) =>
      (scoped ? sections.accepts(x) : !kind || x.kind === kind) &&
      (!check || check === '已归档' || x.checks.includes(check)) &&
      matchesRule(x, q),
  );
  const more = Array.from(new Set(active.flatMap((x) => x.checks))).map((value) => ({
    value,
    label: value + ' · ' + active.filter((x) => x.checks.includes(value)).length,
  }));
  const reset = () => change({ q: '', kind: '', check: '', open: [] });
  const list = collapseRules(items);
  const caption = (x: RuleRow) =>
    x.group ? x.part.r.host + ' 同址 ' + x.group.length + ' 条规则' : '规则 #' + x.part.r.id;
  const reveal = (x: RuleRow) =>
    x.group
      ? change({ page, open: open.includes(x.key) ? open.filter((k) => k !== x.key) : [...open, x.key] })
      : detail(x.part.r);
  return (
    <>
      <div className="ar-list-bar">
        <div className="ar-rule-tabs" role="group" aria-label="按下发情况筛选">
          {(scoped ? choices : [{ label: '', n: active.length }, ...choices]).map(({ label, n }) => (
            <button
              type="button"
              key={label}
              aria-pressed={scoped ? sections.selected === label : kind === label && !check}
              onClick={() => change({ kind: label, check: '', ...(scoped ? { q: '', open: [] } : {}) })}
            >
              {label || '全部'} <span>{n}</span>
            </button>
          ))}
        </div>
        <div className="ar-filters">
          <Search value={q} change={search} placeholder="搜规则、入口、ID" />
          {(more.length > 0 || archive > 0) && (
            <Select
              className="ar-rule-more"
              aria-label="更多筛选"
              placeholder="更多筛选"
              value={check || undefined}
              allowClear
              onChange={(v) => change({ check: v || '', kind: '' })}
              popupMatchSelectWidth={192}
              options={[...more, ...(archive ? [{ value: '已归档', label: '已归档 · ' + archive }] : [])]}
            />
          )}
          {!preview && (
            <>
              <Button onClick={batch}>批量编辑</Button>
              <Button type="primary" icon={<PlusOutlined />} onClick={() => edit(null)}>
                新增规则
              </Button>
            </>
          )}
        </div>
      </div>
      {scoped && (
        <div className="ar-purpose" role="status">
          {sections.selected === '直发中' ? (
            <>
              分组用户在「下发入口」管理。这里仅列出直接发送地址的规则。
              <button type="button" className="ar-link" onClick={() => inspect({ filter: '直发' })}>
                查看 {nfmt(report.Direct)} 名直发用户
              </button>
            </>
          ) : fallback ? (
            <>
              {fallback.labels}。可见账号中有 {nfmt(fallback.accounts)} 人保留回退地址。
              {!!fallback.valid && (
                <button
                  type="button"
                  className="ar-link"
                  onClick={() =>
                    inspect({
                      filter: '回退用户',
                      ...(fallback.valid === scoped.FallbackValid ? {} : { rules: fallback.rules }),
                    })
                  }
                >
                  查看 {nfmt(fallback.valid)} 名有效用户的去向
                </button>
              )}
            </>
          ) : sections.selected === '已停用' ? (
            '停用规则不参与下发。'
          ) : q.trim() ? (
            '已搜索直发、回退和停用规则。'
          ) : check ? (
            '已按所选条件筛选规则。'
          ) : (
            rows.length ? '包含额外节点和需要核对的规则。' : '当前没有保留规则。'
          )}
        </div>
      )}
      <Table<RuleRow>
        size="small"
        rowKey="key"
        className="ar-clean-table ar-rules"
        dataSource={list}
        tableLayout="fixed"
        pagination={{
          current: Math.min(page, Math.max(1, Math.ceil(list.length / 20))),
          onChange: go,
          pageSize: 20,
          hideOnSinglePage: true,
          showSizeChanger: false,
        }}
        expandable={{ expandedRowKeys: open, showExpandColumn: false, indentSize: 0, expandIcon: () => null }}
        rowClassName={(x) => (x.nested ? 'ar-nested' : x.group && open.includes(x.key) ? 'ar-open' : '')}
        locale={{
          emptyText: (
            <Empty
              description={
                sections.selected === '直发中' && scoped
                  ? '当前没有规则直发用户'
                  : q || kind || check
                    ? '没有符合条件的规则'
                    : '暂无地址规则'
              }
              image={Empty.PRESENTED_IMAGE_SIMPLE}
            >
              {(q || kind || check) && <Button onClick={reset}>清除筛选</Button>}
            </Empty>
          ),
        }}
        columns={[
          {
            title: <Caption full="规则 / 配置入口" small="配置入口" />,
            render: (_, x) => {
              const r = x.part.r;
              const scope = shortScope(r);
              if (x.group)
                return (
                  <button
                    type="button"
                    className="ar-toggle-group"
                    aria-expanded={open.includes(x.key)}
                    onClick={() => reveal(x)}
                  >
                    <RightOutlined />
                    <span>
                      <span className="ar-host-name">{r.host}</span>
                      <span className="ar-rule-name">{x.group.length} 条规则</span>
                    </span>
                  </button>
                );
              return (
                <button className="ar-rule-link" type="button" onClick={() => detail(r)}>
                  <span className="ar-host-name">
                    {x.nested ? '#' + r.id : r.host || r.name || '额外节点'}
                  </span>
                  <span className="ar-rule-name" title={[r.name, scope].filter(Boolean).join(' · ')}>
                    {[x.nested ? '' : '#' + r.id, scope, r.name !== r.host ? r.name : '']
                      .filter(Boolean)
                      .join(' · ')}
                  </span>
                </button>
              );
            },
          },
          {
            title: <Caption full="有效用户" small="有效" />,
            align: 'right',
            width: peopleWidth,
            sorter: (a, b) => (a.valid ?? -1) - (b.valid ?? -1),
            showSorterTooltip: false,
            render: (_, x) =>
              countButton(x.valid, { filter: '有效订阅', ...x.scope }, inspect, caption(x) + ' 有效用户'),
          },
          {
            title: <Caption full="直接下发" small="直发" />,
            width: peopleWidth,
            align: 'right',
            sorter: (a, b) => (a.direct ?? -1) - (b.direct ?? -1),
            showSorterTooltip: false,
            render: (_, x) =>
              countButton(x.direct, { filter: '直发', ...x.scope }, inspect, caption(x) + ' 直接下发'),
          },
          {
            title: <Caption full="下发情况" small="状态" />,
            width: screen.sm ? '15%' : '20%',
            render: (_, x) => (
              <div className="ar-kind">
                <button
                  type="button"
                  className={
                    'ar-plain ' +
                    (x.part.kind === '有直发' ? 'ar-direct' : x.part.kind === '已停用' ? 'ar-dim' : '')
                  }
                  onClick={() => reveal(x)}
                >
                  {scoped && !x.group ? rulePurpose(x.part) : x.part.kind}
                </button>
                {x.protected && (
                  <Tooltip
                    title={
                      x.group
                        ? '包含分组依赖或受保护的回退配置，展开逐条查看'
                        : x.part.s?.Protected
                          ? '含受保护的回退配置，点开查看'
                          : '依赖或恢复关联 ' + x.part.deps + ' 个分组，点开查看'
                    }
                  >
                    <button
                      type="button"
                      className="ar-plain ar-lock"
                      aria-label={x.group ? '展开查看关联规则' : x.part.s?.Protected ? '查看回退保护' : '关联 ' + x.part.deps + ' 个分组'}
                      onClick={() => reveal(x)}
                    >
                      <LockOutlined />
                    </button>
                  </Tooltip>
                )}
              </div>
            ),
          },
          {
            title: '最终入口',
            width: '15%',
            responsive: ['lg'],
            render: (_, x) =>
              x.destinations ? (
                <button type="button" className="ar-plain ar-dest" onClick={() => reveal(x)}>
                  {x.destinations === 1 ? x.part.hosts[0]?.[0] || '1 个入口' : x.destinations + ' 个入口'}{' '}
                  <RightOutlined />
                </button>
              ) : (
                <span className="ar-dim">—</span>
              ),
          },
          {
            title: '操作',
            align: 'right',
            width: 150,
            responsive: ['sm'],
            render: (_, x) =>
              x.group ? (
                <button
                  className="ar-link"
                  type="button"
                  aria-expanded={open.includes(x.key)}
                  onClick={() => reveal(x)}
                >
                  {open.includes(x.key) ? '收起规则' : '展开 ' + x.group.length + ' 条'}
                </button>
              ) : (
                <span className="ar-rule-actions">
                  <button type="button" className="ar-link" onClick={() => detail(x.part.r)}>
                    详情
                  </button>
                  {!preview && !x.part.r.archived_at && (
                    <button type="button" className="ar-link" onClick={() => edit(x.part.r)}>
                      编辑
                    </button>
                  )}
                  {!preview && <Menu r={x.part.r} handle={handle} />}
                </span>
              ),
          },
        ]}
      />
    </>
  );
}
export function Menu({ r, handle }: { r: Rule; handle: (r: Rule, op: string) => void }) {
  return (
    <Dropdown
      trigger={['click']}
      menu={{
        onClick: ({ key }) => handle(r, key),
        items: [
          ...(r.archived_at
            ? [{ key: 'unarchive', label: '取消归档（保持停用）' }]
            : [
                { key: r.enabled ? 'disable' : 'enable', label: r.enabled ? '停用规则' : '启用规则' },
                { key: 'archive', label: '归档规则' },
              ]),
          { key: 'history', label: '历史版本' },
          { type: 'divider' },
          { key: 'delete', label: '删除规则', danger: true },
        ],
      }}
    >
      <Button size="small" type="text" aria-label={'规则 #' + r.id + ' 更多'} icon={<MoreOutlined />} />
    </Dropdown>
  );
}
