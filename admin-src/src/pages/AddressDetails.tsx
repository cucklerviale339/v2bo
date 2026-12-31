import React from 'react';
import { Alert, Button, Drawer, Space, Tag } from 'antd';
import { RightOutlined } from '@ant-design/icons';
import { link, fmt, status, type Rule, type Report, type Group } from './AddressShared';
import type { Scope } from './AddressMembers';
import { businessBreakdown, ordered, nfmt, ruleRecovery, sourceText, type HostFact, type RuleFact } from './AddressModel';
import { Health, Menu } from './AddressLists';
import { Overlaps } from './AddressChange';
import { Trend } from './AddressOverview';

type Common = { d: Report; close: () => void; inspect: (scope: Scope) => void };
export function Summary({ d, group, close, inspect }: Common & { group: Group }) {
  const businessNote = businessBreakdown(d);
  const section = (name: string, metrics: [string, number, string?][]) => (
    <section className="ar-section">
      <h4>{name}</h4>
      {metrics.map(([k, n, label]) => (
        <button
          key={k}
          disabled={!n}
          type="button"
          className="ar-line ar-line-btn"
          onClick={() => inspect({ filter: k })}
        >
          <span>{label || k}</span>
          <strong>
            {nfmt(n)} 人 {n > 0 && <RightOutlined />}
          </strong>
        </button>
      ))}
    </section>
  );
  return (
    <Drawer open onClose={close} width="min(480px, 100vw)" title={group.name + ' · 统计详情'}>
      <div className="ar-detail">
        <p className="ar-note">
          {d.Snapshot ? '数据截至 ' + fmt(d.Snapshot) : '统计时间 ' + fmt(d.Generated)}
          。按绑定的普通节点预计下发，每项按用户去重，同一人可有多个来源。
        </p>
        {section('下发范围', [
          ['有效订阅', d.Total],
          ['直发', d.Direct, '规则直发'],
          ['分组覆盖', d.Covered, '分组下发'],
          ['未命中', d.Unmatched, d.PathMode ? '沿用节点默认地址' : d.Scope ? '未指定成员或规则' : '未命中地址规则'],
        ])}
        {!!d.DirectAndCovered && (
          <p className="ar-note">{nfmt(d.DirectAndCovered)} 人既有直发节点，也有分组下发的节点。</p>
        )}
        {d.Other > 0 && (
          <p className="ar-note">另有 {nfmt(d.Other)} 人仅由统一入口、节点默认地址或额外节点下发。</p>
        )}
        {d.SourceUsers &&
          section(
            '各来源有效用户',
            ordered(d.SourceUsers).map(([key, n]) => [key, n, sourceText(key)]),
          )}
        {!!d.Conditional && !d.Scope && section('业务分配', [['按条件下发', d.Conditional, '按节点条件匹配分组']])}
        {d.Scope && (
          <>
            {section('成员归属', [
              ['已绑定成员', d.Scope.Bound, '已归组账号（含订阅无效）'],
              ['按成员下发', d.Scope.Assigned, '按成员归属下发'],
              ...(d.Conditional ? [['按条件下发', d.Conditional, '按节点条件匹配分组'] as [string, number, string]] : []),
              ['成员被覆盖', d.Scope.Overridden, '归属保留，当前由其他来源下发'],
              ['回退用户', d.Scope.FallbackValid, '保留回退规则的有效用户'],
            ])}
            {businessNote && <p className="ar-note">{businessNote}</p>}
            <p className="ar-note">
              已归组账号中有 {nfmt(d.Scope.Valid)}{' '}
              人订阅有效。覆盖解除后沿用原归属或回退规则。上方来源已包含这些用户。
            </p>
            <details>
              <summary>迁移核对记录</summary>
              <p>
                {fmt(d.Scope.Migration.At)} 已将 {nfmt(d.Scope.Migration.Bound)} 条分配关联到原分组。
                {d.Scope.Migration.Routes > 0
                  ? '逐项对比 ' + nfmt(d.Scope.Migration.Routes) + ' 条节点结果，全部一致。'
                  : '已核对用户范围、成员归属和监控入口。'}
              </p>
              <p>
                原有 {d.Scope.Migration.Original} 条启用规则，迁移后仅保留其中 {d.Scope.Migration.Retained}{' '}
                条的剩余范围。此处记录迁移当时的结果。
              </p>
            </details>
          </>
        )}
        {section('下发异常', [
          ['异常', d.Risk, '全部探针失败'],
          ['局部异常', d.Partial, '部分探针失败'],
          ['无可见节点', d.Hidden],
        ])}
        {section('监控覆盖', [
          ['监控不全', d.Unknown],
          ['已删除', d.Deleted, '监控已删除'],
          ['未监控', d.Missing],
          ['数据不足', d.Insufficient],
        ])}
        {!!d.Unknown && <p className="ar-note">监控不完整的入口无法判断是否正常。</p>}
        {!!group.fixed_host && <div>统一入口 {group.fixed_host}</div>}
        {!!d.Linked?.length && (
          <div>
            普通入口关联{' '}
            {d.Linked.map((id) => (
              <Tag key={id}>{link(id, d.Roles[id], group.id, d.Preview)}</Tag>
            ))}
          </div>
        )}
        <details>
          <summary>统计口径</summary>
          <p>
            下发统计包含本组成员、规则命中或有本组普通节点权限的有效账号。套餐存在、未封禁、未过期且有剩余流量才计为有效。
          </p>
          <p>
            按最近一次订阅客户端计算，缺失时按空值处理。当前分组回执仅统计近 24 小时成功响应，换组或换址前的记录不计入。
          </p>
        </details>
      </div>
    </Drawer>
  );
}

export function EntryDetail({
  manage,
  address,
  d,
  row,
  rows,
  close,
  inspect,
  show,
  detail,
  lookup,
}: Common & {
  manage?: (id: number) => void;
  address?: number;
  row: HostFact;
  rows: RuleFact[];
  show: (h: string) => void;
  detail: (r: Rule) => void;
  lookup: (h: string) => void;
}) {
  const matches = rows
    .filter((x) => x.s?.Destinations[row.host])
    .sort((a, b) => b.s.Destinations[row.host] - a.s.Destinations[row.host]);
  return (
    <Drawer
      open
      title={<span className="ar-wrap">{row.host}</span>}
      width="min(560px, 100vw)"
      onClose={close}
    >
      <div className="ar-detail">
        <div className="ar-between">
          <button
            type="button"
            className="ar-link"
            onClick={() => inspect({ host: row.host, filter: '有效订阅' })}
          >
            查看 {nfmt(row.Total)} 名有效用户 <RightOutlined />
          </button>
          <Health value={row.health} open={() => show(row.host)} />
        </div>
        <section className="ar-section">
          <h4>预计下发来源</h4>
          {d.GroupReceipts?.[row.host] && (
            <>
              <button
                type="button"
                className="ar-line ar-line-btn"
                disabled={!d.GroupReceipts[row.host].Users}
                onClick={() => inspect({ host: row.host, filter: '近24小时分组回执' })}
              >
                <span>近 24 小时有分组回执</span>
                <strong>{nfmt(d.GroupReceipts[row.host].Users)} 人</strong>
              </button>
              <p className="ar-note">
                {d.GroupReceipts[row.host].Last > 0 && '最近回执 ' + fmt(d.GroupReceipts[row.host].Last) + '。'}
                仅统计当前版本下成功返回的分组节点，按有效用户去重。回执不能证明客户端已连接。
              </p>
            </>
          )}
          {row.sources.map(([source, n]) => (
            <button
              type="button"
              key={source}
              className="ar-line ar-line-btn"
              onClick={() => inspect({ host: row.host, filter: source })}
            >
              <span>{sourceText(source)}</span>
              <strong>
                {nfmt(n)} 人 <RightOutlined />
              </strong>
            </button>
          ))}
          {row.sources.length > 1 && <p className="ar-note">每个来源单独去重，同一用户可能有多个来源。</p>}
          {row.directRules.map(([id, n]) => {
            const x = rows.find((x) => x.r.id === Number(id));
            return (
              x && (
                <div className="ar-line" key={id}>
                  <button type="button" className="ar-link" onClick={() => detail(x.r)}>
                    直发规则 #{id} {x.r.name}
                  </button>
                  <button
                    className="ar-link"
                    onClick={() => inspect({ rule: x.r.id, host: row.host, filter: '直发' })}
                  >
                    {nfmt(n)} 人
                  </button>
                </div>
              )
            );
          })}
          {!!row.groups.length && (
            <div className="ar-group-refs">
              {row.groups.map(([id, n]) => (
                <div key={id} className="ar-line">
                  <span>{manage ? link(Number(id), d.Roles[Number(id)], address, d.Preview) : '#' + id}</span>
                  <Space>
                    <button
                      className="ar-link"
                      type="button"
                      aria-label={'查看分组 #' + id + ' 在此入口的用户'}
                      onClick={() => inspect({ allocation: Number(id), host: row.host, filter: '分组覆盖' })}
                    >{nfmt(n)} 人</button>
                    {manage && (
                      <Button type="link" onClick={() => manage(Number(id))}>
                        管理分组 <RightOutlined />
                      </Button>
                    )}
                  </Space>
                </div>
              ))}
            </div>
          )}
        </section>
        {(matches.length > 0 || !!row.unmatched) && (
          <details>
            <summary>
              {d.Scope ? '其他分配依据' : '用户命中的地址规则'} · {matches.length} 条规则
            </summary>
            <p className="ar-note">
              此处列出收到本入口的用户所匹配的规则。已按成员归属下发的人不再计入这些规则。
            </p>
            {matches.map(({ r, s }) => (
              <div className="ar-line" key={r.id}>
                <button type="button" className="ar-plain" onClick={() => detail(r)}>
                  #{r.id} · {r.host || '额外节点'}
                </button>
                <button
                  type="button"
                  className="ar-link"
                  onClick={() => inspect({ rule: r.id, host: row.host, filter: '有效订阅' })}
                >
                  {nfmt(s.Destinations[row.host])} 人
                </button>
              </div>
            ))}
            {!!row.unmatched && (
              <div className="ar-line">
                {d.PathMode ? '沿用节点默认地址' : d.Scope ? '按节点配置匹配' : '未命中地址规则'}
                <button
                  type="button"
                  className="ar-link"
                  onClick={() => inspect({ filter: '未命中', host: row.host })}
                >
                  {row.unmatched} 人
                </button>
              </div>
            )}
          </details>
        )}
        {!d.Preview && (
          <div>
            <Button onClick={() => lookup(row.host)}>查看跨组关联与节点原址</Button>
          </div>
        )}
      </div>
    </Drawer>
  );
}

export function RuleDetail({
  group,
  r,
  d,
  close,
  inspect,
  show,
  edit,
  handle,
}: Common & {
  group: Group;
  r: Rule;
  show: (h: string) => void;
  edit: (r: Rule) => void;
  handle: (r: Rule, op: string) => void;
}) {
  const st = d.Rules[r.id],
    usage = d.Usage[r.id];
  const recovery = ruleRecovery(d, r);
  const candidates = Array.from(
    new Set([...Object.keys(st?.Dependencies || {}).map(Number), ...recovery]),
  );
  const conflicts = (d.Conflicts || []).filter((c) => c.Rule === r.id || c.Winner === r.id);
  return (
    <Drawer
      open
      width="min(650px,100vw)"
      title={'规则 #' + r.id}
      onClose={close}
      extra={
        !d.Preview && (
          <Space>
            {!r.archived_at && <Button onClick={() => edit(r)}>编辑</Button>}
            <Menu r={r} handle={handle} />
          </Space>
        )
      }
    >
      <div className="ar-detail">
        <section>
          <div className="ar-between">
            <b className="ar-host-name">{r.host || '额外节点'}</b>
            <span>{status(r, st)}</span>
          </div>
          {r.name && r.name !== r.host && <p className="ar-note">{r.name}</p>}
        </section>
        {st && (
          <>
            <div className="ar-totals">
              <button disabled={!st.Accounts} onClick={() => inspect({ filter: '全部账号', rule: r.id })}>
                匹配账号<b>{nfmt(st.Accounts)}</b>
              </button>
              <button disabled={!st.Valid} onClick={() => inspect({ filter: '有效订阅', rule: r.id })}>
                订阅有效<b>{nfmt(st.Valid)}</b>
              </button>
              <button disabled={!st.Direct} onClick={() => inspect({ filter: '直发', rule: r.id })}>
                规则直发<b>{nfmt(st.Direct)}</b>
              </button>
            </div>
            {st.Protected && (
              <Alert type="warning" showIcon message="保留有回退配置，相关账号不计入可见人数。不能仅凭零直发判断可以删除。" />
            )}
            {d.Scope && !st.Direct && !r.extra_nodes?.length && (st.Accounts > 0 || !st.Protected) && (
              <p className="ar-note">
                {st.Accounts
                  ? '当前没有用户直接收到这个地址。删除前请核对覆盖解除和续订后的去向。'
                  : '当前没有匹配账号。保留的 ID 范围仍可能用于新账号。'}
              </p>
            )}
            {st.Valid > 0 && (
              <section className="ar-section">
                <h4>最终下发</h4>
                <div className="ar-toolbar">
                  {ordered(st.Sources).map(([s, n]) => (
                    <button key={s} className="ar-link" onClick={() => inspect({ rule: r.id, filter: s })}>
                      {sourceText(s)} {n} 人
                    </button>
                  ))}
                </div>
                {ordered(st.Destinations).map(([h, n]) => (
                  <div key={h} className="ar-line">
                    <span>{h}</span>
                    <Health
                      value={d.Health[h] === '已删除' ? '监控已删除' : d.Health[h] || '未监控'}
                      open={() => show(h)}
                    />
                    <button
                      className="ar-link"
                      onClick={() => inspect({ rule: r.id, host: h, filter: '有效订阅' })}
                    >
                      {n} 人 <RightOutlined />
                    </button>
                  </div>
                ))}
              </section>
            )}
          </>
        )}
        <details>
          <summary>匹配条件与排序</summary>
          <p>排序 {r.sort ?? '末尾'}</p>
          <p>用户 ID 范围 · {(r.match_user_id_ranges || []).join('、') || '—'}</p>
          <p>明确用户 · {(r.match_user_ids || []).join('、') || '—'}</p>
          {!!r.extra_nodes?.length && (
            <p>
              额外节点 {r.extra_nodes.length} 个 ·{' '}
              {r.extra_nodes_position === 'before' ? '置于原节点之前' : '覆盖原节点'}
            </p>
          )}
        </details>
        <details>
          <summary>分组依赖与原入口恢复 · {candidates.length} 组</summary>
          {candidates.length ? (
            candidates.map((id) => (
              <div key={id} className="ar-line">
                <span>
                  {link(id, d.Roles[id], group.id, d.Preview)} {recovery.includes(id) && ' · 关联原入口'}
                </span>
                <span>当前依赖 {st?.Dependencies[id] || 0} 人</span>
              </div>
            ))
          ) : (
            <p className="ar-note">未发现当前依赖，保存时会再核查历史原入口。</p>
          )}
        </details>
        {!!conflicts.length && (
          <details>
            <summary>优先级重叠 · {conflicts.length} 段</summary>
            <Overlaps rows={conflicts} />
          </details>
        )}
        {usage && (
          <details>
            <summary>使用记录与归档判断</summary>
            {usage.Future && <Alert type="info" message="仍覆盖未来用户 ID，请保留规划范围。" />}
            <p>
              最后命中 {fmt(usage.LastHit)} · 最后确认直发 {fmt(usage.LastDirect)}
            </p>
            <p>
              近 30 天命中 {usage.Hits} 次 · 确认直发 {usage.Directs} 次
            </p>
            <p>
              {d.Snapshot
                ? '历史记录不完整，无法判断闲置天数'
                : '当前配置已观察 ' + usage.Days + ' 天 · 连续未确认直发 ' + usage.Idle + ' 天'}
            </p>
            <p className="ar-note">
              只统计可核对的成功响应。连续 30
              天未确认直发、没有有效用户、没有未来范围且没有已知依赖时，才提示人工审查归档。
            </p>
            <Trend id={group.id} rule={r.id} />
          </details>
        )}
      </div>
    </Drawer>
  );
}
