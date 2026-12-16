import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Alert, Button, Checkbox, Drawer, Empty, Input, Modal, Select, Space, Table, Tag, Tooltip, message } from 'antd';
import { RightOutlined } from '@ant-design/icons';
import {
  canReceive, collapsedDecisions, count, decisionScope, describeSource, filterLabels, groupName, groupRoute, normalizedIDs,
  canPasteSelection, feedbackLimit, feedbackRoute, parseSelection, stageTargets, scopeName, selectionLimit, time, type SelectionResult,
} from './model';
import type { Board, Command, Decision, ManagedNode, Member, MemberFilter, MemberQuery, Receipt, Scope } from './model';
import { errorMessage, readRoute, readSelection, useRouteQuery, Wait } from './data';

const periodOptions=[{value:1,label:'近 1 小时'},{value:24,label:'近 24 小时'},{value:72,label:'近 3 天'},{value:168,label:'近 7 天'}];
export const receiptHint='实际响应仅表示服务端成功写出。无记录或数据不全不能证明无人使用。';
export const statusText=(value:MemberFilter)=>filterLabels[value]||'未能判定';

function DecisionList({routes,scopes}:{routes:Decision[];scopes:Scope[]}) {
  if(!routes?.length)return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="没有可下发的节点"/>;
  return <div className="rp-delivery-list">
    {collapsedDecisions(routes).map((rows,index)=>{
      const first=rows[0];
      const global=['extra','insider'].includes(first.source);
      const source=first.unknown?'未能判定':describeSource(first);
      const link=first.source==='group'&&first.group ? '#'+groupRoute(first.address,first.group)
        :first.source==='feedback' && first.group ? '#'+feedbackRoute(first.group)
        :global?'#/server/insider?rule='+first.rule :'#/server/manage';
      return <details key={index}>
        <summary>
          <span><RightOutlined className="rp-disclose"/>{decisionScope(first,scopes)} · {count(rows.length)} 个节点</span>
          <span>{source}</span>
          <strong className="rp-host">{first.unknown?'—':first.host||'—'}</strong>
        </summary>
        <div className="rp-route-detail">
          {first.reason && <p>{first.reason}</p>}
          {rows.map((row,index)=><div key={row.node+'/'+index}>
            {row.source==='default' ? <a href={'#/server/manage?node='+encodeURIComponent(row.node)}>{row.name || row.node}
              <span className="rp-sub"> {row.name && row.node}</span></a>:
              <span>{row.name || row.node}<span className="rp-sub"> {row.name && row.node}</span></span>}
            <code>{row.host||'—'}{row.port>0?':'+row.port:''}</code>
          </div>)}
          {!first.unknown && first.source!=='default' && <a href={link}>查看{source} <RightOutlined/></a>}
        </div>
      </details>;
    })}
  </div>;
}

export function UserRouteDrawer({id,close,scopes,nodes}:{id:number;close:()=>void;scopes?:Scope[];nodes?:ManagedNode[]}) {
  const [client,setClient]=useState('');
  const [ua,setUA]=useState<string>();
  const [hours,setHours]=useState(24);
  const board=useRouteQuery('board',{},!scopes);
  const result=useRouteQuery('members',{user:id,ua,hours});
  const data=result.data;
  const current=data?.items.find(m=>m.id===id);
  const choices=scopes||board.data?.scopes||[];
  const nodeNames = new Map((nodes||board.data?.nodes||[]).map(n=>[n.key,n.name]));
  const independent=new Set((nodes||board.data?.nodes||[]).filter(n=>n.independent).map(n=>n.key));
  const fillNames = (rows:Decision[]) => (rows||[]).map(r=>({...r,independent:independent.has(r.node),name:r.name||nodeNames.get(r.node)||''}));
  const global = current?.routes?.some(r=>r.source==='insider'||r.source==='extra');
  const feedbackGroup=current?.feedback_group || current?.routes?.find(r=>r.source==='feedback')?.group;
  return <Drawer open title={'下发去向 · 用户 #'+id} onClose={close} width={760} className="rp-drawer" zIndex={1280}>
    <div className="rp-stack">
      <div className="rp-inline">
        <Input.Search allowClear maxLength={1024} enterButton="查看" placeholder="自定义 User-Agent，留空采用最近记录"
          className="rp-flex" value={client} onChange={e=>setClient(e.target.value)}
          onSearch={next=>setUA(next.trim()||undefined)}/>
        {ua!=='' && <Button onClick={()=>{setClient('');setUA('');}}>空客户端标识</Button>}
        {ua!==undefined && <Button onClick={()=>{setClient('');setUA(undefined);}}>用最近记录</Button>}
      </div>
      {board.error && <Alert type="warning" showIcon message="范围名称未加载，暂时显示编号" action={<Button size="small" onClick={board.refresh}>重试</Button>}/>}
      {!data ? <Wait {...result}/> : !current ? <Empty description="找不到此用户"/> :
        <>
          <div className="rp-inline">
            <strong>{current.email || '#'+current.id}</strong>
            <Tag color={current.valid?'success':'default'}>{current.valid?'订阅有效':'订阅无效'}</Tag>
            <span className="rp-sub">{time(data.at)} · {ua===undefined?'最近已知客户端':ua===''?'空客户端标识':'自定义客户端'}</span>
          </div>
          {ua && <div className="rp-sub rp-wrap">本次预计采用　{ua}</div>}
          {(!current.valid && current.downloadable) ?
            <Alert type="info" showIcon message={current.reason||'订阅无效'}
              description="该账号仍可获取节点配置，不计入有效订阅人数。能下载配置不代表可以正常使用节点。"/> :
            current.reason && <Alert message={current.reason} type="info" showIcon/>}
          {!!current.restricted_by?.length && <Alert type="warning" showIcon message="独立节点仍受限制"
            description={'来源 '+current.restricted_by.map(n=>'#'+n).join('、')+'。普通节点转组不会解除这项限制，自动接收与晋级也会跳过。'}/>}
          {!!feedbackGroup && <div className="rp-inline">
            <a href={'#'+feedbackRoute(feedbackGroup)}>全站反馈组 #{feedbackGroup}</a>
            <span className="rp-sub">仅覆盖普通节点，各范围原有分组保留。</span>
          </div>}
          <h4>预计下发</h4>
          <DecisionList routes={fillNames(current.routes)} scopes={choices}/>
          {global && Array.isArray(current.under_routes) && <details className="rp-fold">
            <summary>忽略全部内鬼规则时的去向</summary>
            <p className="rp-sub">停用某一条规则后仍可能命中其他规则。具体去向请以该规则的停用预览为准。</p>
            <DecisionList routes={fillNames(current.under_routes)} scopes={choices}/>
          </details>}
          {!!feedbackGroup && Array.isArray(current.base_routes) && <details className="rp-fold">
            <summary>{global?'忽略内鬼规则和反馈时的去向':'退出反馈后的下层去向'}</summary>
            <p className="rp-sub">按当前范围分组和节点默认地址计算。退出反馈不会解除内鬼规则，实际变更以退出预览为准。</p>
            <DecisionList routes={fillNames(current.base_routes)} scopes={choices}/>
          </details>}
          <div className="rp-inline">
            <strong>实际响应</strong>
            <Select aria-label="响应时段" value={hours} options={periodOptions} onChange={setHours}/>
            <span>{current.actual>0 ? count(current.actual)+' 条':'无记录'}</span>
            <span className="rp-sub">含所有客户端的节点响应记录</span>
          </div>
          {!!current.receipts?.length && <Table<Receipt> size="small" scroll={{x:545}}
            rowKey={r=>JSON.stringify([r.node,r.address,r.host,r.port,r.rule,r.source,r.group])}
            dataSource={current.receipts} pagination={{pageSize:8,showSizeChanger:false,hideOnSinglePage:true}}
            columns={[
              {title:'最近响应',render:(_,r)=>time(r.last_at)},
              {title:'节点与来源',render:(_,r)=><div>{nodeNames.get(r.node)||r.node}<div className="rp-sub">{describeSource(r)}</div></div>},
              {title:'地址',render:(_,r)=><span className="rp-host">{r.host||'—'}{r.port>0?':'+r.port:''}</span>},
              {title:'次数',width:70,align:'right',render:(_,r)=>count(r.count)},
            ]}/>}
          <div className="rp-sub">{data.since ? '自 '+time(data.since)+' 起 · ':''}{!data.complete?'当前时段记录不完整。':''}{receiptHint}</div>
        </>}
    </div>
  </Drawer>;
}

export interface MemberView {
  title:string;
  query:MemberQuery;
  target?:number;
  feedback?:{group:number;action:'feedbackAdd'|'feedbackRemove'};
}
export interface EditCommand extends Command {
  description?:string;
  // When the selection includes other groups, require an explicit transfer decision.
  checkTransfer?: boolean;
}
interface MemberProps {
  board:Board;
  view:MemberView;
  close:()=>void;
  edit?:(intent:EditCommand)=>void;
}

function MemberHosts({member,preferred}:{member:Member;preferred?:string}) {
  const hosts=[...new Set((member.routes||[]).filter(r=>!r.unknown).map(r=>r.host).filter(Boolean))].sort((a,b)=>Number(b===preferred)-Number(a===preferred));
  if(!hosts.length)return <span className="rp-sub">{member.reason||'—'}</span>;
  return <div className="rp-host">{hosts[0]} {hosts.length>1 && <Tooltip title={hosts.join('、')}>+{hosts.length-1}</Tooltip>}</div>;
}

function SelectionPaste({onAccept,address,valid,feedback,close}:{
  onAccept:(users:number[])=>void;address:number;valid:boolean;feedback?:boolean;close:()=>void;
}) {
  const [input,setInput]=useState('');
  const [records,setRecords]=useState<SelectionResult>();
  const [error,setError]=useState('');
  const [busy,setBusy]=useState(false);
  const pending=useRef(false);
  const tokens=useMemo(()=>parseSelection(input),[input]);
  const limit=feedback?feedbackLimit:selectionLimit;
  const overLimit=tokens.items.length>limit;
  useEffect(()=>()=>{pending.current=false;},[]);
  const lookup=async()=>{
    if(!tokens.items.length || overLimit || pending.current)return;
    pending.current=true;
    setBusy(true);setError('');
    try {
      const next=feedback?await readSelection(address,valid,tokens.items,true):await readSelection(address,valid,tokens.items);
      if(pending.current)setRecords(next);
    } catch(e) {
      if(pending.current)setError(errorMessage(e));
    } finally {
      if(pending.current)setBusy(false);
      pending.current=false;
    }
  };
  return <Modal open title="按 ID 或邮箱选人" zIndex={1220} onCancel={close}
    okText={records?'选中 '+count(records.ids.length)+' 人':'核对名单'}
    onOk={()=>records ? onAccept(records.ids) : lookup()} confirmLoading={busy}
    okButtonProps={{disabled:overLimit || !tokens.items.length || !!records&&!records.ids.length}}>
    <div className="rp-stack">
      <Input.TextArea autoFocus rows={6} placeholder="换行、逗号或空格分隔" disabled={busy}
        value={input} onChange={e=>{setInput(e.target.value);setRecords(undefined);setError('');}}/>
      <div className="rp-sub">{valid?'仅匹配有效订阅':feedback?'匹配全站用户':'匹配本范围全部用户'} · 去重后 {count(tokens.items.length)} 项，重复 {count(tokens.duplicates)} 项 · 最多 {count(limit)} 项</div>
      {overLimit && <Alert type="warning" message="名单过长，请分批核对" showIcon/>}
      {!!error && <Alert type="error" message={error} showIcon/>}
      {records && <>
        <div>找到 {count(records.ids.length)} 人，其中 {count(records.assigned)} 人已有{feedback?'反馈组':'分组'}。本次将替换当前选择，尚未修改分配。</div>
        {!!records.missing.length && <Alert type="warning" message={'未找到或不符合当前筛选 '+count(records.missing.length)+' 项'}
          description={<div className="rp-wrap">{records.missing.slice(0,30).join('、')}{records.missing.length>30?'…':''}</div>}/>}
      </>}
    </div>
  </Modal>;
}

export default function MembersDrawer({board,view,close,edit}:MemberProps) {
  const {query:base,target,feedback}=view;
  const adding=feedback?.action==='feedbackAdd';
  const [query,setQuery]=useState<MemberQuery>({...base,page:1,size:50,hours:base.hours||24});
  const [term,setTerm]=useState(base.q||'');
  const [selected,setSelected]=useState<number[]>([]);
  const [freezing,setFreezing]=useState(false);
  const [paste,setPaste]=useState(false);
  const [user,setUser]=useState(0);
  const waitForSearch=adding && !query.q;
  const result=useRouteQuery('members',query,!waitForSearch);
  const data=result.data;
  const feedbackRoster=!!feedback || base.source==='feedback';
  const feedbackGroup=board.feedback?.find(g=>g.address===0 && g.role==='feedback' && g.id===feedback?.group);
  const group=(feedbackRoster?board.feedback||[]:board.groups).find(g=>g.id===query.group);
  const targetGroup=board.groups.find(g=>g.id===target);
  const address=base.address ?? board.address;
  const currentGroup=feedbackGroup?groupName(feedbackGroup):groupName({id:address,name:scopeName(address,board.scopes)});
  const defaultList=base.filter==='default'&&!base.group;
  const defaultHosts=[...new Set(board.references.filter(r=>r.source==='default' && r.address===address && r.users>0).map(r=>r.host))];
  const canEdit=!!edit && query.filter!=='actual' && (feedback?
    address===0 && !!feedbackGroup?.active && (adding?!base.group:base.group===feedback.group):
    !!address && (!base.group||!!group?.active) && !group?.review_at && !group?.temporary_host);
  const stages=!feedback && !target && group?stageTargets(board.groups,group):[];
  const hasTarget=board.groups.some(g=>g.address===address && g.id!==group?.id && canReceive(g));
  const dirtySearch=term.trim()!==(query.q||'');
  const controller=useRef<AbortController>();
  const canPaste=canEdit && !base.filter && !dirtySearch && canPasteSelection(query,adding);
  const selectionReady=!!selected.length && (!feedback||selected.length<=feedbackLimit) && !freezing && !paste && !dirtySearch;
  const editSelected=(intent:EditCommand)=>{
    if(selectionReady && !controller.current)edit({...intent,users:selected});
  };
  const cancelFreeze=()=>{
    controller.current?.abort();
    controller.current=undefined;
    setFreezing(false);
  };
  useEffect(()=>()=>{
    controller.current?.abort();
    controller.current=undefined;
  },[]);
  const change=(values:MemberQuery)=>{
    cancelFreeze();
    setPaste(false);
    setQuery(old=>({...old,page:1,...values}));
    setSelected([]);
  };
  const freeze=async()=>{
    if(freezing || controller.current || !data || dirtySearch || paste)return;
    const cancel=new AbortController();
    controller.current=cancel;
    setFreezing(true);
    try {
      const all=await readRoute('members',{...query,all:1,page:1},cancel.signal);
      if(cancel.signal.aborted)return;
      const users=normalizedIDs(all.ids);
      if(users.length!==all.total || all.ids.length!==all.total || users.length!==data.total) {
        setSelected([]);
        message.warning('名单已有变化，请刷新核对后再全选');
        result.refresh();
        return;
      }
      setSelected(users);
    }catch(e){if(!cancel.signal.aborted)message.error(errorMessage(e));}
    finally {
      if(controller.current===cancel){
        controller.current=undefined;
        setFreezing(false);
      }
    }
  };
  const matching=!!base.host || !!base.source || !!base.rule;
  const coveredFilters:MemberFilter[]=(group || board.breakdown)?.feedback_covered==null?['covered']:
    feedbackRoster?['insider']:['insider','feedback'];
  const includeDefault=!feedbackRoster && (!group || !!group.defaults || query.filter==='default');
  const filters:MemberFilter[]=adding?['']:(group && !group.active)?['actual']:defaultList ? ['default'] : matching ? ['','actual'] :
    ['','default','expected','inactive','hidden',...coveredFilters,'unknown','actual'];
  const checkTransfer=!group && (query.filter!=='default' || board.groups.some(g=>g.address===address && g.defaults>0));
  const columns=[
    {title:'成员',render:(_:unknown,row:Member)=><button type="button" className="rp-textlink rp-wrap" onClick={()=>setUser(row.id)}>
      <strong>{row.email||'用户'}</strong><span className="rp-sub"> #{row.id}</span>{!row.valid && <div className="rp-sub">订阅无效</div>}
    </button>},
    {title:feedbackRoster?'当前反馈组':'当前分组',width:145,render:(_:unknown,row:Member)=>{
      const feedbackID=row.feedback_group || (feedbackRoster?row.group:0);
      return <span>{feedbackRoster?feedbackID?'#'+feedbackID:'未加入':!base.address?'按节点查看':
        row.group?groupName(board.groups.find(g=>g.id===row.group)||{id:row.group,name:'分组'}):'未分配'}
        {!feedbackRoster && !!feedbackID && <div className="rp-sub">反馈组 #{feedbackID}</div>}</span>;
    }},
    {title:'预计去向',render:(_:unknown,row:Member)=><><MemberHosts member={row} preferred={query.host || (!adding?feedbackGroup?.host:undefined)}/><div className="rp-sub">{row.conditional && '按节点条件生效 · '}{(row.status==='covered'||row.conditional)?row.reason||statusText(row.status):statusText(row.status)}</div></>},
    {title:'实际响应',width:110,render:(_:unknown,row:Member)=>row.actual>0?count(row.actual)+' 条':<span className="rp-sub">无记录</span>},
    {title:'',width:78,render:(_:unknown,row:Member)=><Button size="small" type="link" onClick={()=>setUser(row.id)}>去向</Button>},
  ];
  return <Drawer open title={view.title} width={920} className="rp-drawer" onClose={close} zIndex={1140}
    footer={canEdit && <div className="rp-review-actions">
      <div>已选 <strong>{count(selected.length)}</strong> 人
        {selected.length>0 && <Button type="link" size="small" disabled={freezing || paste} onClick={()=>{if(!controller.current)setSelected([]);}}>清空</Button>}
      </div>
      <Space wrap>
        {feedback?<Button type="primary" disabled={!selectionReady} onClick={()=>editSelected({...feedback,address:0})}>
          {adding?'加入反馈组':'退出反馈组'} #{feedback.group}
        </Button>:<>
        {!!stages.length && <Button disabled={!selectionReady} onClick={()=>editSelected({action:'stageMove',address,group:group.id})}>调整阶段</Button>}
        {!target && group && <Button disabled={!selectionReady} onClick={()=>editSelected({action:'release',address,group:group.id})}>解除分配</Button>}
        {!target && !group && <Button disabled={!selectionReady} onClick={()=>editSelected({action:'create',address,checkTransfer})}>新建并加入</Button>}
        {!target && group && group.kind!=='confirmed' && <Button disabled={!selectionReady} onClick={()=>editSelected({action:'split',address,group:group.id})}>拆分到新组</Button>}
        <Button type="primary" disabled={!selectionReady || !hasTarget}
          title={hasTarget?undefined:'当前范围没有可接收成员的普通分组'} onClick={()=>editSelected({action:'move',address,group:group?.id,target,checkTransfer})}>
          {target?'加入 #'+target:group?'转移成员':'加入已有组'}
        </Button>
        </>}
      </Space>
    </div>}>
    <div className="rp-stack">
      <div className="rp-inline">
        <Input.Search className="rp-search rp-flex" allowClear value={term} onChange={e=>{
          cancelFreeze();setPaste(false);setSelected([]);setTerm(e.target.value);
        }}
          placeholder="用户 ID 或邮箱" onSearch={q=>change({q:q.trim()})}/>
        {adding?<Checkbox checked={query.valid===1} onChange={e=>change({valid:e.target.checked?1:undefined})}>仅有效订阅</Checkbox>:defaultList ? <Select aria-label="按节点默认地址筛选" showSearch allowClear placeholder="所有默认地址"
          optionFilterProp="label" className="rp-scope-select" value={query.host}
          onChange={host=>change({host})} options={defaultHosts.map(value=>({value,label:value}))}/> :
        <Select<MemberFilter> aria-label="成员状态" value={query.filter||''} onChange={filter=>change({filter,valid:base.valid})} className="rp-select"
          options={filters.filter(v=>(!base.valid||v!=='inactive')&&(includeDefault||v!=='default')).map(v=>({label:matching&&!v?'预计下发':filterLabels[v],value:v}))}/>}
        <Select aria-label="实际响应时段" value={query.hours} onChange={hours=>change({hours})} options={periodOptions}/>
        {query.filter==='actual' && !base.valid && <Checkbox checked={query.valid===1} onChange={e=>change({valid:e.target.checked?1:undefined})}>仅有效订阅</Checkbox>}
      </div>
      {canEdit && <div className="rp-inline">
        <span className="rp-sub">{currentGroup}{targetGroup?' · 目标 '+groupName(targetGroup):''}</span>
        {!adding && <Button size="small" loading={freezing} disabled={freezing || paste || !data?.total || dirtySearch} onClick={freeze}>跨页选中 {count(data?.total)} 人</Button>}
        {canPaste && <Button size="small" disabled={freezing} onClick={()=>{if(!controller.current)setPaste(true);}}>粘贴名单</Button>}
      </div>}
      {feedback && <div className="rp-sub">{adding?'输入用户 ID 或邮箱搜索，也可粘贴名单逐项核对。加入后保留各范围分组。':'点用户查看下层去向。退出反馈时保留各范围分组和内鬼规则。'}</div>}
      {feedback && selected.length>feedbackLimit && <Alert type="warning" showIcon message={'单次操作最多选择 '+count(feedbackLimit)+' 名反馈成员，请分批处理。'}/>}
      {dirtySearch && <div className="rp-sub">按回车或点击搜索后更新名单。</div>}
      {edit && query.filter==='actual' && <div className="rp-sub">历史响应名单仅供核对。请切换到当前成员再调整分配。</div>}
      {canEdit && query.filter==='default' && <div className="rp-sub">走节点默认的用户可能已有条件分组。转组保留节点条件，解除分配会清除条件。新分配仅影响本范围内有权使用的节点。</div>}
      {!!selected.length && <details className="rp-inline-detail">
        <summary>已固定 {count(selected.length)} 个用户 ID · 调整筛选将清空选择</summary>
        <div className="rp-wrap rp-ids">{selected.join('、')}</div>
      </details>}
      {waitForSearch ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="搜索用户或粘贴名单以选择反馈成员"/> : !data ? <Wait {...result}/> :
        <>
          <div className="rp-sub">共 {count(data.total)} 人 · {time(data.at)} · {query.filter==='actual'?'按实际响应筛选，去向列显示当前预计结果':'按最近已知客户端估算'}</div>
          <Table<Member> rowKey="id" dataSource={data.items} columns={columns} size="middle"
            scroll={{x:675}} locale={{emptyText:'没有符合当前条件的成员'}}
            rowSelection={canEdit && !dirtySearch?{selectedRowKeys:selected,preserveSelectedRowKeys:true,
              getCheckboxProps:()=>({disabled:freezing || paste}),
              onChange:keys=>{if(!controller.current && !paste)setSelected(normalizedIDs(keys.map(Number)));}}:undefined}
            pagination={{pageSize:query.size,total:data.total,current:query.page,showSizeChanger:true,
              pageSizeOptions:[20,50,100],onChange:(page,size)=>setQuery(q=>({...q,page,size}))}}/>
          <div className="rp-sub">{!data.complete?'时段内记录不完整。':''}{data.since?'最早可查 '+time(data.since)+'。':''}{receiptHint}</div>
        </>}
    </div>
    {user>0 && <UserRouteDrawer id={user} close={()=>setUser(0)} scopes={board.scopes} nodes={board.nodes}/>}
    {canPaste && paste && <SelectionPaste address={address} feedback={adding} valid={query.valid===1} close={()=>setPaste(false)}
      onAccept={ids=>{if(!controller.current)setSelected(ids);setPaste(false);}}/>}
  </Drawer>;
}
