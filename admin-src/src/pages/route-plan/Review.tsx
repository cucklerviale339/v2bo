import React, {useEffect,useMemo,useRef,useState} from 'react';
import {Alert,Button,Checkbox,Input,Modal,Space,Table,message} from 'antd';
import {ArrowRightOutlined,ReloadOutlined} from '@ant-design/icons';
import {errorMessage,requestID,sendCommand} from './data';
import {actionName,canSubmit,groupName,normalizedIDs,verificationOptions,bucketLabels,count,eligibleForRestore} from './model';
import type {Action,Bucket,Command,Impact,Preview} from './model';

type OpenReview = {command:Command;description?:string;done?:()=>void};
export type Review = (command:Command,description?:string,done?:()=>void)=>void;
export function useReview(onCommit?:(command:Command,result:Preview)=>void) {
  const [current,setCurrent]=useState<OpenReview>();
  const launch:Review=(command,description,done)=>setCurrent(prev=>prev??{command,description,done});
  const dialog=current && <ReviewDialog {...current} close={()=>setCurrent(undefined)} committed={result=>{
    setCurrent(undefined);
    current.done?.();
    onCommit?.(current.command,result);
  }} />;
  return {launch,dialog};
}

const destructive:Action[]=['deleteEmpty','scopeArchive','release','feedbackRemove','serverDelete','insiderDelete'];
const shareable:Action[]=['nodeHost','feedbackCreate','feedbackAdd','feedbackRemove','stageMove','stageCreate','create','host','temporary','merge','return','keep','split','promote',
  'serverSave','serverUpdate','bind','insider','insiderDelete','move','release','restore'];
const benefits:Partial<Record<Action,string>>={
  carrier:'更新探针的线路归属，供多个入口同时异常时判断故障范围。不会更改订阅地址或探针连接。',
  create:'新成员在这个范围内的全部有权节点将跟随本组入口。',
  bind:'仅调整这些节点的地址组。原成员名单和客户端入口关联保持不变。',
  nodeHost:'仅调整所选节点的默认地址，不改分组和全局指定地址。',
  mark:'暂停受影响的自动调整。标记只改变故障归因，请在事件记录中另行恢复。',
  dismiss:'保留当前分配，关闭后不再自动撤回此事件。',
  release:'仅解除当前范围的分组。内鬼规则和反馈继续生效，其他未分配的普通节点走节点默认。',
  feedbackCreate:'先建立空的反馈组。加入成员后覆盖普通节点并保留各范围分组。',
  feedbackAdd:'覆盖全部有权普通节点，包括未绑定的节点。保留各范围分组与独立节点，内鬼规则仍优先。',
  feedbackRemove:'只退出反馈。内鬼规则继续生效，其他节点按当前有效分组或默认地址下发。',
  stageMove:'按人工判断转入选定的阶段组。仅调整本范围，其他范围保留原归属。',
  stageCreate:'创建空的阶段组，按自动处理策略管理。全站或本范围暂停时仍保持暂停。',
  promotion:'只改变自动晋级判断，不改变接收、监控和故障处理设置。',
  host:'保留原有成员和阶段。实际换址后重新累计本轮观察时长。',
  merge:'源组全部在册成员一起迁入，包括被覆盖和订阅无效的成员。',
  temporary:'常用入口和成员保留，复核到期时提醒，不能保证自动回切。',
  hold:'暂停相关自动处理，保留现有分配与监控探测。',
  restore:'仅撤回本次事件中符合条件的关系。后续人工变更不会被覆盖。',
  deleteEmpty:'删除后无法恢复此组。保留操作记录、入口监控和域名解析。提交时会再次检查在册成员及关联任务。',
  insider:'按整份订阅核对，含未绑定和有权可见的独立节点。下层成员归属保留。',
  insiderDelete:'删除规则可能影响群发排除名单。只暂停下发时请改为停用。',
  serverDelete:'删除会解除本节点的全部关联。所属分组的成员不变。',
  serverCopy:'复制出的节点默认隐藏，需另行确认绑定和启用。',
};

export function Impacts({items,countBy,selection}:{items:Impact[];countBy?:Preview;
  selection?:{ids:number[];update:(ids:number[])=>void}
}) {
  const [bucket,setBucket]=useState<Bucket|''>('');
  const [search,setSearch]=useState('');
  const [page,setPage]=useState(1);
  const filtered=useMemo(()=>{
    const keyword=search.trim().toLowerCase();
    const matches=new Map<string[],boolean>();
    const includesNodes=(nodes:string[])=>{
      if(!nodes?.length)return false;
      if(!matches.has(nodes))matches.set(nodes,nodes.some(n=>n.toLowerCase().includes(keyword)));
      return matches.get(nodes);
    };
    return items.filter(i=>(!bucket||i.bucket===bucket) && (!keyword ||
      [String(i.user),i.before,i.after,i.reason].some(v=>v?.toLowerCase().includes(keyword))||includesNodes(i.nodes)));
  },[items,search,bucket]);
  const buckets=(Object.keys(bucketLabels) as Bucket[]).map(key=>{
    const value=countBy?countBy[key==='conflict'?'conflicts':key]:items.filter(i=>i.bucket===key).length;
    return {key,value:value||0};
  });
  return <>
    <div className="rp-impact-totals" role="group" aria-label="按影响筛选">
      {buckets.map(({key,value})=><button type="button" key={key} className={'rp-impact-'+key}
        aria-pressed={bucket===key} disabled={value===0} onClick={()=>{setBucket(prev=>prev===key?'':key);setPage(1);}}>
        <span>{bucketLabels[key]}</span><strong>{count(value)}</strong>
      </button>)}
    </div>
    {items.length>0 && <>
      <div className="rp-inline">
        <Input.Search value={search} allowClear className="rp-search" placeholder="查找用户 ID、地址或节点"
          onChange={event=>{setSearch(event.target.value);setPage(1);}} />
        <span className="rp-sub">{bucket?bucketLabels[bucket]+' · ':''}{count(filtered.length)} 条明细</span>
        {bucket && <Button size="small" onClick={()=>{setBucket('');setPage(1);}}>全部明细</Button>}
      </div>
      <Table<Impact> rowKey={i=>String(i.user)} size="small" dataSource={filtered}
        rowSelection={selection?{preserveSelectedRowKeys:true,selectedRowKeys:selection.ids.map(String),
          onChange:keys=>selection.update(normalizedIDs(keys.map(Number))),
          getCheckboxProps:row=>({disabled:row.bucket==='conflict'||row.bucket==='skipped'})}:undefined}
        pagination={{pageSize:8,current:page,showSizeChanger:false,onChange:setPage,hideOnSinglePage:true}}
        scroll={{x:570}} locale={{emptyText:'没有匹配的变更'}}
        columns={[
          {title:'用户 ID',width:102,render:(_,row)=><strong>{row.user||'—'}</strong>},
          {title:'变更前后',render:(_,row)=><div className="rp-wrap">
            <span>{row.before||'—'}</span><ArrowRightOutlined className="rp-arrow" aria-label="改为"/><strong>{row.after||'—'}</strong>
            {!!row.nodes?.length && <details className="rp-inline-detail"><summary>{row.nodes.length} 个节点</summary>{row.nodes.join('、')}</details>}
          </div>},
          {title:'影响',width:190,render:(_,row)=><div className="rp-wrap">
            <span className={'rp-tone-'+row.bucket}>{bucketLabels[row.bucket]||row.bucket}</span>
            {row.reason && <div className="rp-sub">{row.reason}</div>}
          </div>},
        ]}/>
    </>}
  </>;
}

export function impactText(command:Command) {
  const names=[
    command.group && '#'+command.group,
    command.groups?.length && command.groups.map(n=>'#'+n).join('、'),
    command.event && '事件 #'+command.event,
    command.target && '目标 #'+command.target,
    command.users?.length && count(command.users.length)+' 人',
    command.nodes?.length && count(command.nodes.length)+' 个节点',
    command.host, command.name,
  ];
  return names.filter(Boolean).join(' · ');
}

function ReviewDialog({command,description,close,committed}:OpenReview & {close:()=>void;committed:(result:Preview)=>void}) {
  const [draft,setDraft]=useState(command);
  const [tick,setTick]=useState(0);
  const [preview,setPreview]=useState<Preview>();
  const [error,setError]=useState('');
  const [applying,setApplying]=useState(false);
  const [loading,setLoading]=useState(true);
  const [ack,setAck]=useState(false);
  const [accept,setAccept]=useState(!!command.accept_unknown);
  const [share,setShare]=useState(!!command.shared);
  const [note,setNote]=useState(command.note||'');
  const [adjust,setAdjust]=useState(false);
  const [restoreUsers,setRestoreUsers]=useState<number[]>([]);
  const id=useRef('');
  const lock=useRef(false);
  const live=useRef(true);
  useEffect(()=>{
    live.current=true;
    return ()=>{live.current=false;};
  },[]);
  useEffect(()=>{
    let valid=true;
    setError('');setPreview(undefined);setAck(false);setLoading(true);setAdjust(false);setRestoreUsers([]);
    id.current='';
    sendCommand(draft).then(p=>{
      if(!valid)return;
      setPreview(p);
    }).catch(e=>{if(valid)setError(errorMessage(e));}).finally(()=>{if(valid)setLoading(false);});
    return ()=>{valid=false;};
  },[draft,tick]);
  const retry=()=>{
    if(lock.current)return;
    setPreview(undefined);setLoading(true);setTick(v=>v+1);
  };
  const needsAck=!!(preview?.warnings.length || draft.accept_unknown || draft.shared);
  // Early validation can stop a preview before the comparison has run.
  // A completed comparison has a revision even when it really affects nobody.
  const calculated=!!preview?.revision;
  const blocked=!canSubmit(preview,needsAck,ack) || adjust || !!restoreUsers.length;
  const apply=async()=>{
    if(lock.current || loading || !preview || blocked)return;
    lock.current=true;
    setError('');setApplying(true);
    try {
      if(!id.current) id.current=requestID();
      const result=await sendCommand(draft,{revision:preview.revision,request:id.current});
      if(!live.current)return;
      const newGroup=['create','split','feedbackCreate','stageCreate'].includes(command.action) && result.group;
      const done=command.action==='deleteEmpty'?'已删除 '+count(command.groups.length)+' 个空组':'已提交';
      message.success(done+(newGroup?' · 新分组 #'+newGroup:'')+(result.id?' · 变更 #'+result.id:''));
      committed(result);
    } catch(e) {
      if(live.current)setError(errorMessage(e));
    } finally {
      lock.current=false;
      if(live.current)setApplying(false);
    }
  };
  const partial=preview && draft.action==='restore' && preview.conflicts>0 ? eligibleForRestore(preview.items) : [];
  const options=verificationOptions(preview,draft);
  const actionable=shareable.includes(draft.action) && (options.health || options.shared);
  const subset=(users:number[])=>{
    if(!users.length || lock.current)return;
    setPreview(undefined);
    setDraft({...draft,users:normalizedIDs(users)});
  };
  const title=actionName(draft.action);
  const cancel=()=>{if(!lock.current)close();};
  const danger=destructive.includes(draft.action);
  const deleting=draft.action==='deleteEmpty';
  const benefit=draft.action==='host' && draft.address===0?
    '更换反馈组的普通节点入口。保留原分组，独立节点不受影响，内鬼规则仍优先。':
    draft.action==='insider' && draft.insider?.exclude_independent?
      '命中此规则时隐藏独立节点，按整份订阅核对普通节点及额外节点。各范围的成员归属保留。':benefits[draft.action];
  return <Modal title={deleting?'删除 '+count(draft.groups.length)+' 个空组？':'核对影响 · '+title} open width={deleting?540:850} className="rp-modal" zIndex={1410} onCancel={cancel}
    maskClosable={!applying} closable={!applying} keyboard={!applying}
    footer={<div className="rp-review-actions">
      <span className="rp-sub">{preview ? (calculated?(deleting?'在册成员 ':'核对对象 ')+count(preview.total)+' 人':'尚未计算影响人数') : ''}</span>
      <Space wrap>
        <Button disabled={applying} onClick={cancel}>{deleting?'取消':'返回'}</Button>
        {!loading && !adjust && (!deleting||error||blocked) && <Button icon={<ReloadOutlined/>} disabled={applying} onClick={retry}>重新预览</Button>}
        <Button danger={danger} type="primary" loading={applying} disabled={loading || blocked} onClick={apply}>
          {error && id.current?'重试同一请求':deleting?'确认删除':'确认提交'}
        </Button>
      </Space>
    </div>}>
    <div className="rp-stack">
      <div className="rp-review-caption">
        <strong className="rp-wrap">{description||impactText(draft)||title}</strong>
        {deleting && <div className="rp-delete-list">
          {preview?.deleted_groups?.length && !preview.blocked.length ?
            preview.deleted_groups.map(g=><div className="rp-wrap" key={g.id}>{groupName(g)} · <span className="rp-host">{g.host}</span></div>) :
            <div className="rp-wrap">{impactText(draft)}</div>}
        </div>}
        {draft.action==='restore' && !!draft.users?.length && <div className="rp-warning">本次仅恢复已单独核对的 {count(draft.users.length)} 人。</div>}
        {benefit && <div className="rp-sub">{benefit}</div>}
        {draft.note && <div className="rp-sub">备注 · {draft.note}</div>}
      </div>
      {loading && <div className="rp-info" role="status">{deleting?'正在核对在册成员及关联任务…':'正在计算受影响的成员与节点…'}</div>}
      {!!error && <Alert type="error" showIcon message={error} description={!!id.current && '若上次请求已提交，重试同一请求不会重复执行。名单变化时请重新预览。'}/>}
      {!!preview?.blocked.length && <Alert type="error" showIcon message="暂时无法提交"
        description={preview.blocked.map((v,i)=><div key={i}>{v}</div>)}/>}
      {!!preview?.warnings.length && <Alert type="warning" showIcon message={preview.warnings.map((v,i)=><div key={i}>{v}</div>)}/>}
      {!!partial.length && <Alert type="info" showIcon message={'已排除冲突对象，剩余 '+count(partial.length)+' 人可重新核对'}
        action={<Button disabled={applying} onClick={()=>subset(partial)}>只预览这批人</Button>}/>}
      {actionable && !loading && !!(error||preview?.blocked.length||preview?.warnings.length||draft.shared||draft.accept_unknown) &&
        <div className="rp-resolve">
          {!adjust ? <Button disabled={applying} onClick={()=>setAdjust(true)}>核对健康和共享条件</Button> :
            <div className="rp-stack">
              {options.health && <Checkbox checked={accept} onChange={e=>setAccept(e.target.checked)}>健康证据不足，已人工核实目标</Checkbox>}
              {options.shared && <Checkbox checked={share} onChange={e=>setShare(e.target.checked)}>允许与现有引用共享此地址</Checkbox>}
              <Input.TextArea rows={2} maxLength={240} showCount placeholder="填写人工核实依据与原因" value={note} onChange={e=>setNote(e.target.value)}/>
              <Space wrap>
                <Button disabled={(accept||share||draft.action==='stageMove'||draft.action==='stageCreate')&&!note.trim()} onClick={()=>{
                  setPreview(undefined);
                  setDraft({...draft,accept_unknown:accept,shared:share,note:note.trim()});
                }}>按上述条件重新预览</Button>
                <Button type="text" onClick={()=>setAdjust(false)}>取消调整</Button>
              </Space>
            </div>}
        </div>}
      {restoreUsers.length>0 && <div className="rp-inline rp-selection">
        <strong>选中 {count(restoreUsers.length)} 人</strong>
        <Button onClick={()=>subset(restoreUsers)}>只预览所选成员</Button>
        <Button type="link" onClick={()=>setRestoreUsers([])}>取消选择</Button>
      </div>}
      {preview && calculated && (!deleting||preview.total>0) && <Impacts key={preview.revision} items={preview.items} countBy={preview}
        selection={draft.action==='restore' && !applying ? {ids:restoreUsers,update:setRestoreUsers}:undefined}/>}
      {needsAck && preview && !preview.blocked.length && !adjust &&
        <Checkbox checked={ack} disabled={applying} onChange={e=>setAck(e.target.checked)}>{deleting?'我已核对以上空组和提示':'我已核对提示及涉及的成员和节点'}</Checkbox>}
    </div>
  </Modal>;
}
