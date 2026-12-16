import React,{useState} from 'react';
import {Alert,Button,Drawer,Empty,Input,Pagination,Select,Table,Tooltip,message} from 'antd';
import {DownloadOutlined} from '@ant-design/icons';
import {copyText} from '../../lib/clipboard';
import {useRouteQuery,Wait} from './data';
import {UserRouteDrawer} from './Members';
import {count,feedbackRoute,groupRoute,memberKind,normalizedIDs,promotionLabels,scopeName,sourceLabels,time} from './model';
import type {Board} from './model';
import {comparisonModes,comparisonNotes,matchesDifference,migrationData} from './migrationModel';
import type {ComparisonKey,Difference,GroupTransfer,MigrationReport} from './migrationModel';

const labels:Record<string,string>={...sourceLabels,outside_default:'未绑定节点默认'};
const download=(report:MigrationReport,key:ComparisonKey,rows:Difference[])=>{
  const content=migrationData(report,key,rows);
  const url=URL.createObjectURL(new Blob([content],{type:'application/json;charset=utf-8'}));
  const link=document.createElement('a');
  link.href=url;
  link.download='route-review-'+report.epoch+'-'+key+'.json';
  link.click();
  window.setTimeout(()=>URL.revokeObjectURL(url),5000);
};
const idText=(gid:number)=>gid?'#'+gid:'—';

async function copyUsers(ids:number[]) {
  if(!ids.length)return;
  try {
    await copyText(ids.join('\n'));
    message.success('已复制 '+count(ids.length)+' 个用户 ID');
  } catch {
    message.error('浏览器未允许复制，请手动选取用户 ID');
  }
}

function ReportUsers({title,note,ids,total,open}:{
  title:string;note:string;ids?:number[];total:number;open:(id:number)=>void;
}) {
  const [page,setPage]=useState(1);
  if(!total)return null;
  const valid=normalizedIDs(ids||[]);
  if(valid.length!==total || ids?.length!==total)return <div className="rp-sub">
    {title} · {count(total)} 人。这份报告没有完整编号，无法展开名单。
  </div>;
  const size=40;
  return <details className="rp-fold">
    <summary>{title} · {count(total)} 人</summary>
    <div className="rp-inline">
      <div className="rp-sub rp-flex">{note}</div>
      <Button size="small" onClick={()=>copyUsers(valid)}>复制此名单 ID</Button>
    </div>
    <div className="rp-inline">{valid.slice((page-1)*size,page*size).map(id=>
      <button type="button" className="rp-textlink" key={id} onClick={()=>open(id)}>#{id}</button>)}</div>
    {total>size && <Pagination size="small" current={page} pageSize={size} total={total} showSizeChanger={false} onChange={setPage}/>}
  </details>;
}

function GroupTransfers({board,report}:{board:Board;report:MigrationReport}) {
  const [search,setSearch]=useState('');
  const groups=report.scope_groups||[];
  const role=(r:GroupTransfer)=>memberKind({role:r.role,kind:''});
  const scope=(r:GroupTransfer)=>r.role==='feedback'?'全站反馈':scopeName(r.address,board.scopes)+' · #'+r.address;
  const key=search.trim().toLowerCase();
  const filtered=groups.filter(r=>/^#?\d+$/.test(key)?r.group===Number(key.replace(/^#/,'')):
    [role(r),scope(r),r.origin_rule?'原直发规则 #'+r.origin_rule:'',r.stage_entry?'普通专用入口':'',r.roster_frozen?'名单冻结':''].some(v=>v.toLowerCase().includes(key)));
  return <details className="rp-fold">
    <summary>分组迁移去向 · 反馈 {count(report.feedback_groups)} 组 · 阶段专用入口 {count(report.stage_entries)} 组</summary>
    <div className="rp-stack">
      <div>全站反馈 {count(report.feedback_members)} 人 · 保留隐藏独立节点的旧内鬼规则 {count(report.independent_guards)} 条</div>
      {!!report.condition_members && <div>保留 {count(report.condition_members)} 条按节点条件生效的归属。只有节点选中原来源地址时才使用该组。</div>}
      {!!report.direct_groups && <div>原直发规则转为 {count(report.direct_groups)} 个固定组，保留 {count(report.direct_members)} 条现有归属，含失效账号。新用户按范围接收设置分配。</div>}
      {report.adopt_roles && <div>旧反馈名单已独立管理。原覆盖范围内，{count(report.restored_scopes)} 人恢复原组，{count(report.direct_members||0)} 人由原直发规则转入固定组，{count(Math.max(0,(report.feedback_members||0)-(report.restored_scopes||0)-(report.direct_members||0)))} 人保留节点默认。其他范围原有归属不变。</div>}
      <div className="rp-sub">切换时自动晋级设置　{report.promotion_paused?promotionLabels.paused+' · ':''}
        {report.promotion_observation_only?promotionLabels.observation:promotionLabels.all}。自动处理另受全站和范围开关限制。</div>
      {groups.length>0 && <>
        <div className="rp-inline">
          <Input.Search allowClear className="rp-search" placeholder="组号、范围、阶段或名单冻结" value={search} onChange={e=>setSearch(e.target.value)}/>
          <span className="rp-sub">共 {count(filtered.length)} 组 · 人数按组统计，同一用户可跨范围重叠。</span>
        </div>
        <Table<GroupTransfer> key={key} rowKey="group" dataSource={filtered} size="small" scroll={{x:620}}
          pagination={{pageSize:10,showSizeChanger:false,hideOnSinglePage:true}}
          columns={[
            {title:'组号',width:123,render:(_,r)=><a href={'#'+(r.role==='feedback'?feedbackRoute(r.group):groupRoute(r.address,r.group))}>#{r.group}</a>},
            {title:'迁入范围',render:(_,r)=>r.origin_rule?<>{scope(r)}<div className="rp-sub">原直发规则 #{r.origin_rule}</div></>:scope(r)},
            {title:'系统阶段',render:(_,r)=><>{role(r)}{r.roster_frozen && <div className="rp-sub">名单冻结</div>}</>},
            {title:'原普通专用入口',width:136,render:(_,r)=>r.stage_entry?'已用作组入口':'—'},
            {title:'在册',width:100,align:'right',render:(_,r)=>count(r.users)+' 人'},
          ]}/>
      </>}
    </div>
  </details>;
}

function ComparisonPanel({board,report}:{board:Board;report:MigrationReport}) {
  const [mode,setMode]=useState<ComparisonKey>('effective');
  const [reason,setReason]=useState('');
  const [query,setQuery]=useState('');
  const [user,setUser]=useState(0);
  const result=report[mode];
  if(!result)return <Empty description="目前没有切换核对记录"/>;
  const rows=result.differences||[];
  const reasons=[...new Set(rows.map(r=>r.reason))];
  const selected=rows.filter(r=>matchesDifference(r,query,reason));
  const users=normalizedIDs(selected.map(r=>r.user));
  const canCopy=users.length>0 && selected.every(r=>Number.isSafeInteger(r.user)&&r.user>0);
  return <div className="rp-stack">
    <div className="rp-inline">
      <strong>{report.adopt_roles?'接续升级核对':'全站核对'} · 切换版本 {report.epoch}</strong>
      {!!report.snapshot && <span className="rp-sub">数据截至　{time(report.snapshot)}</span>}
      <span className="rp-sub">这里保留切换时结果。点用户 ID 可查当前去向。</span>
    </div>
    <div className="rp-inline rp-filter-options" role="group" aria-label="切换核对口径">
      {(Object.keys(comparisonModes) as ComparisonKey[]).filter(key=>report[key]).map(key=><button type="button" key={key} aria-pressed={mode===key}
        onClick={()=>{setMode(key);setQuery('');setReason('');}}>
        {comparisonModes[key]} <span>{count(report[key]?.changed)} 人变化</span>
      </button>)}
    </div>
    <div className="rp-sub">{report.adopt_roles && mode==='feedback_release'?'接续前，反馈名单占用了原范围的分组。此处比较接续前的反馈入口与现在退出反馈后的去向，差异不代表当前订阅改道。当前结果请看「有效订阅」。':comparisonNotes[mode]} 不同口径可能涉及同一用户，不能相加。</div>
    <div className="rp-review-caption">
      <div>核对 {count(result.members)} 人，<strong>{count(result.changed)} 人有变化</strong>，{count(result.source_only)} 人只改来源，{count(result.unknown)} 人有待核实的客户端条件。</div>
      <div className="rp-sub">逐人逐节点计 · 切换前 {count(result.before)} 条，切换后 {count(result.after)} 条，变动 {count(result.changed_nodes)} 条，其中新增 {count(result.added)} 条、移除 {count(result.removed)} 条。</div>
    </div>
    {!!(result.added || result.removed) && <Alert type="warning" showIcon message="可见节点有增减，请核对用户权限和节点条件。"/>}
    <ReportUsers key={'unknown-'+mode} title="待核对客户端" ids={result.unknown_ids} total={result.unknown} open={setUser}
      note="缺少判断条件，可能与另外两份名单重叠。点编号查看当前去向。"/>
    <ReportUsers key={'source-'+mode} title="只改来源" ids={result.source_only_ids} total={result.source_only} open={setUser}
      note="按现有条件，地址和端口未变。仍缺客户端信息的用户需要核实。"/>
    {report.feedback_groups!=null && <GroupTransfers board={board} report={report}/>}
    <details className="rp-fold">
      <summary>切换后的来源与历史记录</summary>
      <div className="rp-stack">
        <div className="rp-inline">{Object.entries(result.sources||{}).map(([key,n])=>
          <span key={key}>{labels[key]||key} {count(n)} 人</span>)}</div>
        <div className="rp-sub">各来源分别去重，同一个人可以使用多个来源。未改变结果的历史记录保留供追溯。</div>
        {report.adopt_roles?<div>现有 {count(report.groups)} 个组，范围内归属 {count(report.assignments)} 条。接续升级保留其他范围的配置和历史记录。</div>:<>
        <div>转入 {count(report.groups)} 组，当前归属 {count(report.assignments)} 条，原始关系 {count(report.origins)} 条，
          其中旧全站关系 {count(report.old_global)} 条，与范围内归属重叠 {count(report.overlap)} 条。</div>
        {!!report.legacy_links && <div>旧站成员与原规则共同确认 {count(report.legacy_links)} 条归属。切换后只读当前分组。</div>}
        <div>保留独立节点限制 {count(report.restrictions)} 条。退役旧规则 {count(report.retired_rules)} 条，其中包含 ID 范围的 {count(report.retired_ranges)} 条。</div></>}
      </div>
    </details>
    <div className="rp-toolbar">
      <Input.Search allowClear value={query} onChange={e=>setQuery(e.target.value)} className="rp-flex"
        placeholder="用户 ID、#组号、地址、节点或原因"/>
      <Select aria-label="按变化原因筛选" className="rp-scope-select" value={reason} onChange={setReason}
        options={[{value:'',label:'全部原因'},...reasons.map(value=>({value,label:value}))]}/>
      <Tooltip title="将当前筛选的用户编号及差异保存为本地 JSON 文件，不含邮箱或订阅链接。">
        <Button icon={<DownloadOutlined/>} disabled={!selected.length} onClick={()=>download(report,mode,selected)}>导出筛选结果</Button>
      </Tooltip>
    </div>
    <div className="rp-inline">
      <div className="rp-sub rp-flex">当前筛选　{count(users.length)} 人 · {count(selected.length)} 条差异记录</div>
      <Tooltip title="复制当前筛选全部页的去重用户 ID。可在目标范围的成员查询中粘贴核对，不会直接转组。">
        <Button size="small" disabled={!canCopy} onClick={()=>copyUsers(users)}>复制筛选的用户 ID</Button>
      </Tooltip>
    </div>
    <Table<Difference> key={mode+'/'+query+'/'+reason} size="small" rowKey={r=>JSON.stringify([r.user,r.reason,r.old_group,r.new_group,r.rule,r.nodes?.[0]])}
      scroll={{x:650}} dataSource={selected} pagination={{defaultPageSize:15,showSizeChanger:true,pageSizeOptions:[15,50,100],hideOnSinglePage:selected.length<=15}}
      locale={{emptyText:rows.length?'没有符合当前筛选的差异':'此口径下没有地址或可见节点变化'}}
      columns={[
        {title:'用户 ID',width:115,render:(_,r)=><button type="button" className="rp-textlink" onClick={()=>setUser(r.user)}>#{r.user}</button>},
        {title:'变动原因',render:(_,r)=><div className="rp-wrap">{r.reason}{!!r.rule && <div className="rp-sub">规则 #{r.rule}</div>}</div>},
        {title:'切换前 → 切换后',width:246,render:(_,r)=><div className="rp-wrap">
          {(r.old_host||r.new_host)?<div>{r.old_host||'—'} → {r.new_host||'—'}</div>:<div>—</div>}
          {!!(r.old_group||r.new_group) && <div className="rp-sub">分组　{idText(r.old_group||0)} → {idText(r.new_group||0)}</div>}
        </div>},
        {title:'涉及节点',width:122,render:(_,r)=><details className="rp-inline-detail">
          <summary>{count(r.count)} 条</summary>{(r.nodes||[]).join('、')}</details>},
      ]}/>
    {user>0 && <UserRouteDrawer id={user} nodes={board.nodes} scopes={board.scopes} close={()=>setUser(0)}/>}
  </div>;
}

export default function Migration({board,close}:{board:Board;close:()=>void}) {
  const result=useRouteQuery('migration',{});
  return <Drawer open width={885} className="rp-drawer" title="切换核对" onClose={close} zIndex={1140}>
    {!result.data?<Wait {...result}/>:<ComparisonPanel report={result.data} board={board}/>}
  </Drawer>;
}
