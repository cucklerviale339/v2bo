import React, { useState, useEffect } from 'react';
import { Alert, Modal, Space } from 'antd';
import { apiGet, apiPost } from '../lib/api';

export type Route = { ByBranch?: boolean; ReceivedAt?: number; Host: string; Node: string; Source: string; GroupID: number; Root: number };
export type Member = {
  Outside?: boolean;
  ID: number;
  Email: string;
  Rule: number;
  BoundGroup?: number;
  ByBranch?: boolean;
  Valid: boolean;
  Config: string;
  Routes: Route[] | null;
  Changed: boolean;
  Before: string;
  After: string;
};
export type Stats = {
  Accounts: number;
  Protected?: boolean;
  Valid: number;
  Direct: number;
  Sources: Record<string, number>;
  Dependencies: Record<string, number>;
  Destinations: Record<string, number>;
  Overlap: number[] | null;
};
export type Rule = {
  archived_at?: number;
  created_at?: number;
  updated_at?: number;
  sort?: number;
  extra_nodes?: string[];
  extra_nodes_position?: string;
  id: number;
  host: string;
  enabled: number;
  name: string;
  match_user_ids: string[];
  match_user_id_ranges: string[];
};
export type Group = {
  revision: string;
  description?: string;
  fixed_host?: string;
  enabled?: number;
  id: number;
  name?: string;
  rules?: Rule[];
  bindings?: { server_type: string; server_id: number }[];
};
export type Counts = { Total: number; Direct: number; Covered: number };
export type State = {
  probe_id: number;
  probe_name: string;
  latency_ms: number | null;
  reported_at: number | null;
  online: boolean;
  stale: boolean;
  success: boolean | null;
  resolved_ip: string;
};
export type Usage = {
  First: number;
  LastHit: number;
  LastDirect: number;
  Hits: number;
  Directs: number;
  Days: number;
  Idle: number;
  Future: boolean;
  Eligible: boolean;
};
export type Conflict = { Rule: number; Winner: number; Range: string; Accounts: number; Valid: number };
export type Report = Counts & {
  PathMode?: boolean;
  Conditional?: number;
  Scope?: {
    Migration: {
      Original: number;
      Retained: number;
      Routes: number;
      Valid: number;
      Bound: number;
      At: number;
    };
    Bound: number;
    Valid: number;
    Assigned: number;
    Overridden: number;
    Hidden: number;
    FallbackValid: number;
    FallbackAccounts: number;
    DirectRules: number;
    FallbackRules: number;
  };
  Revision: string;
  Usage: Record<number, Usage>;
  Conflicts?: Conflict[];
  Carriers: Record<number, string>;
  Deleted: number;
  Missing: number;
  Insufficient: number;
  At: number;
  Snapshot: number;
  Generated: number;
  Preview: boolean;
  CanPreview: boolean;
  Enabled: boolean;
  Affected: number;
  Hidden: number;
  Unmatched: number;
  Risk: number;
  Partial: number;
  SourceUsers?: Record<string, number>;
  GroupReceipts?: Record<string, { Users: number; Last: number }>;
  Other: number;
  DirectAndCovered: number;
  Unknown: number;
  Temporary?: Record<string, number>;
  Rules: Record<number, Stats>;
  Hosts: Record<string, Counts>;
  Origins?: Record<
    string,
    {
      Sources: Record<string, number>;
      Groups: Record<string, number>;
      DirectRules: Record<string, number>;
      Unmatched: number;
    }
  >;
  Roles: Record<number, string>;
  Recovery: Record<string, number[]>;
  RuleRecovery?: Record<number, number[]>;
  Linked: number[] | null;
  Health: Record<string, string>;
  Monitors: Record<string, { id?: number; check_port: number; states: State[] }>;
  Changes: { Before: string; After: string; Count: number }[] | null;
};
export const path = '/server/address/report';
export const fmt = (n?: number | null) =>
  n ? new Date(n * 1000).toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false }) : '—';
export const opts = (a: string[]) => a.map((value) => ({ value, label: value }));
export const colors: Record<string, string> = {
  正常: 'success',
  异常: 'error',
  局部异常: 'warning',
  已删除: 'warning',
  未监控: 'warning',
  数据不足: 'warning',
  全部直发: 'success',
  部分直发: 'warning',
  全部覆盖: 'processing',
};
export const role = (v: string) =>
  (({ stable: '稳定组', whitelist: '老实人组', ordinary: '普通组', review: '待复核' }) as Record<string, string>)[v] || v;
export function link(id: number, label?: string, address?: number, readOnly = false) {
  if (readOnly) return <span>#{id} {label && role(label)}</span>;
  const href = '#/server/address?' + (address ? 'address=' + address + '&' : '') + 'allocation=' + id;
  const target = { group: id, address: address ?? 0 };
  return (
    <a
      href={href}
      onClick={(e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        window.dispatchEvent(new CustomEvent('entry-open', { detail: target }));
      }}
    >
      #{id} {label && role(label)}
    </a>
  );
}
export function status(r: Rule, s?: Stats) {
  if (r.archived_at) return '已归档';
  if (!Number(r.enabled)) return '规则已停用';
  if (!s) return '地址组已停用';
  if (!s.Accounts) return s.Protected ? '保留回退' : '无匹配用户';
  if (!s.Valid) return '无有效用户';
  if (s.Sources['无可见节点'] === s.Valid) return '无可见节点';
  if (s.Sources['无可见节点']) return '部分无可见节点';
  if (s.Direct === s.Valid) return '全部直发';
  if (s.Direct) return '部分直发';
  if (s.Sources['额外节点']) return '额外节点';
  return '全部覆盖';
}
export async function confirmChange(group: Group, action: '删除' | '启用' | '停用') {
  const deleting = action === '删除';
  const { data: plan } = await apiPost('/server/address/manage', {
    group: group.id,
    operation: deleting ? 'deleteGroup' : 'toggleGroup',
    enabled: action === '启用' ? 1 : 0,
    mode: 'inspect',
    revision: group.revision,
  });
  if (!plan || plan.Revision !== group.revision) throw new Error('配置已变化，请刷新后核对');
  const blocked = plan.Blocked?.length || !plan.Changes?.length;
  const current: Report | undefined = !blocked && group.enabled
    ? (await apiGet(path, { id: group.id, fresh: 1 }, { cache: 'no-store' })).data
    : undefined;
  if (!blocked && group.enabled && current?.Revision !== plan.Revision)
    throw new Error('配置已变化，请刷新后核对');
  const deps = new Set<number>((plan.References || []).map((r: { Group: number }) => r.Group));
  return new Promise<boolean>((resolve) =>
    Modal.confirm({
      title: action + '地址组 · ' + group.name + ' #' + group.id,
      okText: '确认' + action,
      cancelText: blocked ? '关闭' : '取消',
      okButtonProps: { danger: true, disabled: !!blocked },
      content: (
        <Space direction="vertical">
          <span>绑定节点 {group.bindings?.length || 0} 个 · 配置规则 {group.rules?.length || 0} 条</span>
          {current && <span>当前有效订阅 {current.Total} 人 · 规则直发 {current.Direct} 人 · 分组下发 {current.Covered} 人</span>}
          {!!deps.size && <span>关联分组 {Array.from(deps).map((id) => '#' + id).join('、')}</span>}
          {plan.Blocked?.map((s: string) => <Alert key={s} type="error" message={s} />)}
          {plan.Warnings?.map((s: string) => <Alert key={s} type="warning" message={s} />)}
          {!blocked && (
            <Alert
              type="warning"
              message={deleting ? '删除地址组及其全部规则，变更前自动备份。'
                : action === '停用' ? '停用后本组配置暂停生效，节点按剩余分配和默认地址下发。'
                : '启用后本组配置将重新参与下发。'}
            />
          )}
        </Space>
      ),
      onOk: () => resolve(!blocked),
      onCancel: () => resolve(false),
    }),
  );
}

export function useReport<T>(params: Record<string, unknown>, refresh = 0) {
  const [data, set] = useState<T>();
  const [error, fail] = useState('');
  const [busy, wait] = useState(true);
  const key = JSON.stringify(params);
  const last = React.useRef(refresh);
  const loaded = React.useRef('');
  const request = key + ':' + refresh;
  useEffect(() => {
    const ctrl = new AbortController();
    loaded.current = request;
    wait(true);
    fail('');
    set(undefined);
    const fresh = last.current !== refresh;
    last.current = refresh;
    apiGet(path, { ...JSON.parse(key), fresh: fresh ? 1 : 0 }, { signal: ctrl.signal, cache: 'no-store' })
      .then((r) => {
        if (!ctrl.signal.aborted) set(r.data);
      })
      .catch((e) => {
        if (!ctrl.signal.aborted) fail(e.message || '读取失败');
      })
      .finally(() => {
        if (!ctrl.signal.aborted) wait(false);
      });
    return () => ctrl.abort();
  }, [key, refresh]);
  // A changed query must not briefly show the previous member or rule.
  if (loaded.current !== request) return { data: undefined, error: '', busy: true };
  return { data, error, busy };
}
