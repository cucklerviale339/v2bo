import React, { useState, useEffect } from 'react';
import { Alert, Modal, Space } from 'antd';
import { apiGet } from '../lib/api';

export type Route = { Host: string; Node: string; Source: string; GroupID: number; Root: number };
export type Member = {
  Outside?: boolean;
  ID: number;
  Email: string;
  Rule: number;
  BoundGroup?: number;
  Valid: boolean;
  Config: string;
  Routes: Route[] | null;
  Changed: boolean;
  Before: string;
  After: string;
};
export type Stats = {
  Accounts: number;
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
  (({ stable: '稳定组', whitelist: '白名单', ordinary: '普通组' }) as Record<string, string>)[v] || v;
export function link(id: number, label?: string) {
  return (
    <a
      href={'#/server/address?allocation=' + id}
      onClick={(e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        window.dispatchEvent(new CustomEvent('entry-open', { detail: id }));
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
  if (!s.Accounts) return '无匹配用户';
  if (!s.Valid) return '无有效用户';
  if (s.Sources['无可见节点'] === s.Valid) return '无可见节点';
  if (s.Sources['无可见节点']) return '部分无可见节点';
  if (s.Direct === s.Valid) return '全部直发';
  if (s.Direct) return '部分直发';
  if (s.Sources['额外节点']) return '额外节点';
  return '全部覆盖';
}
export async function confirmChange(group: Group, action: string) {
  const { data: d }: { data: Report } = await apiGet(path, { id: group.id, fresh: 1 }, { cache: 'no-store' });
  const deps = new Set([
    ...Object.values(d.Rules).flatMap((s) => Object.keys(s.Dependencies)),
    ...Object.values(d.Recovery).flat().map(String),
    ...(d.Linked || []).map(String),
  ]);
  const blocked = action === '删除' && (deps.size > 0 || !!group.bindings?.length || !!d.Scope);
  return new Promise<boolean>((resolve) =>
    Modal.confirm({
      title: action + '地址组 · ' + group.name,
      okText: '确认' + action,
      cancelText: '取消',
      okButtonProps: { danger: true, disabled: blocked },
      content: (
        <Space direction="vertical">
          <span>
            当前绑定 {group.bindings?.length || 0} 个节点 ·{' '}
            {d.Enabled ? '有效订阅 ' + d.Total + ' 人 · 直发 ' + d.Direct + ' 人' : '已停用，未计算启用影响'}
          </span>
          {d.Scope && (
            <span>
              本组已启用成员归属。{d.Enabled ? '停用后本组分配暂停生效。' : '启用后恢复按成员归属下发。'}
            </span>
          )}
          <span>
            关联及原入口恢复分组 {deps.size} 个{' '}
            {Array.from(deps)
              .map((x) => '#' + x)
              .join(' ')}
          </span>
          <span>
            存在业务依赖的规则{' '}
            {Object.values(d.Rules).filter((x) => Object.keys(x.Dependencies).length).length} 条 · 原入口关联{' '}
            {Object.keys(d.Recovery).length} 个
          </span>
          <Alert
            type="warning"
            message={
              blocked
                ? '请先处理绑定及分组依赖，当前不能删除。'
                : '以上为当前配置。确认后立即生效，变更前自动备份。'
            }
          />
        </Space>
      ),
      onOk: () => resolve(true),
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
  useEffect(() => {
    const ctrl = new AbortController();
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
  return { data, error, busy };
}
