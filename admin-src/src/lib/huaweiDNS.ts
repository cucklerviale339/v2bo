export const huaweiDNSPath = '/dns/huawei';
export const huaweiRecordTypes = ['A', 'AAAA', 'CNAME', 'TXT', 'MX', 'SRV', 'CAA', 'NS'];
export const huaweiLineGroups = [
  { value: 'default', label: '默认' },
  { value: 'isp', label: '运营商' },
  { value: 'region', label: '地域' },
  { value: 'other', label: '其他' },
] as const;
export type HuaweiLineGroup = typeof huaweiLineGroups[number]['value'];
export type HuaweiLineOption = { label: string; value: string; lineName: string; group: HuaweiLineGroup };
export const defaultHuaweiLine: HuaweiLineOption = {
  label: '全网默认', value: 'default_view', lineName: '默认', group: 'default',
};
export const maxHuaweiTTL = 2147483647;

export type HuaweiConfig = {
  configured: boolean;
  credential_masked?: string;
  source?: string;
  ddns_ttl?: number;
  ttl_env?: boolean;
  problem?: string;
};

type HuaweiLine = { id: string; name: string; father_id?: string; source?: string };
type ZoneRef = { id: string | number; name: string };
type RecordRef = { id: string | number; version?: string };
export type HuaweiChange = {
  action: 'create' | 'edit' | 'delete' | 'ENABLE' | 'DISABLE';
  id: string;
  previous?: string;
};

// The first list read may still show the old snapshot, even when the write
// has been accepted. Only re-read the list, never repeat the mutation.
export function huaweiNeedsRefresh(rows: (RecordRef & { status: string })[], change?: HuaweiChange) {
  if (rows.some(row => row.status.startsWith('PENDING_'))) return true;
  if (!change) return false;
  const row = rows.find(row => row.id === change.id);
  if (!row) return change.action === 'create';
  if (row.status === 'ERROR') return false;
  switch (change.action) {
    case 'delete': return true;
    case 'edit': return !!change.previous && row.version === change.previous;
    case 'ENABLE': return row.status === 'DISABLE';
    case 'DISABLE': return row.status === 'ACTIVE' || row.status === 'ENABLE';
    default: return false;
  }
}

type RecordForm = {
  sub_domain: string; record_type: string; record_line_id?: string;
  ttl: number; weight?: number | null; value: string;
};

// ISP and REGION are virtual roots. A province below an ISP is still
// carrier-specific, even if its displayed name matches a geographic line.
export function huaweiLineOptions(lines: HuaweiLine[]): HuaweiLineOption[] {
  const byId = new Map<string, HuaweiLine>();
  for (const line of lines) {
    if (!line.id || line.id === defaultHuaweiLine.value) continue;
    const previous = byId.get(line.id);
    if (!previous || (!previous.father_id && line.father_id)) byId.set(line.id, line);
  }

  const top: HuaweiLineOption[] = [];
  const nested: HuaweiLineOption[] = [];
  for (const line of byId.values()) {
    const path = [line];
    const seen = new Set([line.id]);
    let parent = line.father_id;
    while (parent && byId.has(parent) && !seen.has(parent)) {
      seen.add(parent);
      const node = byId.get(parent)!;
      path.unshift(node);
      parent = node.father_id;
    }
    let group: HuaweiLineGroup = 'other';
    if (line.source !== 'custom' && line.source !== 'group') {
      if (parent === 'ISP') group = 'isp';
      if (parent === 'REGION') group = 'region';
    }
    // Huawei repeats the root name in descendants, e.g. 电信_广东.
    const prefix = path[0].name + '_';
    const components = path.map(item => {
      const name = item.name || item.id;
      return name.startsWith(prefix) ? name.slice(prefix.length) : name;
    });
    if (line.source === 'custom') components.unshift('自定义');
    if (line.source === 'group') components.unshift('线路组');
    const choices = path.length === 1 ? top : nested;
    choices.push({ value: line.id, label: components.join(' / '), lineName: line.name || line.id, group });
  }
  return [defaultHuaweiLine, ...top, ...nested];
}

export function huaweiLineLabel(line?: HuaweiLineOption, id = '') {
  if (!line) return id;
  if (line.group === 'isp') return '运营商 · ' + line.label;
  if (line.group === 'region') return '地域 · ' + line.label;
  return line.label;
}

export function matchesHuaweiLine(query: string, option?: HuaweiLineOption) {
  if (!option) return false;
  const keyword = query.trim().toLowerCase();
  if (option.label.toLowerCase().includes(keyword) || option.value.toLowerCase().includes(keyword)) return true;
  // Accept either 广东电信 or 电信广东 for 电信 / 华南地区 / 广东.
  const names = option.lineName.toLowerCase().split('_');
  const compact = keyword.replace(/[\s_/]+/g, '');
  return names.join('').includes(compact) || names.reverse().join('').includes(compact);
}

// Huawei paginates the search before the administrator's line category
// is applied. Read the complete search result only for category filters.
export async function huaweiRecordsForFilter<T extends { id: string }>(
  getPage: (page: number, size: number) => Promise<{ data: T[]; total: number }>,
) {
  const size = 100;
  // Immediately after a change, two pages may describe different snapshots.
  // Discard partial data and retry the read once. Never repeat the write.
  for (let attempt = 0; attempt < 2; attempt++) {
    const rows = new Map<string, T>();
    let expected: number | undefined;
    for (let page = 1; ; page++) {
      const { data, total } = await getPage(page, size);
      expected ??= total;
      if (!Number.isSafeInteger(total) || expected !== total || !Array.isArray(data) ||
          data.length !== Math.min(size, total - rows.size)) break;
      const before = rows.size;
      for (const row of data) {
        if (row.id) rows.set(row.id, row);
      }
      if (rows.size !== before + data.length) break;
      if (rows.size === total) return { data: [...rows.values()], total };
    }
  }
  throw new Error('解析记录列表已变化，请刷新后重试');
}

export function huaweiReference(zone: ZoneRef, record?: RecordRef | null) {
  if (!zone.name || typeof zone.id !== 'string' || !zone.id) throw new Error('请刷新华为云域名');
  if (record && (typeof record.id !== 'string' || !record.id || !record.version)) {
    throw new Error('记录版本缺失，请刷新列表后重试');
  }
  return {
    domain: zone.name, domain_id: zone.id,
    ...(record ? { record_id: record.id, version: record.version } : {}),
  };
}

export function huaweiPayload(zone: ZoneRef, record: RecordRef | null, fields: RecordForm) {
  const records = fields.value.split(/\r?\n/).map(value => value.trim()).filter(Boolean);
  if (!records.length) throw new Error('请填写记录值');
  if (fields.record_type === 'CNAME' && records.length !== 1) throw new Error('CNAME 仅支持一个目标');
  if (new Set(records).size !== records.length) throw new Error('请移除重复的记录值');
  return {
    ...huaweiReference(zone, record),
    sub_domain: fields.sub_domain.trim(), record_type: fields.record_type,
    record_line_id: fields.record_line_id || defaultHuaweiLine.value,
    records, ttl: fields.ttl, weight: fields.weight ?? undefined,
  };
}

export function huaweiTime(raw: string) {
  if (!raw) return '—';
  const date = new Date(/[zZ]|[+-]\d\d:?\d\d$/.test(raw) ? raw : raw + 'Z');
  return Number.isFinite(date.getTime()) ? date.toLocaleString('zh-CN', { hour12: false }) : raw;
}

export function huaweiValueHint(type: string) {
  switch (type) {
    case 'MX': return '每行一个优先级和邮件服务器，例如 10 mail.example.com.';
    case 'TXT': return '每行一条 TXT，未加双引号时自动补齐。';
    case 'SRV': return '每行填写优先级、权重、端口和目标，例如 10 5 443 app.example.com.';
    case 'CAA': return '例如 0 issue "example.com"';
    case 'CNAME': return '填写一个目标域名，例如 edge.example.com.';
    default: return '每行一个值。保存时会更新整个记录集，需保留的值请勿删去。';
  }
}
