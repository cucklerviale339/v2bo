export interface Difference {
  user:number;
  reason:string;
  count:number;
  old_group?:number;
  new_group?:number;
  rule?:number;
  nodes:string[];
  old_host?:string;
  new_host?:string;
}
export interface Comparison {
  members:number;
  before:number;
  after:number;
  changed:number;
  changed_nodes:number;
  added:number;
  removed:number;
  source_only:number;
  source_only_ids?:number[];
  unknown:number;
  unknown_ids?:number[];
  sources:Record<string,number>;
  differences:Difference[];
}
export const comparisonModes={
  effective:'有效订阅',underlying:'解除全局覆盖后',empty_client:'空客户端标识',other:'其他账号',
};
export type ComparisonKey=keyof typeof comparisonModes;
export const comparisonNotes:Record<ComparisonKey,string>={
  effective:'按切换时的有效订阅和最近已知客户端，比较实际配置得出的节点与地址。',
  underlying:'两边均排除全局规则，用于发现解除覆盖后才出现的历史归属差异。',
  empty_client:'按空 User-Agent 比较有效订阅，单独核对依赖客户端条件的地址。',
  other:'切换时不在有效订阅口径内、仍需核对旧下发结果的账号。与有效订阅分开统计。',
};
export interface MigrationReport extends Record<ComparisonKey,Comparison> {
  applied:boolean;
  snapshot:number;
  epoch:number;
  groups:number;
  assignments:number;
  origins:number;
  legacy_links?:number;
  restrictions:number;
  old_global:number;
  overlap:number;
  retired_rules:number;
  retired_ranges:number;
}
export function matchesDifference(row:Difference,term:string,reason:string) {
  if(reason && row.reason!==reason)return false;
  const q=term.trim().toLowerCase();
  if(!q)return true;
  if(q.startsWith('#'))return [row.old_group,row.new_group].some(g=>!!g&&'#'+g===q);
  if(/^\d+$/.test(q))return Number(q)===row.user;
  return [row.reason,row.old_host,row.new_host,...(row.nodes||[])].some(n=>n?.toLowerCase().includes(q));
}
const reviewHost=(value?:string)=>value && value.length<=255 && /^[a-z0-9.:-]+$/i.test(value) ? value : undefined;
export function migrationData(report:MigrationReport,mode:ComparisonKey,rows:Difference[]) {
  // Only export visible review fields. Do not serialize unrecognized fields, user records,
  // subscription links, or bearer values from API payloads.
  return JSON.stringify({
    epoch:report.epoch,snapshot:report.snapshot,comparison:mode,
    users:new Set(rows.map(r=>r.user)).size,
    differences:rows.map(({user,reason,count,old_group,new_group,rule,nodes,old_host,new_host})=>({
      old_host:reviewHost(old_host),new_host:reviewHost(new_host),
      user,reason,count,old_group,new_group,rule,nodes:(nodes||[]).filter(n=>/^(?:[a-z0-9_]+-\d+|extra\/(?:insider|address)\/\d+\/\d+)$/i.test(n)),
    })),
  },null,2);
}
