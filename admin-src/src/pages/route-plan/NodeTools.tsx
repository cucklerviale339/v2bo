import React,{useState} from 'react';
import {Alert,Button,Drawer,Empty,Input,Modal,Select,Space,Table,Tag,Tooltip} from 'antd';
import {PlusOutlined,ReloadOutlined,SearchOutlined} from '@ant-design/icons';
import type {AddressReference,Board,ManagedNode,Scope} from './model';
import {addressSummaryQuery,count,referenceMemberQuery,describeSource,feedbackRoute,groupRoute,nodeRate,healthLabels,routeParams,scopeName,time} from './model';
import {useRouteQuery} from './data';
import type {Review} from './Review';
import GroupEditor from './GroupEditor';
import MembersDrawer,{receiptHint} from './Members';
import type {EditCommand,MemberView} from './Members';

function ScopeList({board,close,edit,filter}:{
  board:Board;close:()=>void;edit:(intent:EditCommand)=>void;filter:(id:number)=>void;
}) {
  const [q,setQ]=useState('');
  const rows=board.scopes.filter(s=>!q || s.name.toLowerCase().includes(q.trim().toLowerCase()) || '#'+s.id===q.trim());
  return <Drawer title="节点地址组" open width={740} className="rp-drawer" onClose={close}>
    <div className="rp-stack">
      <div className="rp-sub">在这里命名节点范围。选中节点后可调整绑定，成员名单在「备用监控 → 谁是卧底」维护。</div>
      <div className="rp-toolbar">
        <Input.Search className="rp-search" value={q} onChange={e=>setQ(e.target.value)} allowClear placeholder="名称或组号"/>
        <Button type="primary" icon={<PlusOutlined/>} onClick={()=>edit({action:'scope'})}>新建地址组</Button>
      </div>
      <Table<Scope> rowKey="id" dataSource={rows} scroll={{x:590}} size="middle"
        pagination={{pageSize:12,hideOnSinglePage:true,showSizeChanger:false}}
        locale={{emptyText:q?'未找到该地址组':'暂无地址组'}}
        columns={[
          {title:'节点地址组',render:(_,s)=><div className="rp-wrap">
            <strong>{s.name}</strong> <span className="rp-sub">#{s.id}</span>
            <div className="rp-sub">{[...new Set(board.nodes.filter(n=>!n.independent && n.address===s.id).map(nodeRate))].join('、')}</div>
            {!!s.receive_group && <div className="rp-sub">接收组 #{s.receive_group}</div>}
          </div>},
          {title:'绑定节点',width:108,align:'right',render:(_,s)=>
            <button type="button" className="rp-textlink" onClick={()=>{close();filter(s.id);}}>{count(s.nodes)} 个</button>},
          {title:'分组下发',width:125,align:'right',render:(_,s)=>
            <a href={'#'+groupRoute(s.id)}>{count(s.expected)} 人</a>},
          {title:'节点默认',width:110,align:'right',render:(_,s)=>count(s.defaults)+' 人'},
          {title:'操作',width:144,align:'right',render:(_,s)=><Space size={0}>
            <Button type="link" size="small" onClick={()=>edit({action:'scope',address:s.id,name:s.name})}>改名</Button>
            <Tooltip title={s.nodes||s.assigned||s.receive_group||s.enabled?'须先处理绑定节点、成员和自动接收设置':'系统会再核对有无活动依赖'}>
              <Button type="link" size="small" danger disabled={!!(s.nodes||s.assigned||s.receive_group||s.enabled)}
                onClick={()=>edit({action:'scopeArchive',address:s.id})}>归档</Button>
            </Tooltip>
          </Space>},
        ]}/>
      <div className="rp-sub">按范围分别计算有效用户，同一个人可以在不同节点范围内。</div>
    </div>
  </Drawer>;
}

function bindingLabel(row:ManagedNode,board:Board) {
  return row.independent?'独立节点':scopeName(row.address,board.scopes);
}
function BindNodes({board,rows,review,close}:{board:Board;rows:ManagedNode[];review:Review;close:()=>void}) {
  const [target,setTarget]=useState<number>();
  const [note,setNote]=useState('');
  const changed=rows.filter(r=>r.address!==target);
  const destination=target===0?'解除绑定，走节点默认':target?('绑定到 '+scopeName(target,board.scopes)):'';
  const submit=()=>{
    if(target==null || !changed.length || rows.some(r=>r.independent))return;
    review({action:'bind',nodes:changed.map(r=>r.key),address:target,note:note.trim()},
      destination+'　'+changed.map(r=>r.name+' ('+r.key+')').join('、'),close);
  };
  return <Modal open title="调整节点绑定" onCancel={close} onOk={submit} width={610} className="rp-modal"
    okText="预览影响" okButtonProps={{disabled:target==null||!changed.length}} maskClosable={false}>
    <div className="rp-stack">
      <div>已选 {count(rows.length)} 个节点。内鬼规则和全站反馈优先，其余用户按绑定范围的分组或节点默认地址下发。</div>
      <Select showSearch placeholder="选择地址组或解除绑定" aria-label="目标范围" optionFilterProp="label"
        options={[...board.scopes.map(s=>({value:s.id,label:s.name+' · #'+s.id})),{value:0,label:'解除绑定，走节点默认'}]}
        value={target} onChange={setTarget}/>
      <Table<ManagedNode> rowKey="key" dataSource={rows} size="small" pagination={{pageSize:6,hideOnSinglePage:true,showSizeChanger:false}}
        columns={[
          {title:'节点',render:(_,r)=><div className="rp-wrap">{r.name}<div className="rp-sub">{r.key} · {nodeRate(r)}</div></div>},
          {title:'当前地址组',render:(_,r)=>bindingLabel(r,board)},
          {title:'调整后',render:(_,r)=>target==null?'—':r.address===target?'保持不变':target===0?'节点默认':scopeName(target,board.scopes)},
        ]}/>
      {target!=null && <span className="rp-sub">只提交有变化的 {count(changed.length)} 个节点。</span>}
      <Input.TextArea rows={2} placeholder="操作说明（选填）" value={note} maxLength={240} onChange={e=>setNote(e.target.value)}/>
    </div>
  </Modal>;
}

const refKey=(r:AddressReference)=>JSON.stringify([r.host,r.source,r.address,r.group,r.rule]);
const normalizeHost=(host:string)=>host.trim().toLowerCase().replace(/\.$/,'').replace(/^\[([a-f0-9:]+)\]$/,'$1');

function AddressLookup({board,initial,close,filter}:{board:Board;initial:string;close:()=>void;filter:(id:number,host?:string)=>void}) {
  const [q,setQ]=useState(initial);
  const [host,setHost]=useState(normalizeHost(initial));
  const [viewer,setViewer]=useState<MemberView>();
  const text=normalizeHost(q);
  const query=addressSummaryQuery(host);
  const totals=useRouteQuery('members',query,!!host);
  const actual=useRouteQuery('members',{...query,filter:'actual'},!!host);
  const refs=board.references.filter(r=>host?r.host===host:!text||r.host.includes(text));
  const show=(ref?:AddressReference,mode:'expected'|'actual'='expected')=>{
    const filter=mode==='actual'?'actual':undefined;
    setViewer({title:(ref?.host||host)+' · '+(ref?describeSource(ref):'全站有效用户'),
      query:{...(ref?referenceMemberQuery(ref):query),filter}});
  };
  const source=(ref:AddressReference)=>{
    const label=describeSource(ref);
    if(ref.source==='group' && ref.group) return <a href={'#'+groupRoute(ref.address,ref.group)}>{label}</a>;
    if(ref.source==='feedback' && ref.group) return <a href={'#'+feedbackRoute(ref.group)}>{label}</a>;
    if((ref.source==='insider'||ref.source==='extra') && ref.rule) return <a href={'#/server/insider?rule='+ref.rule}>{label}</a>;
    if(ref.source==='default') return <button type="button" className="rp-textlink" onClick={()=>{close();filter(ref.address||0,ref.host);}}>{label}</button>;
    return label;
  };
  return <Drawer open title="按地址查找" onClose={close} width={830} className="rp-drawer">
    <div className="rp-stack">
      <Input.Search autoFocus className="rp-flex" value={q} allowClear placeholder="输入域名或 IP，可按片段筛选"
        enterButton="查全站去重人数" onChange={e=>{setQ(e.target.value);setHost('');}} onSearch={v=>setHost(normalizeHost(v))}/>
      {host ? <div className="rp-review-caption rp-stack">
        <strong className="rp-host">{host}</strong>
        <div className="rp-inline">
          <span>仅统计当前有效用户</span>
          {totals.error?<Button onClick={totals.refresh} title={totals.error}>重试预计人数</Button>:
            <Button loading={totals.loading} disabled={!totals.data?.total} onClick={()=>show()}>预计下发 {count(totals.data?.total)} 人</Button>}
          {actual.error?<Button onClick={actual.refresh} title={actual.error}>重试实际人数</Button>:
            <Button loading={actual.loading} disabled={!actual.data?.total} onClick={()=>show(undefined,'actual')}>近 24 小时响应 {actual.data&&!actual.data.total?'无记录':count(actual.data?.total)+' 人'}</Button>}
          <a href={'#/dns-failover?tab=entries&host='+encodeURIComponent(host)}>查看监控</a>
        </div>
        {actual.data && !actual.data.complete && <div className="rp-warning">实际响应记录不完整，仅列出可核实的记录。</div>}
        <div><Button type="link" size="small" onClick={()=>{setQ('');setHost('');}}>返回全部地址</Button></div>
      </div>:<div className="rp-sub">选择一个地址查看有效用户总数。下表按来源分别计算，同一用户可能出现多次。</div>}
      <Table<AddressReference> size="middle" rowKey={refKey} dataSource={refs} scroll={{x:705}}
        pagination={{defaultPageSize:12,hideOnSinglePage:true,showSizeChanger:false}}
        locale={{emptyText:<Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="没有匹配的配置、预计下发或近期响应记录"/>}}
        columns={[
          {title:'地址',render:(_,r)=><button type="button" className="rp-host rp-textlink" onClick={()=>{setQ(r.host);setHost(r.host);}}>{r.host}</button>},
          {title:'来源',width:160,render:(_,r)=><div>{source(r)}
            {r.configured && !r.users && <div className="rp-sub">已配置，暂无预计下发</div>}
            {!r.users && !r.configured && r.actual>0 && <div className="rp-sub">近期响应</div>}<div className="rp-sub">{r.address?scopeName(r.address,board.scopes):r.source==='feedback'?'未绑定普通节点':r.rule?'全局':r.source==='default'?'未绑定或独立':'未标明范围'}{r.nodes>0 && ' · '+count(r.nodes)+' 节点'}</div></div>},
          {title:'预计下发',align:'right',width:116,sorter:(a,b)=>a.users-b.users,render:(_,r)=>
            <button type="button" className="rp-textlink" disabled={!r.users} onClick={()=>show(r)}>{count(r.users)} 人</button>},
          {title:<Tooltip title="近 24 小时，包含当前订阅已失效的用户。">实际响应</Tooltip>,align:'right',width:116,sorter:(a,b)=>a.actual-b.actual,
            render:(_,r)=>r.actual?<button type="button" className="rp-textlink" onClick={()=>show(r,'actual')}>{count(r.actual)} 人</button>:'无记录'},
          {title:'入口健康',width:120,render:(_,r)=><div>
            <span className={'rp-health rp-health-'+r.health}>{healthLabels[r.health]||'健康未知'}</span>
            {!!r.check_port && <div className="rp-sub">检测端口 {r.check_port}</div>}
          </div>},
        ]}/>
      <div className="rp-sub">{time(board.at)} · 预计按最近已知客户端计算。下表实际响应按近 24 小时的全部用户统计。{!board.complete&&'记录不完整。'}{receiptHint}</div>
    </div>
    {viewer && <MembersDrawer view={viewer} board={board} close={()=>setViewer(undefined)}/>}
  </Drawer>;
}

export default function NodeTools({board,path,selected,clear,filter,review,refresh}:{
  board:Board;path:string;selected:string[];clear:()=>void;filter:(id:number,host?:string)=>void;review:Review;refresh:()=>void;
}) {
  const params=routeParams(path);
  const [scopes,setScopes]=useState(params.get('scopes')==='1');
  const [lookup,setLookup]=useState<string|null>(params.get('host'));
  const [bind,setBind]=useState(false);
  const [act,setAct]=useState<EditCommand>();
  const keys=new Set(selected);
  const rows=board.nodes.filter(n=>keys.has(n.key));
  const mismatch=rows.length!==keys.size;
  const independent=rows.some(n=>n.independent);
  return <>
    <Button onClick={()=>setScopes(true)}>地址组管理</Button>
    <Button icon={<SearchOutlined/>} onClick={()=>setLookup('')}>按地址查找</Button>
    <Tooltip title="刷新节点和分组"><Button aria-label="刷新节点和分组" icon={<ReloadOutlined/>} onClick={refresh}/></Tooltip>
    {!!selected.length && <div className="rp-selection rp-inline">
      <strong>已选 {count(selected.length)} 个节点</strong>
      <Button disabled={mismatch||independent} onClick={()=>setBind(true)}>调整绑定</Button>
      <Button disabled={mismatch} onClick={()=>setAct({action:'nodeHost',nodes:[...selected],
        description:'更换默认地址　'+rows.map(r=>r.name+' ('+r.key+')').join('、')})}>修改默认地址</Button>
      <Button type="link" onClick={clear}>清空</Button>
      {independent && <Tag>独立节点不参与绑定</Tag>}
      {mismatch && <Alert type="warning" message="节点列表发生变化，请刷新后重新选择。"/>}
    </div>}
    {scopes && <ScopeList board={board} close={()=>setScopes(false)} edit={setAct} filter={filter}/>}
    {lookup!==null && <AddressLookup board={board} initial={lookup} close={()=>setLookup(null)} filter={filter}/>}
    {bind && <BindNodes board={board} rows={rows} review={review} close={()=>setBind(false)}/>}
    {act && <GroupEditor board={board} intent={act} review={review} close={()=>setAct(undefined)}/>}
  </>;
}
