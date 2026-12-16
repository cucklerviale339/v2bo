import React,{useState} from 'react';
import {Button,Drawer,Empty,Input,Select,Space,Table,Tag} from 'antd';
import {ArrowRightOutlined} from '@ant-design/icons';
import {actionName,count,eventMatches,scopeName,numericSearch,relevantEvent,time} from './model';
import type {Board,Change} from './model';
import {useRouteQuery,Wait} from './data';
import type {EditCommand} from './Members';
import {Impacts} from './Review';

const isFeedback=(change:Change)=>change.address===0 && (change.action.startsWith('feedback') || ['rename','host','deleteEmpty'].includes(change.action));
export function ChangeList({rows,open,label='暂无变更记录'}:{rows:Change[];open:(id:number)=>void;label?:string}) {
  return <Table<Change> size="small" rowKey="id" dataSource={rows} locale={{emptyText:label}} scroll={{x:570}}
    pagination={{pageSize:10,hideOnSinglePage:true,showSizeChanger:false}}
    columns={[
      {title:'时间',width:125,render:(_,r)=><div>{time(r.at)}<div className="rp-sub">{r.actor?'管理员 #'+r.actor:'系统'}</div></div>},
      {title:'操作',render:(_,r)=><div className="rp-wrap">
        <button type="button" className="rp-textlink" onClick={()=>open(r.id)}>{actionName(r.action)} · #{r.id}</button>
        {!!r.group && <div className="rp-sub">{r.action.startsWith('insider')?'规则':isFeedback(r)?'反馈组':'分组'} #{r.group}{!!r.event && ' · 来源事件 #'+r.event}</div>}
        {r.note && <div className="rp-sub">{r.note}</div>}
      </div>},
      {title:'本次变化',width:130,render:(_,r)=>r.action==='deleteEmpty' ?
        <div>{count(r.source_groups?.length||1)} 个空组<div className="rp-sub">在册 0 人</div></div> : <div>{count(r.changed)} 人
        <div className="rp-sub">涉及 {count(r.users)} 人</div></div>},
      {title:'',width:128,align:'right',render:(_,r)=><Button type="link" onClick={()=>open(r.id)}>{r.closed_at?'已结束':r.marked_at?'服务器故障':r.recoverable?'查看与恢复':'详情'}</Button>},
    ]}/>;
}

export function ChangeDrawer({id,board,locate,edit,close}:{
  id:number;board:Board;locate:(address:number,group:number,keepEvent:boolean)=>void;edit:(i:EditCommand)=>void;close:()=>void;
}) {
  const detail=useRouteQuery('change',{id});
  const change=detail.data?.change;
  const deleted=detail.data?.deleted_groups||[];
  const items=detail.data?.items||[];
  const temporary=change?.action==='temporary' && !change.actor;
  const crossScope=!!change?.address && change.address!==board.address;
  const feedback=!!change && isFeedback(change);
  const known=feedback || board.scopes.some(row=>row.id===change?.address);
  const canAct=change && !crossScope && !change.closed_at && (change.recoverable || temporary);
  const canRestore=canAct && change.recoverable && (change.action!=='split'||!!change.marked_at);
  const act=(action:'mark'|'restore'|'dismiss')=>edit({action,address:change.address,event:id});
  const scopeLabel=feedback?'全站反馈'+(change.group && !deleted.length?' · 反馈组 #'+change.group:''):change?.address?scopeName(change.address,board.scopes)+(change.group && !deleted.length?' · 分组 #'+change.group:''):'';
  const available=(id:number)=>known && (crossScope || !id || (feedback?board.feedback||[]:board.groups).some(g=>g.id===id));
  return <Drawer open title={'变更 #'+id} width={800} zIndex={1250} className="rp-drawer" onClose={close}
    footer={canAct && <Space wrap>
      {!change.marked_at && <Button onClick={()=>act('mark')}>标记服务器故障</Button>}
      <Button onClick={()=>act('dismiss')}>保留现状并结束</Button>
      {canRestore && <Button type="primary" onClick={()=>act('restore')}>核对并恢复分配</Button>}
    </Space>}>
    {!change ? <Wait {...detail}/> :
      <div className="rp-stack">
        <div className="rp-inline">
          <h4>{actionName(change.action)}</h4>
          {!!scopeLabel && (deleted.length ? <span>{scopeLabel}</span> : available(change.group) ?
            <button type="button" className="rp-textlink" onClick={()=>locate(change.address,change.group,crossScope)}>{scopeLabel}</button>:
            <span>{scopeLabel} · {known?'已删除':'已归档'}</span>)}
          {change.action.startsWith('insider') && !!change.group && <a href={'#/server/insider?rule='+change.group}>全局规则 #{change.group}</a>}
          {!!change.event && <span>关联事件 #{change.event}</span>}
          {!!change.closed_at ? <Tag>已结束</Tag> : !!change.marked_at && <Tag color="warning">服务器故障</Tag>}
        </div>
        <div className="rp-sub">{time(change.at)} · {change.actor?'管理员 #'+change.actor:'系统'} · 涉及 {count(change.users)} 人</div>
        {!deleted.length && !!(change.from||change.to) && <div className="rp-host">{change.from||'—'}<ArrowRightOutlined className="rp-arrow"/>{change.to||'—'}</div>}
        {!!deleted.length && <div className="rp-stack"><h4>已删除的空组</h4>
          {deleted.map(g=><div key={g.id} className="rp-wrap">#{g.id} {g.name||'未命名'} · <span className="rp-host">{g.host}</span></div>)}
        </div>}
        {!deleted.length && !!change.source_groups?.length && <div className="rp-inline">
          <span>原分组</span>
          {change.source_groups.map(g=>available(g)?<button type="button" key={g} className="rp-textlink" onClick={()=>locate(change.address,g,false)}>#{g}</button>:<span key={g}>#{g}{known?'（已删除）':''}</span>)}
          <span>转出 {count(change.moved||0)} 人</span>
          {change.action==='split'&&<span>原组保留 {count(change.remaining||0)} 人</span>}
        </div>}
        {change.reserve_host && <div className="rp-info rp-wrap">原组临时使用 {change.reserve_host}。恢复成员前请先复核原组入口。</div>}
        {change.action==='merge' && <div className="rp-info">来源组已归档。如需重新分配，请按下方名单核对每个人的当前归属。</div>}
        {crossScope && <div className="rp-info">{known?
          <button type="button" className="rp-textlink" onClick={()=>locate(change.address,change.group,true)}>此变更属于其他范围，切换到 {scopeName(change.address,board.scopes)} 核对</button>:
          '所属地址组已归档，仅可查阅历史。'}</div>}
        {change.note && <div className="rp-review-caption rp-wrap">{change.note}</div>}
        {canAct && <div className="rp-info">{temporary?'临时保通只更换入口。可在组详情复核常用地址，标记故障或结束事件均不自动回切。':
          !canRestore?'确认属于服务器故障后，先标记故障，再核对需要恢复的成员。':
          '下列是当时的变更。恢复前会另行核对当前归属和后续操作。'}</div>}
        {items.length ? <Impacts items={items}/> : !deleted.length && <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="这次变更没有可展示的成员明细"/>}
      </div>}
  </Drawer>;
}

export function HistoryDrawer({board,eventsOnly,close,open}:{board:Board;eventsOnly:boolean;close:()=>void;open:(id:number)=>void}) {
  const [q,setQ]=useState('');
  const [status,setStatus]=useState<'all'|'open'|'marked'|'closed'>(eventsOnly&&board.events.some(relevantEvent)?'open':'all');
  const rows=eventsOnly?board.events:board.changes;
  const id=numericSearch(q);
  const visible=rows.filter(r=>eventMatches(r,q) && (status==='all' || status==='open' && relevantEvent(r) ||
    status==='marked' && !!r.marked_at || status==='closed' && !!r.closed_at));
  return <Drawer open title={eventsOnly?'事件与恢复':'近期操作记录'} width={790} className="rp-drawer" onClose={close} zIndex={1140}>
    <div className="rp-stack">
      <div className="rp-inline">
        <Input.Search className="rp-flex" allowClear placeholder="事件号、组号、日期或说明" value={q} onChange={e=>setQ(e.target.value)}/>
        <Select aria-label="事件进度" className="rp-select" value={status} onChange={setStatus}
          options={[{label:'全部记录',value:'all'},{label:'待处理',value:'open'},{label:'服务器故障',value:'marked'},{label:'已结束',value:'closed'}]}/>
        {!!id && !visible.some(r=>r.id===id) && <Button onClick={()=>open(id)}>查变更 #{id}</Button>}
      </div>
      {eventsOnly && <div className="rp-sub">从最后一次变更向前核对。进入事件查看原名单和当前可恢复范围。</div>}
      <ChangeList rows={visible} open={open} label={q?'没有匹配的记录':eventsOnly?'暂无需要处理的事件':'暂无变更记录'}/>
    </div>
  </Drawer>;
}
