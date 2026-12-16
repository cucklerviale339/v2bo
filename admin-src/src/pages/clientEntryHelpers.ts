export type ClientEntryServerOption = { value: string; label: string };

export function memberKey(member: any) {
  const serverType = String(member?.server_type || member?.serverType || '').trim();
  const serverID = String(member?.server_id ?? member?.serverID ?? '').trim();
  return serverType && serverID ? `${serverType}:${serverID}` : '';
}

export function splitMemberKey(value: any) {
  const raw = String(value || '').trim();
  const index = raw.indexOf(':');
  if (index <= 0) return null;
  const serverType = raw.slice(0, index).trim();
  const serverID = Number(raw.slice(index + 1));
  if (!serverType || !Number.isFinite(serverID) || serverID <= 0) return null;
  return { server_type: serverType, server_id: serverID };
}

function isVisibleNode(row: any) {
  const raw = row?.show;
  if (raw === undefined || raw === null || raw === '') return true;
  if (typeof raw === 'boolean') return raw;
  const text = String(raw).trim().toLowerCase();
  return text !== '0' && text !== 'false' && text !== 'hidden' && text !== 'hide';
}

function nodeLabel(row: any, presentation: boolean) {
  const type = String(row?.type || '').trim();
  const id = row?.id ?? row?.server_id ?? '';
  const name = String(row?.name || row?.remarks || '').trim() || `${type || 'node'} #${id}`;
  const host = String(row?.host || '').trim();
  const port = String(row?.port || row?.server_port || '').trim();
  const endpoint = !presentation && host ? `${host}${port ? `:${port}` : ''}` : '';
  return [name, type && `/${type}`, id && `#${id}`, endpoint && `(${endpoint})`].filter(Boolean).join(' ');
}

export function buildVisibleServerOptions(nodes: any[], presentation = false) {
  return nodes.filter(isVisibleNode).map((row) => {
    const value = memberKey({ server_type: row?.type, server_id: row?.id });
    if (!value) return null;
    return { value, label: nodeLabel(row, presentation) };
  }).filter(Boolean) as ClientEntryServerOption[];
}

export function visibleMemberNames(row: any, visibleServerOptionMap: Record<string, string>) {
  return (Array.isArray(row?.members) ? row.members : [])
    .map((member: any) => {
      const key = memberKey(member);
      return key && visibleServerOptionMap[key] ? visibleServerOptionMap[key] : '';
    })
    .filter(Boolean);
}

// An editor only lists visible nodes. Keep hidden associations and their relative
// order, even when the operator removes every visible node or changes the name.
export function retainHiddenMembers(row: {members?: unknown[]} | undefined, visible: Set<string>, selected: string[]) {
  const original = (row?.members || []).map(memberKey).filter(Boolean);
  const chosen = new Set((selected || []).filter(key => visible.has(key)));
  const kept = original.filter(key => !visible.has(key) || chosen.has(key));
  return Array.from(new Set([...kept, ...chosen]));
}

export function normalizeEntryForVisibleMembers(row: any = {}, visibleMemberKeys?: Set<string>) {
  const members = (Array.isArray(row.members) ? row.members : [])
    .map(memberKey)
    .filter((key) => key && (!visibleMemberKeys || visibleMemberKeys.has(key)));
  return { ...row, members };
}

export type DisplayGroup = {
  id: number;
  code: string;
  name: string;
  display_name: string;
  show: 0 | 1;
  hide_member_nodes: boolean;
  legacy_source_count: number;
  members: {server_type:string; server_id:number}[];
};

export type DisplaySelection = {
  display_name: string;
  show: boolean;
  hide_member_nodes: boolean;
  members: string[];
};

// Only presentation fields may cross this boundary. A stale response or
// missing member list must never be interpreted as an empty group.
export function readDisplayGroup(row: DisplayGroup): DisplayGroup {
  const code = String(row?.code || '').trim();
  if (!row || !Number.isSafeInteger(row.id) || row.id < 1 || !code ||
    ![0,1].includes(row.show) || typeof row.hide_member_nodes !== 'boolean' ||
    !Number.isSafeInteger(row.legacy_source_count) || row.legacy_source_count < 0 ||
    !Array.isArray(row.members)) {
    throw new Error('客户端分组数据不完整，请刷新后台后重试');
  }
  const members = row.members.map(member => {
    const parsed = splitMemberKey(memberKey(member));
    if (!parsed || !Number.isSafeInteger(parsed.server_id)) throw new Error('节点关联数据异常，请刷新后重试');
    return parsed;
  });
  return {
    id:row.id, code, name:String(row.name || ''), display_name:String(row.display_name || row.name || ''),
    show:row.show, hide_member_nodes:row.hide_member_nodes, legacy_source_count:row.legacy_source_count, members,
  };
}

export function displaySelection(row: DisplayGroup | undefined, visible: Set<string>): DisplaySelection {
  return {
    display_name:row?.display_name || row?.name || '',
    show:row ? row.show === 1 : true,
    hide_member_nodes:!!row?.hide_member_nodes,
    members:normalizeEntryForVisibleMembers(row,visible).members,
  };
}

export function displayPayload(row: DisplayGroup | undefined, visible: Set<string>, fields: DisplaySelection) {
  const title=String(fields.display_name || '').trim();
  if (!title) throw new Error('请填写客户端分组名称');
  if (typeof fields.show !== 'boolean' || typeof fields.hide_member_nodes !== 'boolean' ||
    !Array.isArray(fields.members) || fields.members.some(key => !visible.has(key))) {
    throw new Error('节点列表或显示选项已变化，请刷新后重新选择');
  }
  const keys=retainHiddenMembers(row,visible,fields.members);
  const members=keys.map((key,index) => {
    const member=splitMemberKey(key);
    if (!member || !Number.isSafeInteger(member.server_id)) throw new Error('节点编号有误，请刷新后重试');
    return {...member,sort:index+1};
  });
  return {
    ...(row ? {id:row.id,code:row.code} : {}),
    name:row && row.name && row.name !== row.display_name ? row.name : title,
    display_name:title, show:fields.show ? 1 : 0, hide_member_nodes:fields.hide_member_nodes, members,
  };
}
