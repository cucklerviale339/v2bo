import React, { useState } from 'react';
import {
  Alert,
  Button,
  Drawer,
  Empty,
  Input,
  Select,
  Segmented,
  Space,
  Spin,
  Tag,
  Table,
  Typography,
  Tabs,
  Tooltip,
  message,
} from 'antd';
import { apiPost } from '../lib/api';
import { useReport, link, fmt, colors, opts, type Group, type Report, type State } from './AddressShared';
import { Members, type Scope } from './AddressMembers';
import { checkCategory, healthText, filterEntrances } from './AddressModel';
import { Overlaps } from './AddressChange';

type Owner = { Group: number; Rule: number; Kind: string; Enabled: boolean; Name: string };
type Entry = {
  Host: string;
  Health: string;
  Users: number;
  Direct: number;
  Port: number;
  Origins?: { Group: number; Conditional: boolean; Nodes: string[] }[];
  Owners?: Owner[];
  Links?: { Group: number; Root: number; Kind: string; Members: number }[];
  Groups?: number[];
};
type Issue = { Kind: string; Host: string; Label: string; Group: number; Rule: number; Count: number };
type All = { Hosts: Entry[]; Issues: Issue[]; At: number; Snapshot: number; Groups: number; Users: number };
type Carrier = { ID: number; Name: string; Carrier: string };
type Sample = { ok: boolean; at: number; port: number; seq: number };
type Day = { Day: number; Hits: number; Directs: number };
export function entryNumberSources(row: Entry, needle: string) {
  if (!/^#[1-9]\d*$/.test(needle)) return [];
  const n = Number(needle.slice(1));
  if (!Number.isSafeInteger(n)) return [];
  const sources: string[] = [];
  if (row.Groups?.includes(n) || row.Owners?.some(x => x.Group === n) || row.Origins?.some(x => x.Group === n))
    sources.push('地址组 ' + needle);
  if (row.Owners?.some(x => x.Rule === n)) sources.push('规则 ' + needle);
  const allocations = row.Links?.filter(x => x.Group === n) ?? [];
  if (allocations.length) {
    const kinds = [...new Set(allocations.map(x => x.Kind).filter(Boolean))];
    sources.push('分配 ' + needle + (kinds.length ? '（' + kinds.join('、') + '）' : ''));
  }
  if (row.Links?.some(x => x.Root === n && x.Group !== n)) sources.push('原始组 ' + needle);
  return sources;
}
export function matchesEntryNumber(row: Entry, needle: string) {
  return entryNumberSources(row, needle).length > 0;
}
function Samples({ id, host, probe }: { id: number; host: string; probe: number }) {
  const { data, busy, error } = useReport<Sample[]>({ mode: 'samples', id, host, probe });
  if (error) return <Alert type="error" message={error} />;
  if (busy) return <Spin />;
  if (!data?.length) return <span className="ar-muted">未保留探针历史样本</span>;
  const first = data.findIndex((s, i) => s.ok || (i > 0 && data[i - 1].seq !== s.seq + 1));
  return (
    <>
      <div>最近成功 {fmt(data.find((l) => l.ok)?.at)}</div>
      <div>最近失败 {fmt(data.find((l) => !l.ok)?.at)}</div>
      <div>本轮连续失败 {first < 0 ? '≥' + data.length : first} 次</div>
      <div className="ar-points">
        {[...data].reverse().map((s, i) => (
          <Tooltip key={i} title={fmt(s.at) + ' · ' + s.port + ' · ' + (s.ok ? '成功' : '失败')}>
            <i className={s.ok ? 'ok' : 'failed'} />
          </Tooltip>
        ))}
      </div>
      <div className="ar-muted">当前监控版本和端口 · {data.length} 条样本 · 左早右晚</div>
    </>
  );
}
export function ProbeDrawer({
  id,
  host,
  report,
  close,
}: {
  id: number;
  host: string;
  report: Report;
  close: () => void;
}) {
  const monitor = report.Monitors[host];
  const { data, busy, error } = useReport<Carrier[]>({ mode: 'carriers', id });
  const [changes, save] = useState<Record<number, string>>({}),
    [saving, wait] = useState(0);
  const map = {
    ...report.Carriers,
    ...Object.fromEntries((data || []).map((row) => [row.ID, row.Carrier])),
    ...changes,
  };
  const setCarrier = async (probe: number, carrier: string) => {
    wait(probe);
    try {
      await apiPost('/server/address/manage', { operation: 'carrier', mode: 'apply', probe, carrier });
      save((v) => ({ ...v, [probe]: carrier }));
      message.success('已保存探针分类');
    } catch (e: any) {
      message.error(e.message);
    } finally {
      wait(0);
    }
  };
  const carrier = (s: State) => map[s.probe_id] || '未标注';
  const label = (s: State) =>
    !s.online ? '离线' : s.stale || s.success === null ? '数据不足' : s.success ? '正常' : '异常';
  const results = monitor?.states || [];
  return (
    <Drawer open width={580} onClose={close} title={host + ' · 探针详情'}>
      <Space wrap>
        <Tag color={colors[report.Health[host]]}>
          {report.Health[host] === '已删除' ? '监控已删除' : report.Health[host]}
        </Tag>
        <span>关联有效用户 {report.Hosts[host]?.Total || 0} 人</span>
        <span>检测端口 {monitor?.id ? monitor.check_port : '—'}</span>
        {report.Snapshot > 0 && <span className="ar-muted">数据截至 {fmt(report.Snapshot)}</span>}
      </Space>
      <Tabs
        items={[
          {
            key: 'status',
            label: '检测结果',
            children: (
              <>
                {['电信', '联通', '移动', '其他', '未标注'].map((k) => {
                  const states = results.filter((s) => carrier(s) === k);
                  return (
                    <section key={k} className="ar-probe">
                      <b>{k}</b>{' '}
                      <span className="ar-muted">{states.length ? states.length + ' 个探针' : '无对应探针'}</span>
                      {states.map((st) => (
                        <div className="ar-history" key={st.probe_id}>
                          <b>{st.probe_name}</b> <Tag color={colors[label(st)]}>{label(st)}</Tag>
                          {st.latency_ms != null && <span>{st.latency_ms} ms</span>} <span>{st.resolved_ip}</span>
                          <p>最后上报 {fmt(st.reported_at)}</p>
                          <Samples id={id} host={host} probe={st.probe_id} />
                        </div>
                      ))}
                    </section>
                  );
                })}
              </>
            ),
          },
          ...(!report.Preview
            ? [
                {
                  key: 'carrier',
                  label: '运营商分类',
                  children: (
                    <>
                      <p>按已知线路手工标注。只影响统计显示，所有入口共用该标注。</p>
                      {busy && <Spin />}
                      {error && <Alert type="error" message={error} />}
                      {data?.map((row) => (
                        <div key={row.ID} className="ar-between ar-history">
                          <span>
                            #{row.ID} {row.Name}
                          </span>
                          <Select
                            aria-label={'运营商 ' + row.Name}
                            style={{ width: 140 }}
                            loading={saving === row.ID}
                            disabled={!!saving}
                            value={map[row.ID] ?? row.Carrier}
                            onChange={(v) => setCarrier(row.ID, v)}
                            options={[{ label: '未标注', value: '' }, ...opts(['电信', '联通', '移动', '其他'])]}
                          />
                        </div>
                      ))}
                    </>
                  ),
                },
              ]
            : []),
        ]}
      />
    </Drawer>
  );
}
export function Trend({ id, rule }: { id: number; rule: number }) {
  const { data, busy, error } = useReport<Day[]>({ mode: 'trend', id, rule });
  if (error) return <Alert type="error" message={error} />;
  if (busy) return <Spin />;
  if (!data?.length) return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="近 30 天暂无规则下发记录" />;
  const peak = Math.max(1, ...data.map((d) => d.Hits));
  return (
    <section>
      <h4>近 30 天 · 命中与直发次数</h4>
      <span className="ar-muted">按北京时间分日，仅展示有记录的日期。每次响应同一规则只计一次。</span>
      {data.map((v) => (
        <div className="ar-bars" key={v.Day}>
          <span>{new Date(v.Day * 86400000).toISOString().slice(5, 10)}</span>
          <div>
            <i style={{ width: (v.Hits / peak) * 100 + '%' }} />
            <i style={{ width: (v.Directs / peak) * 100 + '%' }} />
          </div>
          <span>
            命中 {v.Hits} · 直发 {v.Directs}
          </span>
        </div>
      ))}
    </section>
  );
}
function IssueDetails({ issue, groups, close }: { issue: Issue; groups: Group[]; close: () => void }) {
  const { data: d, error, busy } = useReport<Report>({ id: issue.Group });
  const group = groups.find((g) => g.id === issue.Group);
  const memberFilter = ['未监控', '已删除', '数据不足', '异常', '局部异常', '无可见节点', '未命中'].includes(issue.Kind);
  const [probe, show] = useState('');
  return (
    <Drawer open width="80%" onClose={close} title={issue.Label + ' · ' + issue.Kind}>
      {busy && <Spin />}
      {error && <Alert type="error" message={error} />}
      {d && group && (
        <>
          {issue.Kind === '优先级重叠' && (
            <Overlaps rows={(d.Conflicts || []).filter((c) => c.Rule === issue.Rule)} />
          )}
          {issue.Kind === '恢复依赖' && (
            <div className="ar-history">
              关联分组
              {Array.from(
                new Set([
                  ...(d.RuleRecovery ? d.RuleRecovery[issue.Rule] || [] : d.Recovery[issue.Host] || []),
                  ...Object.keys(d.Rules[issue.Rule]?.Dependencies || {}).map(Number),
                ]),
              ).map((id) => (
                <Tag key={id}>{link(id, d.Roles[id], issue.Group)}</Tag>
              ))}
            </div>
          )}
          {memberFilter && issue.Host && (
            <Button style={{ marginBottom: 12 }} onClick={() => show(issue.Host)}>
              查看探针 · {issue.Host}
            </Button>
          )}
          {issue.Kind === '优先级重叠' ? (
            <div className="ar-muted">上述 ID 优先命中其他规则，计入优先规则的有效人数。</div>
          ) : (
            <Members
              group={group}
              report={d}
              scope={{
                filter: memberFilter ? issue.Kind : '有效订阅',
                rule: issue.Rule || undefined,
                host: memberFilter ? issue.Host : undefined,
              }}
            />
          )}
          {probe && <ProbeDrawer id={group.id} report={d} host={probe} close={() => show('')} />}
        </>
      )}
    </Drawer>
  );
}
export function Overview({
  groups,
  initial,
  initialQuery = '',
  close,
}: {
  groups: Group[];
  initial: string;
  initialQuery?: string;
  close: () => void;
}) {
  const [view, switchTo] = useState(initial),
    [filter, select] = useState('全部'),
    [query, search] = useState(initialQuery);
  const [coverage, setCoverage] = useState('live');
  const [issue, open] = useState<Issue>(),
    [entry, choose] = useState<Entry>();
  const [refresh, update] = useState(0);
  const { data: d, error, busy } = useReport<All>({ mode: 'overview', id: 0 }, refresh);
  const needle = query.trim().toLowerCase();
  const byNumber = /^#[1-9]\d*$/.test(needle);
  const section = view === 'issues' ? '下发异常' : view === 'monitor' ? '监控缺失' : '配置检查';
  const issues = (d?.Issues || [])
    .filter((x) => checkCategory(x.Kind) === section)
    .filter((x) => byNumber
      ? x.Group === Number(needle.slice(1)) || x.Rule === Number(needle.slice(1))
      : !needle || [x.Host, x.Label, x.Kind, groups.find(g => g.id === x.Group)?.name].join(' ').toLowerCase().includes(needle));
  const entries = (d?.Hosts || []).filter(
    (x) => byNumber ? matchesEntryNumber(x, needle) :
      !needle ||
      [
        x.Host,
        ...(x.Groups || []).map((id) => '#' + id + ' ' + (groups.find((g) => g.id === id)?.name || '')),
        ...(x.Owners || []).map((o) => o.Name + ' #' + o.Group + (o.Rule ? ' #' + o.Rule : '')),
        ...(x.Origins || []).map((o) =>
          [groups.find((g) => g.id === o.Group)?.name, '#' + o.Group, '节点原址', o.Nodes.join(' ')].join(' '),
        ),
        ...(x.Links || []).map((l) => '#' + l.Group + ' #' + l.Root),
      ]
        .join(' ')
        .toLowerCase()
        .includes(needle),
  );
  const shown = filterEntrances(entries, coverage, needle);
  const categories = Array.from(new Set(issues.map((x) => x.Kind)));
  const list = issues.filter((x) => filter === '全部' || x.Kind === filter);
  const ruleNames = (r: Entry) =>
    (r.Owners || []).map((o, i) => (
      <div key={i}>
        {o.Name} · {o.Rule ? '#' + o.Rule + ' ' : ''}
        {o.Kind} {!o.Enabled && <Tag>停用</Tag>}
      </div>
    ));
  const originNames = (r: Entry, details = false) =>
    (r.Origins || []).map((o) => {
      const g = groups.find((g) => g.id === o.Group);
      const title = (
        <>
          {g?.name || '#' + o.Group} · 节点原址{o.Conditional ? '（有条件）' : ''} · {o.Nodes.length} 个节点{' '}
          {g && !g.enabled && <Tag>地址组停用</Tag>}
        </>
      );
      return details ? (
        <details className="ar-history" key={o.Group}>
          <summary>{title}</summary>
          <div className="ar-wrap">{o.Nodes.join('、')}</div>
        </details>
      ) : (
        <div key={o.Group}>{title}</div>
      );
    });
  const groupNames = (r: Entry) =>
    (r.Links || []).map((l, i) => (
      <div key={i}>
        {l.Kind} {l.Root > 0 && l.Root !== l.Group && <>#{l.Root} → </>}
        {link(l.Group, undefined, r.Groups?.length === 1 ? r.Groups[0] : 0)} · 可见在册 {l.Members} 人
      </div>
    ));
  return (
    <Drawer
      open
      width="90%"
      onClose={close}
      title="跨组入口管理"
      extra={
        <Button onClick={() => update(refresh + 1)} disabled={busy}>
          刷新
        </Button>
      }
    >
      {busy && <Spin />}
      {error && <Alert type="error" message={error} />}
      {d && (
        <>
          <Space wrap>
            <b>{d.Groups} 个启用组</b>
            <span>{d.Users.toLocaleString()} 位有效用户 · 跨组去重</span>
            {d.Snapshot > 0 && <span className="ar-muted">数据截至 {fmt(d.Snapshot)}</span>}
          </Space>
          <Tabs
            activeKey={view}
            onChange={(v) => {
              switchTo(v);
              search('');
              select('全部');
            }}
            items={[
              { key: 'hosts', label: '跨组入口' },
              ...['下发异常', '监控缺失', '配置检查'].map((k, i) => ({
                key: ['issues', 'monitor', 'config'][i],
                label: k + ' · ' + (d.Issues || []).filter((x) => checkCategory(x.Kind) === k).length,
              })),
            ]}
          />
          <div className="ar-toolbar">
            <Input
              allowClear
              placeholder="域名、IP、地址组或 #编号"
              value={query}
              onChange={(e) => {
                search(e.target.value);
                select('全部');
              }}
              style={{ width: 288 }}
            />
            {view === 'hosts' && !needle && (
              <Segmented
                aria-label="按预计下发人数筛选入口"
                value={coverage}
                onChange={(key) => setCoverage(String(key))}
                options={[
                  { label: '当前下发 ' + shown.live, value: 'live' },
                  { label: '暂无下发 ' + shown.reserve, value: 'reserve' },
                ]}
              />
            )}
            {view !== 'hosts' ? (
              <Select
                aria-label="问题类型"
                style={{ width: 188 }}
                value={filter}
                onChange={select}
                options={['全部', ...categories].map((k) => ({
                  value: k,
                  label:
                    healthText(k) +
                    ' · ' +
                    (k === '全部' ? issues.length : issues.filter((x) => x.Kind === k).length),
                }))}
              />
            ) : null}
          </div>
          {view === 'hosts' ? (
            <>
              <p className="ar-muted">
                {needle
                  ? '已搜索全部入口，含暂无下发的配置。人数按整个地址跨组去重。编号只筛选关联入口。'
                  : coverage === 'live'
                    ? '按启用地址组的有效订阅统计，同一入口跨组去重。搜索可查保留配置。'
                    : '当前没有有效订阅预计收到这些地址。保留配置可能用于续订、条件选址和故障恢复。'}
              </p>
              <Table
                size="small"
                key={coverage + '/' + needle}
                rowKey="Host"
                scroll={{ x: 940 }}
                dataSource={shown.selected}
                pagination={{ pageSize: 12, showSizeChanger: false }}
                columns={[
                  {
                    title: '入口 / 监控',
                    width: 225,
                    render: (_, r) => (
                      <>
                        <b>{r.Host}</b>
                        {byNumber && <div className="ar-muted">{entryNumberSources(r, needle).join(' · ')}</div>}
                        <div>
                          <Tag color={colors[r.Health]}>{r.Health === '已删除' ? '监控已删除' : r.Health}</Tag>
                          {r.Port ? '端口 ' + r.Port : ''}
                        </div>
                      </>
                    ),
                  },
                  {
                    title: '配置来源',
                    render: (_, r) =>
                      [
                        r.Owners?.length ? r.Owners.length + ' 条配置' : '',
                        r.Origins?.length
                          ? '节点原址 · ' + r.Origins.reduce((t, o) => t + o.Nodes.length, 0) + ' 个节点'
                          : '',
                      ]
                        .filter(Boolean)
                        .join(' · ') || '—',
                  },
                  {
                    title: '关联分组',
                    render: (_, r) => (r.Links?.length ? new Set(r.Links.map((l) => l.Group)).size + ' 组' : '—'),
                  },
                  { title: '入口预计人数', width: 130, dataIndex: 'Users', sorter: (a, b) => a.Users - b.Users },
                  { title: '规则直发', width: 94, dataIndex: 'Direct' },
                  {
                    title: '核查',
                    width: 130,
                    render: (_, r) => (
                      <Button size="small" type="link" aria-label={r.Host + (r.Users ? ' 查看入口用户' : ' 查看关联配置')} onClick={() => choose(r)}>
                        {r.Users
                          ? '查看入口用户'
                          : r.Owners?.length || r.Links?.length || r.Origins?.length
                            ? '依赖详情'
                            : '检查配置'}
                      </Button>
                    ),
                  },
                ]}
              />
            </>
          ) : (
            <>
              <p className="ar-muted">
                {view === 'issues'
                  ? '只列出探针报告失败或用户没有可见节点的情况。监控数据不全的入口无法判定。'
                  : view === 'monitor'
                    ? '监控已删除、未监控或数据不足时，入口可用性未知。'
                    : '分组覆盖和恢复依赖可能是正常配置。各项可重叠，请核对后再调整规则。'}
              </p>
              <Table
                size="small"
                key={JSON.stringify([view, filter, needle])}
                rowKey={(r) => JSON.stringify([r.Group, r.Rule, r.Host, r.Kind])}
                scroll={{ x: 770 }}
                dataSource={list}
                locale={{
                  emptyText: (
                    <Empty
                      image={Empty.PRESENTED_IMAGE_SIMPLE}
                      description={
                        needle || filter !== '全部'
                          ? '没有符合条件的结果'
                          : view === 'issues'
                            ? '没有已确认的下发异常，监控缺失请单独查看'
                            : '暂无相关记录'
                      }
                    />
                  ),
                }}
                pagination={{ pageSize: 15, showSizeChanger: false }}
                columns={[
                  {
                    title: '类型',
                    render: (_, x) => (
                      <Tag color={colors[x.Kind] || 'blue'}>{x.Kind === '已删除' ? '监控已删除' : x.Kind}</Tag>
                    ),
                  },
                  { title: '地址组 / 规则', dataIndex: 'Label' },
                  { title: '入口', render: (_, r) => r.Host || '—' },
                  { title: '关联有效用户', dataIndex: 'Count', sorter: (a, b) => a.Count - b.Count },
                  {
                    title: '核查',
                    render: (_, x) => (
                      <Button size="small" type="link" onClick={() => open(x)}>
                        查看详情
                      </Button>
                    ),
                  },
                ]}
              />
            </>
          )}
        </>
      )}
      {issue && <IssueDetails issue={issue} groups={groups} close={() => open(undefined)} />}
      {entry && (
        <Drawer open width="80%" onClose={() => choose(undefined)} title={entry.Host + ' · 关联信息'}>
          <Alert
            type="info"
            message={'整个入口预计下发 ' + entry.Users.toLocaleString() + ' 人 · 规则直发 ' + entry.Direct.toLocaleString() + ' 人'}
            description={
              entry.Origins?.length
                ? '原址是节点自身的配置。地址规则、分组或客户端条件可能改变最终入口，不能只凭当前人数删除。'
                : '移除前请核查配置、分组和原入口恢复关系。'
            }
          />
          <div className="ar-history">
            {(entry.Groups?.length ?? 0) > 1 && (
              <p>入口总人数跨地址组去重。下方分组分别统计，同一人可能在多组出现。</p>
            )}
            {byNumber && <p>编号匹配了{entryNumberSources(entry, needle).join('、')}。下方列出此入口的全部关联。{!!entry.Links?.length && '点击分配编号可单独核对该组。'}</p>}
            {ruleNames(entry)}
            {originNames(entry, true)}
            {groupNames(entry)}
          </div>
          {(entry.Groups || [])
            .map((id) => groups.find((g) => g.id === id))
            .filter((g): g is Group => !!g)
            .map((g) => (
              <section key={g.id}>
                <h4>
                  {g.name} · #{g.id}
                </h4>
                <Members group={g} scope={{ filter: '有效订阅', host: entry.Host }} />
              </section>
            ))}
        </Drawer>
      )}
    </Drawer>
  );
}
