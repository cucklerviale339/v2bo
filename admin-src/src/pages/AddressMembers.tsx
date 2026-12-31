import React, { useState } from 'react';
import { Alert, Button, DatePicker, Drawer, Input, Space, Spin, Table, Tag, Select, Tabs, Empty } from 'antd';
import {
  link,
  fmt,
  useReport,
  colors,
  role,
  type Member,
  type Group,
  type Report,
  type Route,
} from './AddressShared';
export type Scope = { filter: string; rule?: number; rules?: string; host?: string; allocation?: number };
type Path = {
  Changes?: {
    ID: number;
    Root: number;
    Origin: string;
    FromGroup: number;
    ToGroup: number;
    From: string;
    To: string;
    Kind: string;
    At: number;
  }[];
  Groups: {
    ID: number;
    Parent: number;
    Root: number;
    At: number;
    Role: string;
    Name: string;
    Host: string;
    Origin: string;
    SourceRoot: number;
    Usual: string;
    Temporary: string;
    Scope: string;
    Current: boolean;
    Active: boolean;
  }[];
  Events: { ID: number; Root: number; Group: number; Kind: string; At: number }[];
};
type Delivery = {
  at: number;
  hosts: string[];
  evidence?: { Rule: number; Group: number; Direct: boolean }[];
};
function History({ id, uid }: { id: number; uid: number }) {
  const [range, dates] = useState<{ from?: number; to?: number }>({});
  const { data, busy, error } = useReport<Delivery[]>({ id, uid, mode: 'history', ...range });
  return (
    <Space direction="vertical" style={{ width: '100%' }} size="middle">
      <span className="ar-muted">
        显示全站最近 20 次成功响应中记录的入口。按相邻记录比较，无法据此判断客户端是否实际使用。
      </span>
      <DatePicker.RangePicker
        showTime
        onChange={(datesValue) => dates({ from: datesValue?.[0]?.unix(), to: datesValue?.[1]?.unix() })}
      />
      {busy ? (
        <Spin />
      ) : error ? (
        <Alert type="error" message={error} />
      ) : !data?.length ? (
        <Empty description="所选时间范围内没有下发记录" />
      ) : (
        data.map((row, i) => {
          const prev = data[i + 1];
          const added = prev ? row.hosts.filter((h) => !prev.hosts.includes(h)) : [];
          const removed = prev ? prev.hosts.filter((h) => !row.hosts.includes(h)) : [];
          return (
            <section className="ar-history" key={i}>
              <b>{fmt(row.at)}</b> <span className="ar-muted">{row.hosts.length} 个入口</span>
              <div>
                {row.hosts.map((h) => (
                  <Tag key={h} color={added.includes(h) ? 'green' : undefined}>
                    {added.includes(h) ? '+ ' : ''}
                    {h}
                  </Tag>
                ))}
                {removed.map((h) => (
                  <Tag key={h} color="red">
                    − {h}
                  </Tag>
                ))}
              </div>
              <div>
                {row.evidence?.map((ev) => (
                  <Tag key={ev.Rule} color="blue">
                    组 #{ev.Group} / 规则 #{ev.Rule} · {ev.Direct ? '直发' : '命中'}
                  </Tag>
                ))}
              </div>
              {prev && !added.length && !removed.length && <span className="ar-muted">与上一次入口相同</span>}
            </section>
          );
        })
      )}
    </Space>
  );
}
function UserPath({ id, m, preview }: { id: number; m: Member; preview: boolean }) {
  const { data, busy, error } = useReport<Path>({ id, uid: m.ID, mode: 'path' });
  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <div>
        <b>{m.Email}</b> <Tag>{m.Valid ? '订阅有效' : '订阅无效'}</Tag>
      </div>
      <div>
        地址组 #{id} →{' '}
        {m.BoundGroup
          ? '成员归属 #' + m.BoundGroup
          : m.ByBranch
            ? (m.Rule ? '规则 #' + m.Rule : '节点条件') + ' → 业务分组'
            : m.Rule
            ? '规则 #' + m.Rule + (m.Config ? ' · ' + m.Config : ' · 额外节点')
            : '按节点配置匹配'}
      </div>
      <Routes m={m} address={id} preview={preview} detail />
      <h4>关联分组与父子关系</h4>
      {busy ? (
        <Spin />
      ) : error ? (
        <Alert type="error" message={error} />
      ) : !data?.Groups.length ? (
        <Empty description="暂无关联分组" />
      ) : (
        data.Groups.map((g, i) => (
          <section className="ar-history" key={i}>
            {g.Current ? <Tag color="blue">当前成员</Tag> : <Tag>上级分组</Tag>}{' '}
            {g.Active ? (
              link(g.ID, g.Role, id, preview)
            ) : (
              <>
                #{g.ID} · {role(g.Role)}（历史）
              </>
            )}{' '}
            {g.Name}
            <p>
              {g.Scope === 'global' ? '全站覆盖' : '成员来源 #' + g.SourceRoot + ' · 历史原址 ' + g.Origin} →
              常用 {g.Usual || g.Host}
              {g.Temporary && (
                <>
                  <br />
                  当前临时使用 {g.Temporary}
                </>
              )}
            </p>
            <div className="ar-muted">
              分配归属 #{g.Root} {g.Parent > 0 ? ' · 上级 #' + g.Parent : ''} · 建立于 {fmt(g.At)}
            </div>
          </section>
        ))
      )}
      {!!data?.Changes?.length && (
        <details open>
          <summary>成员入口变更 · 最近 {data.Changes.length} 条</summary>
          <p className="ar-muted">记录分配变动。具体写出时间请查订阅响应记录。</p>
          {data.Changes.map((c) => (
            <section className="ar-history" key={c.ID}>
              <b>
                {fmt(c.At)} · {c.Kind}
              </b>
              <div>
                {c.FromGroup ? '#' + c.FromGroup + ' ' + c.From : '未分配'} →{' '}
                {c.ToGroup ? '#' + c.ToGroup + ' ' + c.To : '退出分配'}
              </div>
              <span className="ar-muted">
                {c.Origin === '*' ? '全站覆盖' : '来源 #' + c.Root + ' · ' + c.Origin}
              </span>
            </section>
          ))}
        </details>
      )}
      <h4>来源组与分配归属组的近期事件</h4>
      <span className="ar-muted">仅列出关联原组已有的记录，组事件不代表该成员在当时发生过迁移。</span>
      {data?.Events?.length ? (
        data.Events.map((e) => (
          <div key={e.ID}>
            {fmt(e.At)} · #{e.Root} / #{e.Group} · {e.Kind}
          </div>
        ))
      ) : (
        <span>未保留相关事件</span>
      )}
    </Space>
  );
}
function Routes({ m, address, preview, health, roles, detail = false }: {
  m: Member;
  address: number;
  preview: boolean;
  health?: Report['Health'];
  roles?: Report['Roles'];
  detail?: boolean;
}) {
  if (m.Outside) return <Tag>无该组节点权限</Tag>;
  if (!m.Valid) return <span className="ar-muted">订阅无效，未计算入口</span>;
  const change = m.Changed && (
    <div className="ar-wrap">切换前后 · {m.Before || '无入口'} → {m.After || '无入口'}</div>
  );
  if (!m.Routes?.length) return <><Tag color="warning">无可见节点</Tag>{change}</>;
  const parts = new Map<string, { r: Route; nodes: Set<string>; seen: Set<string>; last: number }>();
  for (const r of m.Routes) {
    const key = JSON.stringify([r.Host, r.Source, r.GroupID, r.Root, r.ByBranch]);
    const item = parts.get(key) || { r, nodes: new Set<string>(), seen: new Set<string>(), last: 0 };
    if (r.ReceivedAt) {
      item.seen.add(r.Node);
      item.last = Math.max(item.last, r.ReceivedAt);
    }
    item.nodes.add(r.Node);
    parts.set(key, item);
  }
  const explanation: Record<string, string> = {
    直接下发: '使用当前命中的地址规则',
    节点原址: '保留节点自身地址',
    全站分组: '全站分配优先于业务分组',
    业务分组: m.BoundGroup ? '跟随成员归属，换组或换址后自动更新' : '按原入口匹配当前业务分配',
    统一入口: '地址组统一入口优先',
    额外节点: '规则提供额外节点',
  };
  return (
    <>
      {Array.from(parts.values()).map(({ r, nodes, seen, last }, i) => (
        <div className="ar-route" key={i}>
          <b>{r.Host}</b>{' '}
          {health?.[r.Host] && (
            <Tag color={colors[health[r.Host]]}>
              {health[r.Host] === '已删除' ? '监控已删除' : health[r.Host]}
            </Tag>
          )}
          <div>
            {r.ByBranch ? "条件分配" : r.Source} {r.Root > 0 && r.Root !== r.GroupID && <>#{r.Root} → </>}
            {r.GroupID > 0 && link(r.GroupID, roles?.[r.GroupID], address, preview)} · {nodes.size} 个节点
          </div>
          {last > 0 && !preview && (
            <div className="ar-muted">24 小时内有回执 {seen.size}/{nodes.size} 个节点 · 最近 {fmt(last)}</div>
          )}
          {detail && (
            <>
              <div className="ar-muted">{r.ByBranch ? "节点条件命中后跟随现有成员归属，换组或换址后自动更新" : explanation[r.Source]}</div>
              <details>
                <summary>查看节点</summary>
                {[...nodes].join('、')}
              </details>
            </>
          )}
        </div>
      ))}
      {change}
    </>
  );
}
export function Members({
  group,
  preview = false,
  initial = '',
  scope,
  report,
  compact = false,
}: {
  group: Group;
  preview?: boolean;
  initial?: string;
  scope: Scope;
  compact?: boolean;
  report?: Report;
}) {
  const [q, search] = useState(initial),
    [page, go] = useState(1);
  const [selected, choose] = useState<{ m: Member; tab: string }>();
  const [refresh, reload] = useState(0);
  const { data, busy, error } = useReport<{
    Rows: Member[];
    Total: number;
    Page: number;
    Generated: number;
    Health: Report['Health'];
  }>({
    id: group.id,
    revision: report?.Revision || group.revision,
    preview: +preview,
    mode: 'members',
    ...scope,
    q,
    page,
  }, refresh);
  return (
    <Space direction="vertical" style={{ width: '100%' }} size={12}>
      {!compact && (
        <div className="ar-toolbar">
          <Input.Search
            style={{ width: 300, maxWidth: '100%' }}
            defaultValue={initial}
            allowClear
            placeholder="用户 ID、邮箱、入口、来源或 #编号"
            onSearch={(v) => {
              search(v.trim());
              go(1);
            }}
          />
          <span className="ar-muted">
            {scope.filter === '已删除' ? '监控已删除' : scope.filter}{' '}
            {scope.rule ? ' · 规则 #' + scope.rule : ''}{' '}
            {scope.rules ? ' · ' + scope.rules.split(',').length + ' 条规则' : ''}
            {scope.allocation ? ' · 分组 #' + scope.allocation : ''} {scope.host}{' '}
            {data && ' · ' + data.Total.toLocaleString('zh-CN') + ' 人'}
          </span>
        </div>
      )}
      {error && (
        <Alert type="error" message={error} action={<Button onClick={() => reload((n) => n + 1)}>重试</Button>} />
      )}
      {data && report && !report.Snapshot && data.Generated > report.Generated && (
        <span className="ar-muted">明细已于 {fmt(data.Generated)} 重新统计。人数有变化时，请刷新入口列表。</span>
      )}
      <Table<Member>
        size="small"
        loading={busy}
        rowKey="ID"
        dataSource={data?.Rows || []}
        pagination={{
          current: data?.Page || page,
          pageSize: 20,
          total: data?.Total || 0,
          showSizeChanger: false,
          onChange: go,
          showTotal: (n) => n + ' 人',
        }}
        scroll={{ x: 790 }}
        columns={[
          {
            title: '用户 / 邮箱',
            width: 220,
            render: (_, m) => (
              <>
                <strong>#{m.ID}</strong> <Tag>{m.Valid ? '有效' : '订阅无效'}</Tag>
                <div className="ar-muted ar-wrap">{m.Email}</div>
              </>
            ),
          },
          {
            title: '分配依据',
            width: 185,
            render: (_, m) =>
              m.BoundGroup ? (
                <div>
                  成员归属 #{m.BoundGroup}
                  {m.Valid && m.Routes?.length && !m.Routes.some((r) => r.GroupID === m.BoundGroup) ? (
                    <div className="ar-muted">当前由其他来源下发</div>
                  ) : null}
                </div>
              ) : m.ByBranch ? (
                <div>
                  {m.Rule ? '规则 #' + m.Rule : '节点条件'}
                  <div className="ar-muted">跟随业务分组</div>
                </div>
              ) : m.Rule ? (
                <div>
                  规则 #{m.Rule}
                  <div>{m.Config || '额外节点'}</div>
                </div>
              ) : (
                '节点配置'
              ),
          },
          { title: '最终入口 / 来源', render: (_, m) => <Routes m={m} address={group.id} preview={preview} health={data?.Health || report?.Health} roles={report?.Roles} /> },
          {
            title: '详情',
            width: 168,
            render: (_, m) => (
              <Space size={4}>
                <Button type="link" size="small" onClick={() => choose({ m, tab: 'path' })}>
                  路径
                </Button>
                <Button type="link" size="small" onClick={() => choose({ m, tab: 'history' })}>
                  下发历史
                </Button>
              </Space>
            ),
          },
        ]}
      />
      {selected && (
        <Drawer
          open
          onClose={() => choose(undefined)}
          width="min(600px, 100vw)"
          title={'用户 #' + selected.m.ID + ' · ' + group.name}
        >
          {preview && <Alert type="info" message="下发结果按启用状态预览，成员关系和历史均为原始记录。" />}
          <Tabs
            defaultActiveKey={selected.tab}
            items={[
              { key: 'path', label: '入口路径', children: <UserPath id={group.id} m={selected.m} preview={preview} /> },
              { key: 'history', label: '下发历史', children: <History id={group.id} uid={selected.m.ID} /> },
            ]}
          />
        </Drawer>
      )}
    </Space>
  );
}
export function GlobalSearch({ groups, current }: { groups: Group[]; current: Group }) {
  const [input, setInput] = useState('');
  const [query, search] = useState<string>();
  const [all, across] = useState(false);
  const [filter, apply] = useState('全部账号');
  const submit = (q: string) => {
    const text = q.trim();
    search(text);
    setInput(text);
    apply(text ? '全部账号' : '有效订阅');
    across(!Number(current.enabled));
  };
  const scope = all ? groups.filter((g) => !!Number(g.enabled)) : [current];
  return (
    <>
      <Input.Search
        className="ar-user-find"
        allowClear
        aria-label="查用户"
        placeholder="查用户 ID 或邮箱"
        value={input}
        onChange={(e) => setInput(e.target.value)}
        onSearch={(v, _, info) => {
          if (info?.source !== 'clear') submit(v);
        }}
      />
      {query !== undefined && (
        <Drawer
          open
          width="min(1090px, 100vw)"
          title={'用户查询 · ' + (all ? '全部启用组' : current.name)}
          onClose={() => search(undefined)}
        >
          <Space direction="vertical" style={{ width: '100%' }} size="middle">
            <div className="ar-toolbar">
              <Input.Search
                allowClear
                style={{ width: 285, maxWidth: '100%' }}
                defaultValue={query}
                placeholder="用户 ID、邮箱、入口或 #编号"
                onSearch={(q) => search(q.trim())}
              />
              <Select
                value={filter}
                aria-label="用户范围"
                style={{ minWidth: 118 }}
                onChange={apply}
                options={[
                  '全部账号',
                  '有效订阅',
                  '直发',
                  '分组覆盖',
                  '近24小时分组回执',
                  '其他来源',
                  '已绑定成员',
                  '按成员下发',
                  '按条件下发',
                  '成员被覆盖',
                  '回退用户',
                  '节点原址',
                  '无可见节点',
                ].map((value) => ({
                  value,
                  label:
                    value === '分组覆盖'
                      ? '分组下发'
                      : value === '节点原址'
                        ? '沿用节点默认地址'
                        : value === '已绑定成员'
                          ? '已归组账号（含订阅无效）'
                          : value,
                }))}
              />
              {groups.length > 1 && !!current.enabled && (
                <Select
                  aria-label="查询地址组"
                  style={{ minWidth: 130 }}
                  value={all ? 'all' : 'current'}
                  onChange={(v) => across(v === 'all')}
                  options={[
                    { label: current.name, value: 'current' },
                    { label: '全部启用组', value: 'all' },
                  ]}
                />
              )}
            </div>
            {!scope.length && <Empty description="暂无启用的地址组" />}
            {scope.map((g) => (
              <section key={g.id}>
                {all && (
                  <h4>
                    {g.name} · #{g.id}
                  </h4>
                )}
                <Members
                  key={JSON.stringify([g.id, filter, query])}
                  group={g}
                  compact
                  initial={query}
                  scope={{ filter }}
                />
              </section>
            ))}
          </Space>
        </Drawer>
      )}
    </>
  );
}
