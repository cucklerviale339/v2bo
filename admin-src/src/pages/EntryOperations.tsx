import React, { useEffect, useRef, useState } from 'react';
import {
  Alert,
  Button,
  Checkbox,
  Drawer,
  Empty,
  Input,
  InputNumber,
  Modal,
  Segmented,
  Select,
  Space,
  Spin,
  Table,
  Tag,
  Tooltip,
  message,
} from 'antd';
import {
  ArrowRightOutlined,
  HistoryOutlined,
  LeftOutlined,
  ReloadOutlined,
  RightOutlined,
  SearchOutlined,
  SettingOutlined,
  SwapOutlined,
  ToolOutlined,
} from '@ant-design/icons';
import { apiGet, apiJsonPost, unwrapData } from '../lib/api';
import { fmt, role, type Report } from './AddressShared';
import { nfmt } from './AddressModel';
import type { Scope } from './AddressMembers';
import DispatchInvestigationPanel from './DispatchInvestigationPanel';
import './EntryOperations.css';

const endpoint = '/server/address/operations';
type Allocation = {
  Feedback?: boolean;
  Usual: string;
  Temporary: string;
  OriginalHealth: string;
  HealthDetail: string;
  ReadyToReturn: boolean;
  Dormant: boolean;
  Empty?: boolean;
  Removable?: boolean;
  RemovalBlock?: string;
  Fixed?: { Address: number; Name: string; Count: number }[];
  Conflict: number;
  Coverage?: { Reason: string; Destination: string; Count: number }[];
  ID: number;
  Root: number;
  Port: number;
  ReviewAt: number;
  Event: number;
  Host: string;
  Name: string;
  Scope: string;
  Role: string;
  Policy: string;
  Health: string;
  Original: string;
  Reason: string;
  Note: string;
  Roster: number;
  Protected?: boolean;
  Effective: number;
  Current: number;
  Nodes?: { Node: string; Count: number }[];
  Hidden: number;
  Inactive: number;
  Covered: number;
  Roots: Record<string, number>;
  Ordinary: boolean;
  Maintained: boolean;
  Due: boolean;
  Related: boolean;
};
type Incident = {
  Parent: number;
  Temporary: boolean;
  ID: number;
  Group: number;
  Root: number;
  At: number;
  Marked: number;
  Closed: number;
  Kind: string;
  Host: string;
  Complete: boolean;
};
type Plan = {
  Removal?: { Groups: number[]; Links: number; Roots: number; Protected: boolean; Repair?: number[] };
  Linked?: number[];
  MonitorBefore?: number;
  MonitorAfter?: number;
  Group: number;
  Destination: number;
  Event: number;
  At: number;
  ReviewAt: number;
  ID: number;
  Action: string;
  From: string;
  To: string;
  Revision: string;
  Blocked: string;
  Roster: number;
  Effective: number;
  Selected: number;
  Nodes: number;
  Later: number;
  Pending: number;
  Skipped: number;
  Relationships: number;
  Reasons: Record<string, number>;
  Committed: boolean;
};
type Check = Plan & {
  Legacy: boolean;
  Differences?: Record<string, number>;
  Expected: number;
  Match: number;
  Responded: number;
  Partial: number;
  Waiting: number;
  Drift: number;
  Superseded: number;
  Health: string;
};
type Issue = { Group: number; Event: number; Host: string; Reason: string; Count: number };
type Board = {
  Temporary: number;
  Unknown: number;
  Zero: number;
  At: number;
  Snapshot: number;
  Write: boolean;
  Groups: Allocation[];
  Origins?: Record<string, { Members: number; Groups: number }>;
  Issues: Issue[];
  Events: Incident[];
  Changes: Check[];
  Pool: { id: number; ip: string; port: number }[];
  More: boolean;
};
type Intent = { action: string; group: number; event?: number; targets?: number[] };
type Common = { address: number; changed: () => void };
const titles: Record<string, string> = {
  deleteEmpty: '删除空组',
  deleteUnused: '删除零下发组',
  batch: '只换当前这批',
  whole: '更换整组地址',
  maintain: '开始维护',
  temporary: '自动临时切换',
  return: '恢复原入口',
  keep: '保留当前入口并结束维护',
  mark: '标记服务器故障',
  restore: '恢复故障前分配',
  dismiss: '保留现状并结束复核',
};
const kinds: Record<string, string> = {
  filtered: '已筛选',
  bisected: '已二分',
  no_pulls: '无人拉取换址',
  recovered: '整组转移',
  observation_repaired: '补发入口',
  whitelist_failed_over: '白名单转移',
  whitelist_bisected: '白名单二分',
};

function useBoard(address: number, group = 0, before = 0, refresh = 0, search = '', eventsOnly = false) {
  const [data, set] = useState<Board>(),
    [error, fail] = useState(''),
    [tick, update] = useState(0);
  useEffect(() => {
    let live = true;
    const request = new AbortController();
    set(undefined);
    fail('');
    apiGet(
      endpoint,
      { address, group, before, search, events_only: eventsOnly ? 1 : 0, detail_only: group ? 1 : 0 },
      { signal: request.signal, cache: 'no-store' },
    )
      .then((res) => {
        if (live) set(unwrapData(res) as Board);
      })
      .catch((e) => {
        if (live) fail(e.message || '读取失败');
      });
    return () => {
      live = false;
      request.abort();
    };
  }, [address, group, before, tick, refresh, search, eventsOnly]);
  const reload = () => update((n) => n + 1);
  return {
    data,
    reload,
    loading: error ? (
      <Alert type="error" message={error} action={<Button onClick={reload}>重试</Button>} />
    ) : (
      <div className="ar-loading">
        <Spin />
        正在核对分配…
      </div>
    ),
  };
}

export function entryCommand(
  intent: Intent,
  address: number,
  pool: number,
  root: number,
  hours: number,
  note: string,
  partial: boolean,
  chain = false,
  rebind = false,
) {
  const { action, group, event } = intent;
  return {
    Action: action,
    Group: group,
    ...(action === 'deleteUnused' ? { Targets: intent.targets || [] } : {}),
    Event: action === 'deleteUnused' ? 0 : event || 0,
    Address: action === 'batch' ? address : 0,
    Root: action === 'batch' ? root : 0,
    Pool: ['batch', 'whole', 'maintain'].includes(action) ? pool : 0,
    Hours: action === 'maintain' ? hours : 0,
    Note: action === 'deleteUnused' ? '' : note.trim(),
    Partial: action === 'restore' && partial,
    ...(action === 'mark' && chain ? { Chain: true } : {}),
    ...(action === 'return' && rebind ? { Rebind: true } : {}),
  };
}
const requestID = () =>
  Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, '0')).join('');

function EntryConfirmation({
  intent,
  address,
  data,
  allocation,
  close,
  changed,
}: Common & { intent: Intent; data: Board; allocation?: Allocation; close: () => void }) {
  const [action, mode] = useState(intent.action),
    [pool, select] = useState(0),
    [root, source] = useState(0),
    [hours, duration] = useState(2);
  const [note, explain] = useState(''),
    [partial, allowPartial] = useState(false),
    [chain, allowChain] = useState(false),
    [rebind, allowRebind] = useState(false);
  const [busy, wait] = useState(false),
    [error, fail] = useState(''),
    [plan, review] = useState<Plan>();
  const token = useRef('');
  const pending = useRef(false);
  const deleting = action === 'deleteUnused';
  const switching = action === 'batch' || action === 'whole';
  const maintenance = action === 'maintain';
  const marking = action === 'mark' || action === 'dismiss';
  const cmd = entryCommand({ ...intent, action }, address, pool, root, hours, note, partial, chain, rebind);
  const ready = !!plan?.Revision && !plan.Blocked && (!deleting || matchesRemoval(intent.targets, plan));
  const reset = () => {
    review(undefined);
    fail('');
    token.current = '';
  };
  const submit = async (confirmed = false) => {
    if (pending.current || !data.Write) return;
    const applying = confirmed && ready;
    pending.current = true;
    try {
      wait(true);
      fail('');
      const result = unwrapData(
        await apiJsonPost(endpoint, {
          ...cmd,
          Mode: applying ? 'apply' : 'preview',
          Revision: applying ? plan?.Revision : '',
          Request: applying ? token.current : '',
        }),
      ) as Plan;
      if (applying) {
        if (!result.Committed) throw new Error('保存结果待核对，请刷新变更记录');
        if (deleting && !matchesRemoval(intent.targets, result)) throw new Error('请刷新变更核对，确认已删除的组号');
        message.success((deleting ? '已删除 ' + result.Removal!.Groups.length + ' 个零下发组' : '已保存并核对预计下发') + ' · 变更 #' + result.ID);
        changed();
      } else {
        if (deleting && !result.Blocked && !matchesRemoval(intent.targets, result)) throw new Error('组号已变化，请重新核对');
        token.current = requestID();
        review(result);
      }
    } catch (e: any) {
      if (deleting) reset();
      fail(e.message || '核对失败，请重试');
    } finally {
      pending.current = false;
      wait(false);
    }
  };
  // Preview on open. Only an explicit click on the reviewed, exact set can write.
  useEffect(() => {
    if (intent.action === 'deleteUnused' && data.Write) void submit();
  }, [intent]);
  const empty = switching && (!pool || (action === 'batch' && (!address || !allocation?.Current)));
  const disabled = empty || ((maintenance || marking || rebind) && !note.trim()) || !data.Write;
  return (
    <Modal
      open
      zIndex={1500}
      title={switching ? '更换入口' : titles[action]}
      width={520}
      onCancel={close}
      closable={!busy}
      maskClosable={false}
      keyboard={!busy}
      footer={
        <Space>
          <Button disabled={busy} onClick={ready && !deleting ? reset : close}>
            {ready && !deleting ? '返回修改' : '取消'}
          </Button>
          <Button type="primary" danger={deleting && ready} loading={busy} disabled={disabled} onClick={() => void submit(ready)}>
            {deleting ? (ready ? '确认删除 ' + plan!.Removal!.Groups.length + ' 组' : busy ? '核对中' : '重新核对') :
              ready ? '确认' + titles[action] : '核对影响'}
          </Button>
        </Space>
      }
    >
      <div className="eo-form">
        {deleting ? (
          <div className="eo-form">
            <div className="eo-caption">
              {intent.targets?.length === 1 ? '删除分组' : '本次删除范围（含所有分页）'} · {intent.targets?.map(id => '#' + id).join('、')}
            </div>
            {plan?.Blocked && <Alert type="warning" showIcon message={plan.Blocked} />}
            {!plan && busy && <span>正在核对全站下发和分组依赖…</span>}
            {ready && plan?.Removal && (
              <>
                <Alert type="warning" showIcon message="全站有效下发为 0，删除后无法撤销"
                  description={<>将一并解除 {nfmt(plan.Relationships)} 条分组关系和 {nfmt(plan.Removal.Links)} 条地址组成员绑定。
                    {!!plan.Removal.Roots && <span>涉及 {plan.Removal.Roots} 个原始组，删除后不再接收新成员。</span>}
                    {!!plan.Removal.Repair?.length && <span>同时取消 {plan.Removal.Repair.map(id => '#' + id).join('、')} 的待补发标记。</span>}
                  </>} />
                <div>保留其他分组、统一入口、节点、监控和解析。续费或解除限制后，按剩余分配和默认地址下发。</div>
                <div className="eo-caption">
                  {plan.Removal.Protected && '受保护的规则保持不变。'}同一监控配置不会自动重建已删组，修改监控后可重新发现。
                </div>
              </>
            )}
          </div>
        ) : (
          <div className="eo-caption">
            {intent.event ? '事件 #' + intent.event + ' · ' : ''}分配 #{intent.group}
            {allocation ? ' · ' + allocation.Host : ''}
          </div>
        )}
        {!ready && !deleting && (
          <fieldset disabled={busy}>
            {switching && (
              <Segmented
                block
                value={action}
                disabled={busy}
                options={['batch', 'whole'].map((value) => ({ value, label: titles[value] }))}
                onChange={(value) => {
                  mode(String(value));
                  source(0);
                  reset();
                }}
              />
            )}
            {action === 'batch' && allocation && (
              <>
                {!address ? (
                  <Alert type="warning" message="此处涉及多个地址组。要单独迁移，请从具体地址组的下发入口打开。" />
                ) : allocation.Current ? (
                  <p>地址组 #{address} 命中 {nfmt(allocation.Current)} 人，迁移后单独固定名单。新成员仍按原有规则分配。</p>
                ) : (
                  <Alert type="warning" message="当前地址组没有可单独迁移的有效成员。" />
                )}
                {!!address && allocation.Scope === 'business' && Object.keys(allocation.Roots).length > 1 && (
                  <label>
                    业务来源
                    <Select
                      value={root}
                      disabled={busy}
                      onChange={(v) => {
                        source(v);
                        reset();
                      }}
                      options={[
                        { value: 0, label: '全部命中来源' },
                        ...Object.entries(allocation.Roots).map(([k, n]) => ({
                          value: Number(k),
                          label: '成员来源 #' + k + ' · ' + n + ' 人',
                        })),
                      ]}
                    />
                  </label>
                )}
              </>
            )}
            {action === 'whole' && (
              <Alert type="warning" showIcon message="整组地址将改变，包含当前未下发、之后续订和后续加入的成员。" />
            )}
            {maintenance && (
              <>
                <Alert type="info" message="整组暂停自动处理，继续采集探测与响应。到期后等待人工复核。" />
                <label>
                  复核时间
                  <InputNumber
                    min={1}
                    max={168}
                    precision={0}
                    value={hours}
                    disabled={busy}
                    onChange={(v) => {
                      duration(v || 1);
                      reset();
                    }}
                    addonAfter="小时后"
                  />
                </label>
              </>
            )}
            {(switching || maintenance) && (
              <label>
                {maintenance ? '维护期间的入口' : '目标入口'}
                <Select
                  disabled={busy}
                  placeholder="选择空闲且健康的同端口备用地址"
                  value={pool || (maintenance ? 0 : undefined)}
                  onChange={(v) => {
                    select(v);
                    reset();
                  }}
                  options={[
                    ...(maintenance ? [{ value: 0, label: '保持原址' }] : []),
                    ...data.Pool.map((x) => ({ value: x.id, label: x.ip + ' · ' + x.port })),
                  ]}
                  notFoundContent="暂无符合条件的备用地址"
                />
                {data.Pool.length === 0 && <small>暂无同端口、健康且未占用的备用地址。</small>}
              </label>
            )}
            {action === 'keep' && <Alert type="warning" message="核对当前入口健康后结束维护，恢复自动处理。" />}
            {action === 'mark' && (
              <>
                <Alert
                  type="warning"
                  message="关联分配会整组暂停自动处理，当前下发保持不变。共享分配中的其他成员也会暂停自动处理，恢复时不会迁移。"
                />
                <Checkbox
                  checked={chain}
                  disabled={busy}
                  onChange={(e) => {
                    allowChain(e.target.checked);
                    reset();
                  }}
                >
                  一并核对同一故障的后续自动细分
                </Checkbox>
              </>
            )}
            {action === 'dismiss' && (
              <Alert type="warning" message="未处理的关系将保持现状。恢复自动观察，保留此前故障记录。" />
            )}
            {action === 'restore' && (
              <Checkbox
                checked={partial}
                disabled={busy}
                onChange={(e) => {
                  allowPartial(e.target.checked);
                  reset();
                }}
              >
                仅恢复已核实的关系，其余继续待复核
              </Checkbox>
            )}
            {action === 'return' && (
              <Checkbox
                checked={rebind}
                disabled={busy}
                onChange={(e) => {
                  allowRebind(e.target.checked);
                  reset();
                }}
              >
                监控已更换，重新核对同址同端口的监控和连续两次健康记录
              </Checkbox>
            )}
            {(maintenance || marking || rebind) && (
              <label>
                原因
                <Input.TextArea
                  value={note}
                  maxLength={240}
                  rows={2}
                  disabled={busy}
                  onChange={(e) => {
                    explain(e.target.value);
                    reset();
                  }}
                />
              </label>
            )}
          </fieldset>
        )}
        {plan && !deleting && (
          <div className="eo-impact">
            {plan.Blocked && <Alert type="warning" showIcon message={plan.Blocked} />}
            {ready && (
              <strong>
                {titles[action]}
                {action === 'batch' && root ? ' · 来源 #' + root : ''}
              </strong>
            )}
            {!marking && plan.To && (
              <div className="eo-path">
                {plan.From && (
                  <>
                    <span>{plan.From}</span>
                    <ArrowRightOutlined />
                  </>
                )}
                <strong>{plan.To}</strong>
              </div>
            )}
            {!marking && (
              <div>
                {plan.Selected} 人 · {plan.Relationships} 条关系 · {plan.Nodes} 条节点结果
              </div>
            )}
            {switching && (
              <div>
                在册 {nfmt(plan.Roster)} 人，另有 {nfmt(plan.Later)} 人
                {action === 'whole' ? '可能在后续使用新地址' : '保留原分配'}。
              </div>
            )}
            {action === 'mark' && <div>事件名单 {plan.Roster} 人，当前分配保持不变。</div>}
            {action === 'restore' && (
              <div>
                待复核 {plan.Pending} 条 · 已处理 {plan.Skipped} 条
              </div>
            )}
            {!!plan.MonitorAfter && (
              <Alert
                type="warning"
                message={
                  '监控版本 ' + plan.MonitorBefore + ' → ' + plan.MonitorAfter + '，本次回切会采用复测后的监控。'
                }
              />
            )}
            {!!plan.Linked?.length && (
              <Alert
                type="warning"
                message={'一并复核 ' + plan.Linked.length + ' 次后续事件'}
                description={plan.Linked.map((id) => '#' + id).join('、') + '。请确认均由本次服务器故障引起。'}
              />
            )}
            {plan.ReviewAt > 0 && <div>复核时间 {fmt(plan.ReviewAt)}</div>}
            {Object.entries(plan.Reasons || {}).map(([k, n]) => (
              <div key={k}>
                {k} · {n} 条
              </div>
            ))}
          </div>
        )}
        {error && (
          <Alert
            type="error"
            message={error}
            action={
              ready ? (
                <Button size="small" onClick={reset}>
                  重新核对
                </Button>
              ) : undefined
            }
          />
        )}
      </div>
    </Modal>
  );
}

export function Checks({ items }: { items: Check[] | null }) {
  return items?.length ? (
    <div className="eo-checks">
      {items.map((c) => (
        <div className="eo-record" key={c.ID}>
          <div className="ar-between">
            <strong>
              #{c.ID} · {titles[c.Action] || c.Action}
            </strong>
            <span>{fmt(c.At)}</span>
          </div>
          <div>
            {c.To || c.From} {c.Health && ' · ' + c.Health}
          </div>
          {c.Removal ? (
            <div className="eo-caption">
              已删除 {c.Removal.Groups.length} 组 · {c.Removal.Groups.map(id => '#' + id).join('、')}
              <div>解除 {nfmt(c.Relationships)} 条分组关系和 {nfmt(c.Removal.Links)} 条地址组成员绑定，全站有效下发不变。</div>
            </div>
          ) : c.Expected > 0 ? (
            <div className="eo-counts">
              <span>
                预计一致 {c.Match}/{c.Expected}
              </span>
              <span>全部写出 {c.Responded}</span>
              {c.Partial > 0 && <span className="eo-warning">部分写出 {c.Partial}</span>}
              <span>
                {c.Legacy ? '旧记录缺少节点版本' : '待确认'} {c.Waiting}
              </span>
              <span className={c.Drift ? 'eo-warning' : ''}>偏差 {c.Drift}</span>
            </div>
          ) : (
            !c.Superseded && <span>配置已保存</span>
          )}
          {Object.entries(c.Differences || {}).map(([reason, n]) => (
            <div className="eo-caption" key={reason}>
              {reason} · {nfmt(n)} 人
            </div>
          ))}
          {c.Superseded > 0 && <div className="eo-caption">{nfmt(c.Superseded)} 人已有后续变更</div>}
        </div>
      ))}
      <small>
        按用户、来源、节点、入口和版本逐条核对。全部写出表示本次涉及的每个节点都有服务端写出记录，客户端连接状态需另行确认。
      </small>
    </div>
  ) : (
    <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无变更" />
  );
}

export function AllocationDrawer({
  group,
  address,
  close,
  changed,
  incidents,
}: Common & { group: number; close: () => void; incidents: (id: number) => void }) {
  const { data, loading, reload } = useBoard(address, group);
  const [intent, show] = useState<Intent>();
  const [advanced, open] = useState(false);
  const g = data?.Groups.find((x) => x.ID === group);
  const action = (action: string) => show({ group, action });
  return (
    <Drawer
      open
      width="min(580px,100vw)"
      zIndex={1300}
      title={'分配详情 #' + group}
      onClose={close}
      extra={<Button aria-label="刷新分配" type="text" icon={<ReloadOutlined />} onClick={reload} />}
    >
      {!data ? (
        loading
      ) : !g ? (
        <Empty description="当前分配已停用或不存在">
          <Button onClick={() => incidents(0)}>查看事件</Button>
        </Empty>
      ) : (
        <div className="eo-detail">
          <div className="ar-between">
            <h3>{g.Host}</h3>
            <Tag
              color={
                g.Health === '正常'
                  ? 'green'
                  : g.Health === '异常'
                    ? 'red'
                    : g.Health === '局部异常'
                      ? 'orange'
                      : 'default'
              }
            >
              {g.Health}
            </Tag>
          </div>
          <div className="eo-caption">
            {g.Feedback ? '人工名单' : g.Scope === 'global' ? '全站分配' : '业务分配'} · {!g.Feedback && role(g.Role) + ' · '}{g.Name}
          </div>
          {g.HealthDetail && <div className="eo-caption">{g.HealthDetail}</div>}
          <div className="eo-numbers">
            {[
              ...(address ? [['地址组 #' + address, g.Current]] : []),
              ['全站有效下发', g.Effective],
              ['可见在册', g.Roster],
            ].map(([label, n]) => (
              <div key={label}>
                {label}
                <strong>{nfmt(Number(n))}</strong>
              </div>
            ))}
          </div>
          {g.Nodes?.map(x => (
            <div className="eo-caption" key={x.Node}>节点 {x.Node} · {nfmt(x.Count)} 人按节点条件下发，未绑定地址组</div>
          ))}
          {!address && !g.Feedback && <p>当前查看全站分配。要只迁移某个地址组，请从该组的下发列表打开。</p>}
          {g.Effective === 0 && (
            <Alert type="info" message={allocationStatus(g)}
              description={<>
                {g.RemovalBlock && <div>暂不能删除 · {g.RemovalBlock}</div>}
                {g.Fixed?.map(x => (
                  <div key={x.Address}>可见在册中有 {nfmt(x.Count)} 人通过 {x.Name} #{x.Address} 的统一入口收到同一地址。</div>
                ))}
              </>} />
          )}
          {g.Protected && <p>另有受保护的归属。这里仅统计可见成员，整组操作仍会核查全部归属。</p>}
          {!!g.Hidden && (
            <p>
              未由本分配下发 {nfmt(g.Hidden)} 人
              {g.Inactive != null && (
                <>
                  ，其中订阅无效 {nfmt(g.Inactive)} 人，有效但未命中本分配 {nfmt(g.Covered)} 人
                </>
              )}
              。
            </p>
          )}
          {!!g.Coverage?.length && (
            <details open={g.Effective === 0 || undefined}>
              <summary>有效成员的其他去向 · {nfmt(g.Covered)} 人</summary>
              {g.Coverage.map((v) => (
                <div className="eo-route-row" key={v.Reason + '/' + v.Destination}>
                  <div>
                    {v.Reason}
                    {v.Destination && <div className="eo-caption">{v.Destination}</div>}
                  </div>
                  <b>{nfmt(v.Count)} 人</b>
                </div>
              ))}
            </details>
          )}
          {g.Conflict > 0 && (
            <Alert type="warning" message={nfmt(g.Conflict) + ' 人存在同一来源的多条归属，请先核对'} />
          )}
          {g.Maintained && (
            <Alert
              type={g.Due ? 'warning' : 'info'}
              message={
                g.ReadyToReturn
                  ? '常用入口已连续正常，可以核对回切'
                  : g.Due
                    ? '维护到期，等待复核'
                    : g.Temporary
                      ? '临时切换中'
                      : '维护中'
              }
              description={
                <>
                  {g.Note}
                  <br />
                  {g.Event ? '故障前入口' : '常用入口'} {g.Original} · {g.OriginalHealth}
                  {g.Temporary && (
                    <>
                      <br />
                      临时入口 {g.Temporary} · {g.Health}
                    </>
                  )}
                  <br />
                  复核时间 {fmt(g.ReviewAt)}
                </>
              }
            />
          )}
          {g.Feedback && !g.Maintained && <DispatchInvestigationPanel key={g.ID} allocation={g.ID} changed={changed} />}
          {!data.Write && <Alert type="info" message={g.Feedback ? '当前未开放换址、维护和删除。' : '当前未开放换址、维护和删除。成员与策略沿用分组管理权限。'} />}
          {g.Ordinary && <Alert type="info" message="此分配使用独立的普通节点入口" />}
          <Space wrap>
            {g.Maintained ? (
              g.Event ? (
                <Button onClick={() => incidents(g.Event)}>查看故障事件 #{g.Event}</Button>
              ) : (
                <>
                  <Button type="primary" disabled={!data.Write} onClick={() => action('return')}>
                    核对回切
                  </Button>
                  <Button disabled={!data.Write} onClick={() => action('keep')}>
                    {g.Temporary ? '将临时入口转为常用' : '结束维护'}
                  </Button>
                </>
              )
            ) : (
              <>
                {!g.Ordinary && !g.Empty && (
                  <>
                    <Button
                      type="primary"
                      disabled={!data.Write}
                      icon={<SwapOutlined />}
                      onClick={() => action('batch')}
                    >
                      换址
                    </Button>
                    <Button disabled={!data.Write} icon={<ToolOutlined />} onClick={() => action('maintain')}>
                      维护
                    </Button>
                  </>
                )}
                {!g.Feedback && (!g.Empty || g.Scope === 'global' || g.Ordinary) && (
                  <Button icon={<SettingOutlined />} onClick={() => open(!advanced)}>
                    成员与策略
                  </Button>
                )}
                {canRemoveAllocation(g) && (
                  <Button danger disabled={!data.Write} onClick={() => show({ action: 'deleteUnused', group, targets: [group] })}>
                    删除分组
                  </Button>
                )}
              </>
            )}
          </Space>
          {advanced && !g.Feedback && !g.Maintained && <DispatchInvestigationPanel key={g.ID} allocation={g.ID} changed={changed} />}
          {g.Reason && <p>{g.Reason}</p>}
          {Object.keys(g.Roots).length > 0 && g.Scope === 'business' && (
            <details>
              <summary>成员来源 · {Object.keys(g.Roots).length} 个</summary>
              {Object.entries(g.Roots).map(([k, v]) => (
                <div className="ar-line" key={k}>
                  来源 #{k}
                  <strong>{v} 人</strong>
                </div>
              ))}
            </details>
          )}
          <h4>近期变更</h4>
          <Checks items={data.Changes} />
          {intent && (
            <EntryConfirmation
              intent={intent}
              address={address}
              allocation={g}
              data={data}
              close={() => show(undefined)}
              changed={changed}
            />
          )}
        </div>
      )}
    </Drawer>
  );
}

export function allocationLabel(id: number, group?: Allocation) {
  if (!id) return '';
  return '#' + id + (group?.ID === id && group.Name ? ' · ' + group.Name : '');
}

export function allocationStatus(g: Allocation) {
  if (g.Effective > 0) return '有下发';
  if (g.Effective !== 0) return '下发数据待核对';
  if (g.Fixed?.length) return '同址由统一入口下发';
  if (g.Protected && !g.Roster) return '仍有受保护的归属';
  if (!g.Roster) return '零下发';
  if (!g.Covered) return '在册成员订阅均无效';
  return '有效成员由其他配置处理或无可见节点';
}
export function allocationFilter(g: Allocation, filter: string) {
  if (filter === 'live') return g.Effective > 0;
  if (filter === 'zero') return g.Effective === 0;
  return filter === 'all';
}
export function canRemoveAllocation(g: Allocation) {
  return Number.isSafeInteger(g.ID) && g.ID > 0 && g.Effective === 0 && g.Removable === true && !g.RemovalBlock;
}
export function removalTargets(rows: Allocation[]) {
  return [...new Set(rows.filter(canRemoveAllocation).map(g => g.ID))].sort((a, b) => a - b);
}
export function matchesRemoval(ids: number[] | undefined, plan: Plan) {
  const result = plan.Removal?.Groups;
  return plan.Action === 'deleteUnused' && !!ids?.length && plan.Group === ids[0] && Array.isArray(result) &&
    result.length === ids.length && result.every((id, i) => id === ids[i]);
}
export function allocationReasons(g: Allocation, id: number) {
  if (!id) return [];
  const why: string[] = [];
  if (g.ID === id) why.push('分配编号');
  if (g.Scope === 'business' && g.Roots[id]) why.push('成员来源 ' + nfmt(g.Roots[id]) + ' 人');
  if (g.Root === id) why.push('现组归属');
  return why;
}
export function matchesAllocation(g: Allocation, find: string, number: number) {
  if (number) return allocationReasons(g, number).length > 0;
  return !find || [g.Host, g.Name, g.Usual, g.Original, g.Temporary].some((v) => v?.toLowerCase().includes(find));
}
export function IncidentPanel({
  address,
  changed,
  open,
  initialHost,
  initialEvent,
  startWithEvents = false,
  inspect,
  report,
}: Common & {
  initialEvent: number;
  startWithEvents?: boolean;
  open: (id: number) => void;
  initialHost: string;
  inspect: (v: Scope) => void;
  report: Report;
}) {
  const [focused, focus] = useState(initialEvent);
  const [range, setRange] = useState('all');
  const [cursors, pages] = useState<number[]>([0]);
  const [refresh, tick] = useState(0);
  const [eventQuery, queryEvents] = useState('');
  const [section, view] = useState(startWithEvents || initialEvent ? 'events' : initialHost ? 'groups' : 'issues');
  const narrow = section === 'events' && !!(focused || eventQuery || cursors.length > 1);
  const lastCount = useRef<number>();
  const { data, loading, reload } = useBoard(
    address,
    0,
    focused ? focused + 1 : cursors[cursors.length - 1],
    refresh,
    focused ? '' : eventQuery,
    narrow,
  );
  const [intent, show] = useState<Intent>(),
    [q, search] = useState(initialEvent ? '' : initialHost),
    [advanced, settings] = useState(false);
  const [draft, setDraft] = useState<'clean'|'edited'|'saving'>('clean');
  const closeSettings = () => {
    if (draft === 'saving') return;
    const close = () => { setDraft('clean'); settings(false); };
    if (draft === 'clean') { close(); return; }
    Modal.confirm({
      title: '放弃未保存的自动处理设置？',
      zIndex: 1750,
      okText: '放弃修改',
      cancelText: '继续编辑',
      onOk: close,
    });
  };
  if (!data)
    return (
      <>
        {loading}
        {eventQuery && (
          <Button
            type="link"
            onClick={() => {
              queryEvents('');
              search('');
              pages([0]);
            }}
          >
            清除搜索
          </Button>
        )}
      </>
    );
  const find = q.trim().toLowerCase();
  const number = /^#[1-9]\d*$/.test(find) ? Number(find.slice(1)) : 0;
  const counts = number ? data.Origins?.[number] : undefined;
  const allocations = data.Groups.filter((g) => allocationFilter(g, range) && matchesAllocation(g, find, number));
  const targets = removalTargets(allocations);
  const skipped = allocations.filter(g => g.Effective === 0 && !canRemoveAllocation(g)).length;
  const remove = (ids: number[]) => show({ action: 'deleteUnused', group: ids[0], targets: ids });
  const showRange = (filter: string) => {
    search('');
    setRange(filter);
    view('groups');
  };
  const events = focused ? data.Events.filter((x) => x.ID === focused) : data.Events;
  const runSearch = (v: string) => {
    const term = v.trim();
    if (term.startsWith('#') && !/^#[1-9]\d{0,17}$/.test(term)) {
      message.warning('请输入有效的组号或事件号');
      return;
    }
    pages([0]);
    queryEvents(term);
  };
  const queue = [...data.Issues];
  const byGroup = new Map(data.Groups.map((g) => [g.ID, g]));
  // Site allocation totals and this address group can overlap.
  if (report.Hidden)
    queue.unshift({ Group: 0, Event: 0, Host: '当前地址组', Reason: '没有可见节点', Count: report.Hidden });
  queue.sort((x, y) => y.Count - x.Count);
  if (!narrow) lastCount.current = queue.length;
  const eventAction = (e: Incident, action: string) => show({ action, group: e.Group, event: e.ID });
  return (
    <div className="eo-board">
      <div className="ar-between">
        <Segmented
          value={section}
          onChange={(v) => {
            view(String(v));
            setRange('all');
            queryEvents('');
            pages([0]);
            focus(0);
            search('');
          }}
          options={[
            { label: lastCount.current == null ? '待办' : '待办 ' + lastCount.current, value: 'issues' },
            { label: '事件', value: 'events' },
            { label: '变更核对', value: 'checks' },
            { label: '全部分配', value: 'groups' },
          ]}
        />
        <Space>
          <Button icon={<HistoryOutlined />} onClick={() => settings(true)}>
            自动处理与历史
          </Button>
          <Tooltip title="刷新待办">
            <Button type="text" aria-label="刷新待办" icon={<ReloadOutlined />} onClick={reload} />
          </Tooltip>
        </Space>
      </div>
      <div className="eo-caption">
        全站分配与故障 · {data.Snapshot ? '数据截至 ' + fmt(data.Snapshot) : fmt(data.At)}
      </div>
      {section === 'issues' && (
        <div className="eo-overview">
          <span>
            全站分配 · 健康未知 <b>{nfmt(data.Unknown)}</b> 人
          </span>
          <span>
            临时入口 <b>{nfmt(data.Temporary)}</b> 人
          </span>
          <button type="button" className="ar-link" onClick={() => showRange('zero')}>零下发 {nfmt(data.Zero)} 组</button>
          {!!report.Unknown && (
            <button type="button" className="ar-link" onClick={() => inspect({ filter: '监控不全' })}>
              本地址组健康未知 {nfmt(report.Unknown)} 人
            </button>
          )}
        </div>
      )}
      {focused > 0 && (
        <div className="ar-between">
          <strong>故障事件 #{focused}</strong>
          <Button
            type="link"
            onClick={() => {
              focus(0);
              pages([0]);
              search('');
              queryEvents('');
            }}
          >
            查看全部事件
          </Button>
        </div>
      )}
      {!focused && section === 'groups' && (
        <Space wrap>
        <Select value={range} aria-label="按下发状态筛选" style={{ minWidth: 148 }} onChange={setRange}
          options={[
            { value: 'all', label: '全部分配 ' + data.Groups.length },
            { value: 'live', label: '有下发 ' + (data.Groups.length - data.Zero) },
            { value: 'zero', label: '零下发 ' + data.Zero },
          ]} />
        <Input
          allowClear
          className="eo-search"
          aria-label="搜索分配"
          placeholder="常用或临时入口、名称、#组号"
          prefix={<SearchOutlined />}
          value={q}
          onChange={(e) => search(e.target.value)}
        />
        {range === 'zero' && targets.length > 0 && (
          <Button danger disabled={!data.Write || targets.length > 200} onClick={() => remove(targets)}>
            删除零下发组（{nfmt(targets.length)}）
          </Button>
        )}
        {range === 'zero' && !data.Write && targets.length > 0 && <span className="eo-caption">当前未开放入口操作，无法删除分组。</span>}
        {range === 'zero' && targets.length > 200 && <span className="eo-caption">每次最多 200 组，请先搜索缩小范围。</span>}
        {range === 'zero' && skipped > 0 && <span className="eo-caption">已排除 {skipped} 个暂不能删除的组</span>}
        </Space>
      )}
      {!focused && section === 'events' && (
        <Input.Search
          allowClear
          className="eo-search"
          aria-label="搜索全部事件"
          maxLength={128}
          placeholder="域名、#组号、#事件号或日期 YYYY-MM-DD"
          enterButton="查全部"
          value={q}
          onChange={(e) => {
            search(e.target.value);
            if (!e.target.value) runSearch('');
          }}
          onSearch={runSearch}
        />
      )}
      {section === 'groups' && number > 0 && counts && (
        <div className="eo-caption">
          当前地址组 · #{number}　成员来源 {nfmt(counts.Members)} 人　现组归属 {nfmt(counts.Groups)} 人
        </div>
      )}
      {section === 'issues' && (
        <Table<Issue>
          size="small"
          rowKey={(v) => v.Group + '-' + v.Event + '-' + v.Reason}
          dataSource={queue}
          pagination={{ hideOnSinglePage: true, pageSize: 12 }}
          locale={{ emptyText: '当前没有待处理事项' }}
          columns={[
            {
              title: '入口',
              render: (_, v) => (
                <>
                  <span className="eo-host">{v.Host}</span>
                  {!!v.Group && <div className="eo-caption">{allocationLabel(v.Group, byGroup.get(v.Group))}</div>}
                </>
              ),
            },
            { title: '待办', render: (_, v) => <span className="eo-warning">{v.Reason}</span> },
            { title: '涉及人数', align: 'right', dataIndex: 'Count', width: 92 },
            {
              title: '',
              width: 76,
              render: (_, v) => (
                <Button
                  type="link"
                  onClick={() => {
                    if (v.Event) {
                      pages([0]);
                      queryEvents('');
                      focus(v.Event);
                      view('events');
                      search('');
                    } else if (v.Group) open(v.Group);
                    else inspect({ filter: '无可见节点' });
                  }}
                >
                  核对
                </Button>
              ),
            },
          ]}
        />
      )}
      {section === 'events' && (
        <>
          <Table<Incident>
            size="small"
            rowKey="ID"
            dataSource={events}
            pagination={false}
            locale={{ emptyText: focused ? '未找到对应事件，请核对历史记录' : '未找到对应事件' }}
            columns={[
              {
                title: '故障时间',
                render: (_, v) => (
                  <>
                    {fmt(v.At)}
                    <div className="eo-caption">
                      事件 #{v.ID} · 分配 #{v.Group} · 来源 #{v.Root}
                    </div>
                    <div className="eo-mobile eo-host">
                      {v.Host || '记录缺失'} · {kinds[v.Kind] || v.Kind}
                    </div>
                  </>
                ),
              },
              {
                title: '原入口',
                responsive: ['md'],
                render: (_, v) => <span className="eo-host">{v.Host || '记录缺失'}</span>,
              },
              { title: '处置结果', responsive: ['md'], render: (_, v) => kinds[v.Kind] || v.Kind },
              {
                title: '复核',
                width: 138,
                render: (_, v) =>
                  !v.Complete ? (
                    <Tooltip title="缺少故障前后成员关系，不允许自动恢复">
                      <span>待核实</span>
                    </Tooltip>
                  ) : v.Closed ? (
                    '已复核'
                  ) : v.Temporary ? (
                    <Button type="link" onClick={() => open(v.Group)}>
                      查看临时切换
                    </Button>
                  ) : v.Parent ? (
                    <Button type="link" onClick={() => focus(v.Parent)}>
                      随事件 #{v.Parent} 复核
                    </Button>
                  ) : v.Marked ? (
                    <Space wrap>
                      <Button type="link" disabled={!data.Write} onClick={() => eventAction(v, 'restore')}>
                        核对恢复
                      </Button>
                      <Button type="text" disabled={!data.Write} onClick={() => eventAction(v, 'dismiss')}>
                        保留现状
                      </Button>
                    </Space>
                  ) : (
                    <Button type="link" disabled={!data.Write} onClick={() => eventAction(v, 'mark')}>
                      标记服务器故障
                    </Button>
                  ),
              },
            ]}
          />
          {!focused && (
            <Space>
              <Button
                disabled={cursors.length === 1}
                icon={<LeftOutlined />}
                onClick={() => pages(cursors.slice(0, -1))}
              >
                上一页
              </Button>
              <Button disabled={!data.More} onClick={() => pages([...cursors, data.Events[data.Events.length - 1].ID])}>
                下一页
                <RightOutlined />
              </Button>
            </Space>
          )}
        </>
      )}
      {section === 'checks' && <Checks items={data.Changes} />}
      {section === 'groups' && (
        <Table<Allocation>
          rowKey="ID"
          size="small"
          key={range + '/' + find}
          dataSource={allocations}
          locale={{ emptyText: find || range !== 'all' ? '没有符合当前筛选条件的分配' : '暂无分配' }}
          pagination={{ hideOnSinglePage: true, pageSize: 12 }}
          columns={[
            {
              title: '入口与分配',
              render: (_, v) => (
                <>
                  <button className="ar-link eo-host" onClick={() => open(v.ID)}>
                    {v.Host} · {allocationLabel(v.ID, v)}
                  </button>
                  {!!v.Temporary && <div className="eo-caption">临时切换 · 常用 {v.Usual}</div>}
                  {!!v.Nodes?.length && (
                    <div className="eo-caption">
                      {v.Nodes.length === 1
                        ? '节点 ' + v.Nodes[0].Node + ' · ' + nfmt(v.Nodes[0].Count) + ' 人'
                        : v.Nodes.length + ' 个未绑定地址组的节点'}
                    </div>
                  )}
                  {v.Effective === 0 && (
                    <div className="eo-caption">
                      {allocationStatus(v)}
                      {v.RemovalBlock && <div>暂不能删除 · {v.RemovalBlock}</div>}
                    </div>
                  )}
                  {number > 0 && <div className="eo-caption">{allocationReasons(v, number).join(' · ')}</div>}
                  <div className="eo-mobile eo-caption">
                    本组 {nfmt(v.Current)} · 全站 {nfmt(v.Effective)} · 在册 {nfmt(v.Roster)}
                  </div>
                </>
              ),
            },
            { title: '当前地址组', responsive: ['md'], align: 'right', dataIndex: 'Current' },
            { title: '全站下发', responsive: ['md'], align: 'right', dataIndex: 'Effective' },
            { title: '可见在册', responsive: ['md'], align: 'right', dataIndex: 'Roster' },
            {
              title: '状态 / 操作',
              width: 96,
              render: (_, v) =>
                canRemoveAllocation(v) ? (
                  <Button type="link" size="small" danger disabled={!data.Write} aria-label={'删除分组 #' + v.ID}
                    onClick={() => remove([v.ID])}>删除</Button>
                ) : v.Maintained ? '维护中' : v.Dormant ? '长期未用' : v.Health === '已删除' ? '监控已删除' : v.Health,
            },
          ]}
        />
      )}
      {advanced && (
        <Drawer open zIndex={1300} width="min(1100px,100vw)" title="自动处理与历史" onClose={closeSettings}
          closable={draft !== 'saving'} maskClosable={draft !== 'saving'} keyboard={draft !== 'saving'}>
          <DispatchInvestigationPanel onDraft={setDraft} />
        </Drawer>
      )}
      {intent && (
        <EntryConfirmation
          intent={intent}
          address={address}
          data={data}
          close={() => show(undefined)}
          changed={() => {
            show(undefined);
            tick((n) => n + 1);
            changed();
          }}
        />
      )}
    </div>
  );
}
