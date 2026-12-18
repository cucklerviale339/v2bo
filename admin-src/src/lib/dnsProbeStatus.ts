export type ProbeStatus = {
  enabled: boolean;
  online?: boolean;
  last_heartbeat_at?: number;
  status_checked_at?: number;
  received_at_ms?: number;
};

// Only a fresh server snapshot can confirm online/offline. A failed browser
// refresh is not evidence that the probe stopped sending heartbeats.
export function dnsProbeStatus(probe: ProbeStatus | undefined, nowMS: number, offlineSec = 90): 'online' | 'offline' | 'disabled' | 'stale' {
  if (!probe?.enabled) return 'disabled';
  if (!Number.isFinite(probe.received_at_ms) || nowMS - probe.received_at_ms >= 60000) return 'stale';
  if (offlineSec === 90 && typeof probe.online === 'boolean') return probe.online ? 'online' : 'offline';
  if (!Number.isFinite(probe.last_heartbeat_at) || probe.last_heartbeat_at <= 0 || offlineSec <= 0) return 'offline';
  const checked = probe.status_checked_at;
  if (Number.isFinite(checked) && checked > 0 && Number.isFinite(probe.received_at_ms)) {
    return probe.last_heartbeat_at <= checked && checked - probe.last_heartbeat_at <= offlineSec ? 'online' : 'offline';
  }
  // Compatibility when loading an older backend during an upgrade.
  const now = Date.now() / 1000;
  return probe.last_heartbeat_at <= now && now - probe.last_heartbeat_at <= offlineSec ? 'online' : 'offline';
}

export function dnsProbeOnline(probe: ProbeStatus | undefined, nowMS: number, offlineSec = 90): boolean {
  return dnsProbeStatus(probe, nowMS, offlineSec) === 'online';
}

export type ProbeActivity = {
  dns_at: number; monitor_at: number; last_result_at: number;
  dns_count: number; entry_count: number; port_count: number; pool_count: number; run_count: number;
};

type FleetMember = ProbeStatus & { public_ip?: string; activity?: ProbeActivity };

// The two streams refresh independently. "Online" alone cannot establish a
// task count, and an old agent that sends no receipts is never counted as idle.
export function probeWorkStatus(probe: FleetMember, nowMS: number) {
  const a = probe.activity;
  const state = dnsProbeStatus(probe, nowMS);
  const now = probe.status_checked_at || 0;
  const fresh = (at?: number) => state === 'online' && at > 0 && at <= now && now - at <= 90;
  const dns = fresh(a?.dns_at), monitor = fresh(a?.monitor_at);
  const count = dns && monitor ? a.dns_count + a.entry_count + a.port_count + a.pool_count + a.run_count : null;
  const pending = state === 'online' && !dns && !monitor;
  const poolOnly = count != null && count > 0 && count === a.pool_count;
  const label = state !== 'online' ? '—' : pending ? '任务未确认' : !monitor ? '监控未确认' : !dns ? 'DNS 未确认'
    : count === 0 ? '在线无任务' : poolOnly ? count + ' 项任务 · 仅备用 IP' : count + ' 项任务';
  return { label, dns, monitor, count, poolOnly, idle: count === 0, incomplete: state === 'online' && count == null };
}
export const probeFleetSummary = (items: readonly FleetMember[], nowMS: number) => {
  let online = 0, disabled = 0, stale = 0, offline = 0, neverSeen = 0, clockError = 0, unknownExit = 0;
  let idle = 0, missing = 0;
  const exits = new Map<string, number>();
  for (const item of items) {
    const state = dnsProbeStatus(item, nowMS);
    if (state === 'disabled') { disabled++; continue; }
    if (state === 'stale') { stale++; continue; }
    if (item.last_heartbeat_at != null && item.status_checked_at != null &&
        (item.last_heartbeat_at < 0 || item.last_heartbeat_at > item.status_checked_at)) { clockError++; continue; }
    if (state === 'offline') {
      if (item.last_heartbeat_at) offline++;
      else neverSeen++;
      continue;
    }
    online++;
    const work = probeWorkStatus(item, nowMS);
    if (work.idle) idle++;
    if (work.incomplete && item.activity && (item.activity.dns_at || item.activity.monitor_at)) missing++;
    const address = item.public_ip?.trim().toLowerCase();
    if (!address) unknownExit++;
    else exits.set(address, (exits.get(address) || 0) + 1);
  }
  const shared = [...exits.values()].filter(count => count > 1).length;
  const enabled = items.length - disabled;
  const issues: string[] = [];
  if (stale) issues.push(stale + ' 台状态未刷新，请先刷新');
  if (clockError) issues.push(clockError + ' 台心跳时间异常');
  if (neverSeen) issues.push(neverSeen + ' 台从未上报');
  if (offline) issues.push(offline + ' 台离线');
  if (enabled === 0) issues.push('没有启用的探针');
  else if (!online && !stale) issues.push('暂无在线探针，无法据此判断入口故障');
  else if (online === 1 && !stale) issues.push('仅 1 台在线，缺少其他线路交叉验证');
  if (idle) issues.push(idle + ' 台在线但没有领取任务，请检查监控是否启用、入口是否已绑定');
  if (missing) issues.push(missing + ' 台任务确认不完整，请检查探针版本与上报');
  if (shared) issues.push(shared + ' 个出口由多台探针共用，请核对线路独立性');
  if (unknownExit) issues.push(unknownExit + ' 台未上报出口 IP');
  const severity: 'error' | 'warning' | 'success' = !online && !stale ? 'error' : issues.length ? 'warning' : 'success';
  return { enabled, online, disabled, stale, offline, neverSeen, clockError, unknownExit, shared, exits: exits.size, issues, severity };
};
