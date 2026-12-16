export type Source = 'default' | 'group' | 'feedback' | 'insider' | 'extra' | 'unknown';
export type Health = 'healthy' | 'unknown' | 'unhealthy';
export type Policy = 'smart' | 'failover' | 'fixed';
export type PromotionPolicy = 'paused' | 'observation' | 'all' | 'inherit';
export type StageRole = 'stable' | 'whitelist';
export const stageLabels:Record<StageRole,string>={stable:'稳定组',whitelist:'老实人组'};
export type MemberFilter = '' | 'default' | 'expected' | 'covered' | 'insider' | 'feedback' | 'hidden' | 'inactive' | 'actual' | 'unknown';
export type Bucket = 'changed' | 'same' | 'later' | 'conflict' | 'skipped';
export type GroupTab = 'main' | 'empty' | 'attention' | 'vacant';
export interface RoutingState {
  enabled: boolean;
  at: number;
  snapshot: number;
  auto_enabled: boolean;
  promotion_paused?: boolean;
  promotion_observation_only?: boolean;
}
export interface Scope {
  id: number;
  name: string;
  nodes: number;
  defaults: number;
  assigned: number;
  expected: number;
  receive_group: number;
  promotion_paused?: boolean;
  enabled: boolean;
}
export interface Group {
  manual_only?:boolean;
  defaults?:number;
  auto_status?:string;
  roster_frozen?:boolean;
  promotion_reason?:string;
  id: number;
  address: number;
  name: string;
  host: string;
  normal_host: string;
  temporary_host?: string;
  kind: string;
  role: string;
  policy: Policy;
  active: boolean;
  total: number;
  expected: number;
  actual: number;
  covered: number;
  feedback_covered?: number;
  inactive: number;
  hidden: number;
  unknown: number;
  health: Health;
  check_port?: number;
  review_at: number;
  note: string;
  revision: number;
  generation: number;
  root: number;
  parent: number;
  origin_ids?: number[];
  auto_reason?: string;
  healthy_since?: number;
  checked_at?: number;
  since?: number;
}
export interface Change {
  source_groups?:number[];
  moved?:number;
  remaining?:number;
  reserve_host?:string;
  id: number;
  address: number;
  group: number;
  action: string;
  at: number;
  note: string;
  users: number;
  changed: number;
  recoverable: boolean;
  marked_at?: number;
  closed_at?: number;
  event?: number;
  actor: number;
  from: string;
  to: string;
}
export interface AddressReference {
  configured?: boolean;
  host: string;
  source: Source;
  group: number;
  address: number;
  rule: number;
  users: number;
  actual: number;
  health: Health;
  check_port?: number;
  nodes: number;
}
export interface ManagedNode {
  rate?: string;
  key: string;
  name: string;
  address: number;
  host: string;
  visible: boolean;
  independent: boolean;
  port: string;
}
export function nodeRate(node:Pick<ManagedNode,'rate'>) {
  const rate=String(node.rate??'').trim();
  return !rate?'未提供倍率':/^\d+(?:\.\d+)?$/.test(rate)?rate+'×':rate;
}
export const probeCarriers=['电信','联通','移动','其他',''] as const;
export interface ProbeCarrier {
  id:number;
  name:string;
  carrier:typeof probeCarriers[number];
}
export interface Board extends RoutingState {
  breakdown?:{valid:number;covered:number;feedback_covered?:number;expected:number;defaults:number;unknown:number;hidden:number};
  carriers?:ProbeCarrier[];
  complete: boolean;
  since: number;
  address: number;
  scopes: Scope[];
  groups: Group[];
  feedback?: Group[];
  changes: Change[];
  events: Change[];
  references: AddressReference[];
  nodes: ManagedNode[];
  insiders: {id:number;count:number}[];
  issues: string[];
}
export interface Decision {
  independent?:boolean;
  node: string;
  name: string;
  address: number;
  group: number;
  rule: number;
  host: string;
  source: Source;
  reason: string;
  unknown: boolean;
  port: number;
}
export interface Receipt extends Pick<Decision,'host'|'node'|'group'|'address'|'source'|'rule'|'port'> {
  count:number;
  last_at:number;
}
export interface Member {
  conditional?: boolean;
  restricted_by?:number[];
  downloadable?:boolean;
  id: number;
  email: string;
  group: number;
  status: MemberFilter;
  valid: boolean;
  routes: Decision[];
  under_routes?: Decision[];
  base_routes?: Decision[];
  feedback_group?: number;
  receipts?: Receipt[];
  reason: string;
  actual: number;
}
export interface Members {
  total: number;
  at: number;
  complete: boolean;
  since: number;
  items: Member[];
  ids: number[];
}
export interface MemberQuery {
  address?: number;
  group?: number;
  user?: number;
  source?: Source;
  rule?: number;
  host?: string;
  filter?: MemberFilter;
  q?: string;
  ua?: string;
  page?: number;
  size?: number;
  hours?: number;
  valid?: number;
  unbound?: number;
  all?: number;
}
export interface Impact {
  user: number;
  before: string;
  after: string;
  bucket: Bucket;
  reason: string;
  nodes: string[];
  node_set?: number;
}
// Large changes reference an immutable list of labels. Reuse its array
// rather than creating a copy of hundreds of labels for every account.
export function expandImpactNodes(rows:Impact[],sets?:string[][]):Impact[]{
  const bad=()=>new Error('变更中的节点明细不完整，请刷新后重新核对');
  if(sets!==undefined&&(!Array.isArray(sets)||sets.some(set=>!Array.isArray(set)||!set.length||set.some(v=>typeof v!=='string'))))throw bad();
  if(!sets && !rows.some(row=>row?.node_set!=null))return rows;
  return rows.map(row=>{
    if(row?.node_set==null)return row;
    const i=row.node_set;
    if(!Number.isSafeInteger(i)||i<=0||!sets?.[i-1]||row.nodes?.length)throw bad();
    return {...row,nodes:sets[i-1]};
  });
}
export type DeletedGroup = Pick<Group,'id'|'address'|'name'|'host'>;
export interface Preview {
  deleted_groups?:DeletedGroup[];
  node_sets?:string[][];
  group?:number;
  address?:number;
  revision: string;
  action: string;
  committed: boolean;
  id: number;
  changed: number;
  same: number;
  later: number;
  skipped: number;
  conflicts: number;
  total: number;
  warnings: string[];
  blocked: string[];
  items: Impact[];
}
export interface Insider {
  exclude_independent?: boolean;
  id?: number;
  name: string;
  host: string;
  enabled: number;
  match_user_ids: string[];
  match_user_id_ranges: string[];
  extra_nodes: string[];
  extra_nodes_position: 'before' | 'replace';
}
export const actionLabels = {
  carrier:'设置探针运营商',
  scope:'节点地址组',
  scopeArchive:'归档地址组',
  nodeHost:'修改节点默认地址',
  mark:'标记服务器故障',
  dismiss:'结束事件',
  bind:'调整节点绑定',
  create:'新建分组',
  move:'分配成员',
  release:'解除分配',
  merge:'合并分组',
  host:'更换入口',
  rename:'修改组名',
  archive:'历史归档',
  deleteEmpty:'删除空组',
  policy:'调整处理策略',
  temporary:'临时切换',
  hold:'人工接管',
  extend:'延长维护',
  return:'回切常用入口',
  keep:'将临时入口设为常用',
  resume:'结束人工接管',
  restore:'恢复事件前的分配',
  split:'拆分成员',
  settings:'范围设置',
  automatic:'自动处理总开关',
  insider:'全局规则',
  insiderDelete:'删除全局规则',
  serverSave:'保存节点',
  serverUpdate:'更新节点',
  serverDelete:'删除节点',
  serverCopy:'复制节点',
  promote:'阶段晋级',
  stageMove:'人工调整阶段',
  stageCreate:'新建阶段组',
  promotion:'自动晋级设置',
  feedbackCreate:'新建反馈组',
  feedbackAdd:'加入反馈组',
  feedbackRemove:'退出反馈组',
};
export type Action = keyof typeof actionLabels;
export interface Command {
  action: Action;
  address?: number;
  group?: number;
  target?: number;
  groups?: number[];
  users?: number[];
  nodes?: string[];
  name?: string;
  host?: string;
  policy?: Policy | PromotionPolicy | StageRole;
  note?: string;
  hours?: number;
  event?: number;
  enabled?: boolean;
  accept_unknown?: boolean;
  shared?: boolean;
  insider?: Insider;
  server?: {type:string;id:number;values: Record<string, unknown>};
}

export type ChangeDetails = {change: Change;items:Impact[];node_sets?:string[][];deleted_groups?:DeletedGroup[]};
export const policyLabels: Record<Policy,string> = {
  smart: '自动处理', failover: '仅保通', fixed: '固定不动',
};
export const promotionLabels: Record<PromotionPolicy,string> = {
  paused:'暂停自动晋级', observation:'仅未冻结的普通观察组', all:'所有符合条件的组', inherit:'跟随全站',
};
export function sitePromotion(state:RoutingState):PromotionPolicy {
  return state.promotion_paused?'paused':state.promotion_observation_only?'observation':'all';
}
export const sourceLabels: Record<Source,string> = {
  group:'成员分组', feedback:'全站反馈', default:'节点默认', insider:'内鬼管理', extra:'额外节点', unknown:'未能判定',
};
export const healthLabels: Record<Health,string> = {healthy:'正常', unknown:'健康未知', unhealthy:'异常'};
export const filterLabels: Record<MemberFilter,string> = {
  '':'全部', expected:'分组下发', default:'节点默认', inactive:'订阅无效', hidden:'无可见节点',
  covered:'全局覆盖', insider:'内鬼覆盖', feedback:'反馈覆盖', unknown:'未能判定', actual:'实际响应',
};
// Total coverage is still supplied for older clients. Display the two
// disjoint winning actions, never add feedback to that total a second time.
export function coverageRows(value?:{covered:number;feedback_covered?:number}):[MemberFilter,string,number][] {
  const total=value?.covered??0;
  const feedback=value?.feedback_covered;
  if(feedback==null || !Number.isSafeInteger(feedback) || feedback<0 || feedback>total)
    return [['covered',filterLabels.covered,total]];
  return [['insider',filterLabels.insider,total-feedback],['feedback',filterLabels.feedback,feedback]];
}
export const bucketLabels: Record<Bucket,string> = {
  changed:'现在改变', same:'只改归属', later:'以后影响', conflict:'待处理', skipped:'已跳过',
};
export const count = (n?: number|null) => n == null ? '—' : Number(n).toLocaleString('zh-CN');
export const time = (at?: number) => at ? new Date(at*1000).toLocaleString('zh-CN', { hour12:false }) : '—';
export const actionName = (key:string) => Object.prototype.hasOwnProperty.call(actionLabels,key)
  ? actionLabels[key as Action] : key;
export const groupName = (group:Pick<Group,'id'|'name'>) => '#' + group.id + ' ' + (group.name || '未命名');
export const scopeName = (id:number,scopes:Scope[]) => (id && scopes.find(g=>g.id===id)?.name) || (id ? '#' + id : '未绑定');
export const memberKind = (g:Pick<Group,'role'|'kind'>) => {
  if (g.role === 'stable') return stageLabels.stable;
  if (g.role === 'whitelist') return stageLabels.whitelist;
  if (g.role === 'feedback') return '手动反馈组';
  if (g.role === 'review') return '复核中';
  return ({candidate:'待观察', observation:'观察中', confirmed:'已确认', recent:'近期接收'} as Record<string,string>)[g.kind] || '普通组';
};
export const describeSource = (route:Pick<Decision,'group'|'source'|'rule'>) => {
  if (route.source === 'group' && route.group) return '分组 #' + route.group;
  if (route.source === 'feedback' && route.group) return '反馈组 #' + route.group;
  if (route.source === 'insider' && route.rule) return '内鬼规则 #' + route.rule;
  if (route.source === 'extra' && route.rule) return '额外节点 · 规则 #' + route.rule;
  return sourceLabels[route.source] || '未能判定';
};
export function canReceive(g:Group) {
  return g.active && !g.review_at && !g.temporary_host && g.role==='ordinary' && g.kind!=='confirmed';
}
export function stageTargets(groups:Group[],source?:Group) {
  const available=(g:Group)=>g.active && !g.review_at && !g.temporary_host && g.kind!=='confirmed';
  if(!source || !available(source) || source.address<=0 || source.role==='feedback' || source.role==='review')return [];
  return groups.filter(g=>g.id!==source.id && g.address===source.address && available(g) &&
    (g.role==='stable' || g.role==='whitelist'));
}
export function mergeProblem(groups:Group[]) {
  if(groups.length<2)return '请选择至少两个组';
  if(groups.some(g=>g.role==='feedback'))return '手动反馈组不参与合并';
  if(groups.some(g=>!g.active || g.review_at || g.temporary_host))return '归档或维护中的组不能合并';
  if(groups.some(g=>g.kind==='confirmed'))return '确认名单不能直接合并';
  if(groups.some(g=>g.address!==groups[0].address))return '仅能合并同一节点范围内的组';
  if(groups.some(g=>g.role!==groups[0].role || g.policy!==groups[0].policy))return '所选分组的阶段或策略不同，可批量换址并保留各自的组';
  if(groups.filter(g=>!g.total).length>1)return '最多保留一个空组作为合并目标';
  return '';
}
export function relevantEvent(e:Change) {
  return !!(!e.closed_at && (e.action==='split'||e.marked_at||(e.action==='temporary'&&!e.actor)));
}
export function isGroupChange(row:Change,group:Group) {
  return row.address===group.address && (row.group===group.id || !!row.source_groups?.includes(group.id)) && !row.action.startsWith('insider');
}
export function emptyGroupProblem(g:Group,board:Pick<Board,'scopes'|'address'|'events'|'feedback'>) {
  if(g.address===0 || g.role==='feedback'){
    if(g.address!==0 || g.role!=='feedback' || !board.feedback?.some(f=>f.address===0 && f.role==='feedback' && f.id===g.id))return '请在全站反馈中核对该组';
  } else if(g.address!==board.address || !board.scopes.some(s=>s.id===g.address))return '该组不在当前可操作范围内';
  if(g.total!==0)return '仅可删除在册成员为零的组';
  if(g.review_at || g.temporary_host)return '请先结束维护或复核临时入口';
  if(board.scopes.some(s=>s.id===g.address && s.receive_group===g.id))return '请先在范围设置中更换新用户接收组';
  if(board.events.some(e=>isGroupChange(e,g) && relevantEvent(e)))return '请先处理关联的待办事件';
  return '';
}
export function tabFor(g:Group,tab:GroupTab,events:Change[] = []) {
  if (tab === 'vacant') return g.total===0;
  if (!g.active) return false;
  const pending = !!(g.review_at || g.temporary_host || g.unknown || g.health==='unhealthy'
    || events.some(e=>isGroupChange(e,g) && relevantEvent(e)));
  if (tab === 'attention') return pending;
  if (tab === 'empty') return !g.expected;
  return g.expected>0 || pending;
}
export function numericSearch(q:string) {
  const value = q.trim().match(/^#?\s*([1-9]\d*)$/);
  return value && Number.isSafeInteger(Number(value[1])) ? Number(value[1]) : 0;
}
export function multiGroupQuery(text:string) {
  const terms=text.trim().split(/[,，、;；\s]+/).filter(Boolean);
  if(terms.length<2)return [];
  const ids=terms.map(numericSearch);
  return ids.every(Boolean)?Array.from(new Set(ids)):[];
}
export function eventMatches(row:Change,term:string) {
  const q=term.trim().toLowerCase();
  if(!q)return true;
  const id=numericSearch(q);
  if(id)return row.id===id || row.event===id ||
    (!row.action.startsWith('insider') && (row.group===id || !!row.source_groups?.includes(id)));
  const parsed=q.match(/^(?:(\d{4})[./-])?(\d{1,2})[./-](\d{1,2})$/);
  if(parsed){
    const date=new Date(row.at*1000);
    return (!parsed[1]||Number(parsed[1])===date.getFullYear()) &&
      Number(parsed[2])===date.getMonth()+1 && Number(parsed[3])===date.getDate();
  }
  return [row.note,row.from,row.to,actionName(row.action),time(row.at)].some(s=>s?.toLowerCase().includes(q));
}
export function matchesGroup(group:Group,q:string) {
  const id=numericSearch(q);
  if(id) return group.id===id;
  const needle=q.trim().toLowerCase();
  return !needle || [group.name, group.normal_host, group.host, group.temporary_host, memberKind(group), group.roster_frozen?'名单冻结':'']
    .some(value=>value && value.toLowerCase().includes(needle));
}
export function matchingOrigins(group:Group,id:number) {
  return id>0 && group.id!==id && (group.root===id || group.parent===id || (group.origin_ids||[]).includes(id));
}
export function matchRule(row:Insider,query:string) {
  const q=query.trim().toLowerCase();
  if(!q)return true;
  if(q.startsWith('#'))return row.id===numericSearch(q);
  const user=numericSearch(q);
  if(user && (row.match_user_ids.includes(String(user)) || row.match_user_id_ranges.some(r=>{
    const [from,to]=r.split('-');
    return user>=Number(from) && (!to||user<=Number(to));
  }))) return true;
  return [row.name,row.host,...row.match_user_id_ranges].some(v=>v.toLowerCase().includes(q));
}
export function referenceMemberQuery(ref:AddressReference):MemberQuery {
  return {address:ref.address,...(ref.address===0?{unbound:1}:{}),host:ref.host,source:ref.source,rule:ref.rule||undefined,group:ref.group||undefined};
}
export function addressSummaryQuery(host:string):MemberQuery {
  return {address:0,host,valid:1,hours:24,size:1};
}
export const selectionLimit=50000;
export const feedbackLimit=20000;

export type SelectionResult={ids:number[];missing:string[];assigned:number};

// Exact matches use either a single node scope or the explicit feedback flag, plus optional validity.
// Never silently drop a visible group, source, search or history restriction.
export function canPasteSelection(query:MemberQuery,feedback=false) {
  return Number.isSafeInteger(query.address) && (feedback?query.address===0:query.address>0) && !query.group && !query.user &&
    !query.source && !query.rule && !query.host && !query.filter && !query.q &&
    query.ua===undefined && !query.unbound && !query.all && (query.valid===undefined||query.valid===1);
}

export function checkedSelection(data:SelectionResult,items:string[]):SelectionResult {
  const invalid=()=>new Error('选人结果不完整，请重新核对名单');
  if(!data || !Array.isArray(data.ids) || !Array.isArray(data.missing) ||
    !Number.isSafeInteger(data.assigned) || data.assigned<0 || data.assigned>data.ids.length ||
    data.ids.length+data.missing.length>items.length)throw invalid();
  const ids=normalizedIDs(data.ids);
  const unmatched=new Set(items);
  if(ids.length!==data.ids.length || data.missing.some(token=>!unmatched.delete(token)) ||
    (!ids.length && unmatched.size))throw invalid();
  return {ids,missing:data.missing,assigned:data.assigned};
}

export function temporaryHostProblem(group:Group,host:string) {
  const normalize=(value:string)=>{
    const clean=(value||'').trim().toLowerCase().replace(/\.$/,'').replace(/^\[([a-f0-9:]+)\]$/,'$1');
    if(clean.includes(':')){
      try { return new URL('http://['+clean+']').hostname; } catch { /* Checked by the server. */ }
    }
    return clean;
  };
  const next=normalize(host);
  if(!next)return '请填写新的临时入口';
  if(next===normalize(group.normal_host))return '不能把常用入口设为临时入口';
  if(next===normalize(group.host)||next===normalize(group.temporary_host))return '请选择和当前入口不同的临时地址';
  return '';
}

export function parseSelection(text:string) {
  const parts=text.split(/[,，、;；\s]+/).filter(Boolean);
  const all=Array.from(new Set(parts.map(v=>v.toLowerCase().replace(/^#(?=[1-9]\d*$)/,''))));
  return {items:all,duplicates:parts.length-all.length};
}
export function normalizedIDs(ids:number[]) {
  return Array.from(new Set(ids.filter(n=>Number.isSafeInteger(n)&&n>0))).sort((a,b)=>a-b);
}
export function mergeSources(groups:number[],target:number) {
  const ids=normalizedIDs(groups);
  if(!ids.includes(target) || ids.length<2) throw new Error('请从所选分组中指定一个保留组');
  return ids.filter(id=>id!==target);
}
export function commandResponse(value:Preview,command:Command,confirming:boolean) {
  if(!value || value.action!==command.action || typeof value.committed!=='boolean')
    throw new Error('变更响应不完整，请先核对操作记录');
  if(confirming !== value.committed) throw new Error('提交结果未确认，请核对变更记录');
  const numbers=[value.changed,value.same,value.later,value.skipped,value.conflicts,value.total];
  if(numbers.some(n=>!Number.isSafeInteger(n)||n<0) || value.total!==value.changed+value.same+value.later)
    throw new Error('影响人数不一致，请重新预览');
  const items=value.items||[];
  const blocked=value.blocked||[];
  const warnings=value.warnings||[];
  if(!Array.isArray(items) || !Array.isArray(blocked) || !Array.isArray(warnings) ||
    ![...warnings,...blocked].every(v=>typeof v==='string') ||
    items.some(row=>!row || !Number.isSafeInteger(row.user) || row.user<=0 ||
      !Object.prototype.hasOwnProperty.call(bucketLabels,row.bucket)))
    throw new Error('响应明细有误，请先刷新操作记录');
  if(!blocked.length && (items.length!==value.total+value.skipped+value.conflicts ||
      new Set(items.map(row=>row.user)).size!==items.length))
    throw new Error('预览明细缺失或重复，请先重新核对');
  if(command.action==='deleteEmpty' && !blocked.length){
    const rows=value.deleted_groups;
    const ids=normalizedIDs(command.groups||[]);
    if(!ids.length || !Number.isSafeInteger(command.address) || command.address<0 || value.address!==command.address || items.length || !Array.isArray(rows) ||
        ids.length!==rows.length || ids.length!==command.groups.length ||
        rows.some(row=>!row || row.address!==command.address || typeof row.name!=='string' || typeof row.host!=='string') ||
        normalizedIDs(rows.map(row=>row.id)).join(',')!==ids.join(','))
      throw new Error('空组或成员信息不一致，请刷新分组后核对操作记录');
  }
  if(!confirming && !value.revision && !blocked.length)throw new Error('缺少预览版本，请重新核对');
  if(confirming && (!value.id || blocked.length || value.conflicts))throw new Error('提交结果待确认，请查看操作记录');
  return {...value,items:expandImpactNodes(items,value.node_sets),warnings,blocked};
}
export function canSubmit(p:Preview|undefined,requiresAck:boolean,ack:boolean) {
  return !!(p?.revision && !p.committed && !p.blocked?.length && !p.conflicts &&
    ((!p.warnings?.length&&!requiresAck)||ack));
}
export function verificationOptions(p:Preview|undefined,c:Command) {
  const reasons=p?.blocked||[];
  const health=!!c.accept_unknown||reasons.some(v=>/健康未知|证据不足|人工核实|健康状态未知/.test(v));
  const shared=!!c.shared||reasons.some(v=>/共用|共享/.test(v));
  return {health,shared};
}
export function eligibleForRestore(items:Impact[]) {
  const excluded=new Set(items.filter(i=>i.bucket==='conflict'||i.bucket==='skipped').map(i=>i.user));
  return normalizedIDs(items.filter(i=>!excluded.has(i.user)).map(i=>i.user));
}
export function routeParams(path:string) {
  if(!path.includes('?'))return new URLSearchParams();
  return new URLSearchParams(path.slice(path.indexOf('?')+1));
}
export function canonicalRoute(path:string,enabled:boolean) {
  const [view]=path.split('?');
  const params=routeParams(path);
  const id=numericSearch(params.get('allocation')||params.get('investigation')||'');
  if(!enabled) return view==='/dns-failover' && id ? '/server/address?allocation='+id : path;
  if(view!=='/server/address') return path;
  const host=params.get('host');
  if(host) return '/server/manage?host='+encodeURIComponent(host);
  return groupRoute(numericSearch(params.get('address')||''),id);
}
export function feedbackRoute(id?:number) {
  return '/dns-failover?tab=groups&feedback='+(id||'all');
}
export function groupRoute(address?:number,id?:number) {
  const p=new URLSearchParams({tab:'groups'});
  if(address) p.set('address',String(address));
  if(id) p.set('investigation',String(id));
  return '/dns-failover?'+p;
}
export function normalizeInsider(raw:Partial<Insider>,mode:'host'|'replace'|'append') {
  const host=mode==='host'?String(raw.host||'').trim():'';
  const extra_nodes=(raw.extra_nodes||[]).map(l=>l.trim()).filter(Boolean);
  if(mode==='host' && !host) throw new Error('请填写全局指定地址');
  if(mode!=='host' && !extra_nodes.length) throw new Error('请至少填写一个额外节点');
  const ids=Array.from(new Set((raw.match_user_ids||[]).map(v=>String(v).trim()).filter(Boolean)));
  const ranges=Array.from(new Set((raw.match_user_id_ranges||[]).map(v=>String(v).trim()).filter(Boolean)));
  if(!ids.length && !ranges.length) throw new Error('请指定用户或 ID 范围');
  if(!String(raw.name||'').trim()) throw new Error('请填写规则名称');
  if(ids.length+ranges.length>5000)throw new Error('指定用户和 ID 范围合计不能超过 5000 项');
  const result:Insider={
    ...(typeof raw.exclude_independent==='boolean'?{exclude_independent:raw.exclude_independent}:{}),
    ...(raw.id ? {id:raw.id} : {}),name:(raw.name||'').trim(),host,
    enabled:raw.enabled?1:0,match_user_ids:ids,match_user_id_ranges:ranges,
    extra_nodes,extra_nodes_position:mode==='replace'?'replace':'before',
  };
  return result;
}
export function insiderMode(row:Partial<Insider>) {
  if(row.extra_nodes?.length && row.extra_nodes_position!=='before')return 'replace';
  if(row.host || !row.extra_nodes?.length)return 'host';
  return 'append';
}
export function managedPayload(payload:Record<string,unknown>,previous:unknown,editable:boolean) {
  const copy={...payload};
  // A GET may contain only the first client-entry ID. Never round-trip that partial projection.
  for(const key of ['entry_group_id','entry_group_ids','independent_entry','entry_group_names']) delete copy[key];
  if(!editable || !Object.prototype.hasOwnProperty.call(payload,'address_group_id') || String(previous||'')===String(copy.address_group_id||'')) delete copy.address_group_id;
  else copy.address_group_id=copy.address_group_id ? Number(copy.address_group_id) : null;
  return copy;
}
export function parseAdditionalPorts(ports:unknown[]|undefined,primary:number) {
  if(!Array.isArray(ports))return undefined;
  const result=ports.map(value=>Number(value));
  if(result.some((num,i)=>!/^\d+$/.test(String(ports[i])) || !Number.isInteger(num) || num<1 || num>65535))
    throw new Error('附加端口必须为 1 至 65535 的整数');
  if(result.includes(Number(primary)))throw new Error('附加端口不能包含主端口');
  const unique=Array.from(new Set(result));
  if(unique.length>64)throw new Error('最多可设置 64 个附加端口');
  return unique;
}
export function decisionScope(row:Decision,scopes:Scope[]) {
  if(row.source==='extra')return '额外内容';
  if(row.independent||row.reason==='独立节点默认')return '独立节点';
  return scopeName(row.address,scopes);
}
export function searchManagedNode(row:{type:string;id:number;name?:string;host?:string;port?:number|string;protocol?:string;listen_ip?:string},term:string) {
  const key=term.trim().toLowerCase();
  const id=row.type+'-'+row.id;
  if(/^#[a-z0-9_]+-\d+$/i.test(key))return id.toLowerCase()===key.slice(1);
  return [id,row.name,row.host,row.port,row.protocol,row.listen_ip].some(value=>String(value??'').toLowerCase().includes(key));
}
export function collapsedDecisions(routes:Decision[]) {
  const groups=new Map<string,Decision[]>();
  for(const row of routes){
    const key=JSON.stringify([row.address,row.group,row.rule,row.source,row.host,row.unknown,row.reason,!!row.independent]);
    const batch=groups.get(key)||[];
    batch.push(row); groups.set(key,batch);
  }
  return Array.from(groups.values());
}
