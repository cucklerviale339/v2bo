import React,{useEffect,useState} from 'react';
import {Alert,Button,Drawer,Dropdown,Empty,Input,Select,Space,Table,Tag,Tooltip} from 'antd';
import {ArrowRightOutlined,DownOutlined,PlusOutlined,ReloadOutlined,TeamOutlined} from '@ant-design/icons';
import type {Board,Group,GroupTab,Health,ManagedNode,MemberFilter} from './model';
import {
  canReceive,count,coverageRows,emptyGroupProblem,groupName,isGroupChange,mergeProblem,relevantEvent,healthLabels,matchesGroup,matchingOrigins,memberKind,numericSearch,
  multiGroupQuery,nodeRate,policyLabels,promotionLabels,sitePromotion,stageTargets,routeParams,scopeName,tabFor,time,
} from './model';
import {useRouteQuery,Wait} from './data';
import {useReview} from './Review';
import MembersDrawer,{receiptHint} from './Members';
import type {MemberView,EditCommand} from './Members';
import GroupEditor from './GroupEditor';
import Migration from './Migration';
import {ChangeDrawer,ChangeList,HistoryDrawer} from './History';

export function HealthText({value,port}:{value:Health;port?:number}) {
  const status=healthLabels[value]?value:'unknown';
  return <span>
    {!!port && <span className="rp-sub" title="仅用于入口健康检测，订阅沿用节点端口">检测端口 {port} · </span>}
    <span className={'rp-health rp-health-'+status}>{healthLabels[status]}</span>
  </span>;
}
function Status({group:g,at}:{group:Group;at:number}) {
  if(!g.active)return <span className="rp-sub">{g.total===0?'历史空组':'历史分组'}</span>;
  return <div className="rp-status">
    <HealthText value={g.health}/>
    {!!g.review_at && <div className="rp-warning">{g.temporary_host?'临时入口':'人工接管'} · {g.review_at<=at?'待复核':time(g.review_at)+' 复核'}</div>}
    {g.unknown>0 && <div className="rp-warning">{count(g.unknown)} 人未能判定</div>}
    {!g.expected && !g.unknown && <div className="rp-sub">{!g.total?'空组':g.total===g.inactive?'订阅均无效':
      g.total===g.covered?(g.feedback_covered===g.total?'反馈覆盖':g.feedback_covered===0?'内鬼覆盖':'全局覆盖'):g.total===g.defaults?'当前走节点默认':g.total===g.hidden?'无可见节点':'暂无分组下发'}</div>}
  </div>;
}

type OpenMembers=(value:MemberView)=>void;
type Edit=(value:EditCommand)=>void;
function GroupDetails({group:g,board,edit,members,openChange,close}:{
  group:Group;board:Board;edit:Edit;members:OpenMembers;openChange:(n:number)=>void;close:()=>void;
}) {
  const base={address:g.address,group:g.id};
  const current=groupName(g);
  const breakdown:[MemberFilter,string,number][]=[
    ['expected','本组下发',g.expected],...coverageRows(g),['inactive','订阅无效',g.inactive],
    ['hidden','无可见节点',g.hidden],['unknown','未能判定',g.unknown],
  ];
  if(g.defaults)breakdown.push(['default','当前走节点默认',g.defaults]);
  const show=(filter:MemberFilter='')=>members({title:current,query:{...base,filter}});
  const changes=board.changes.filter(e=>isGroupChange(e,g));
  const events=board.events.filter(e=>isGroupChange(e,g) && relevantEvent(e));
  const origins=(g.origin_ids||[]).filter(v=>v!==g.id);
  const isReceiver=board.scopes.some(s=>s.receive_group===g.id && s.id===g.address);
  const references=board.references.filter(ref=>ref.host===g.host && ref.group!==g.id);
  const normal=board.references.find(r=>r.group===g.id&&r.host===g.normal_host);
  const deleteNote=emptyGroupProblem(g,board);
  const remove=g.total===0 && <Button danger disabled={!!deleteNote} onClick={()=>edit({address:g.address,groups:[g.id],action:'deleteEmpty'})}>删除空组</Button>;
  return <Drawer open title={current} width={660} className="rp-drawer" onClose={close}
    footer={!g.active ? remove : <div className="rp-review-actions">
      <Button type="text" onClick={()=>edit({...base,action:'rename',name:g.name})}>修改组名</Button>
      <Space wrap>
        <Button disabled={!!g.review_at} onClick={()=>edit({...base,action:'policy',policy:g.policy})}>处理策略</Button>
        {!g.review_at && !!g.total && <Button onClick={()=>show()}>{stageTargets(board.groups,g).length?'调整成员与阶段':'转移或解除分配'}</Button>}
        {remove}
        {canReceive(g) && <Button type="primary" onClick={()=>members({title:'加入 '+current,query:{address:g.address},target:g.id})}>加入成员</Button>}
      </Space>
    </div>}>
    <div className="rp-stack rp-group-detail">
      <div className="rp-inline">
        <strong>{scopeName(g.address,board.scopes)}</strong>
        <span>{memberKind(g)}</span><span>{policyLabels[g.policy]}</span>
        {!g.active && <Tag>历史分组</Tag>}
        {isReceiver && <Tag>新用户接收组</Tag>}
      </div>
      <div className="rp-detail-section">
        <div className="rp-inline">
          <h4>{g.temporary_host?'临时入口':'当前入口'}</h4>
          <strong className="rp-host rp-flex">{g.host}</strong>
          <HealthText value={g.health} port={g.check_port}/>
        </div>
        {g.temporary_host && <div className="rp-inline">
          <h4>常用入口</h4>
          <a className="rp-host rp-flex" href={'#/dns-failover?tab=entries&host='+encodeURIComponent(g.normal_host)}>{g.normal_host}</a>
          <HealthText value={normal?.health||'unknown'} port={normal?.check_port}/>
        </div>}
        {!!references.length && <a href={'#/server/manage?host='+encodeURIComponent(g.host)}>
          此地址还有 {count(references.length)} 个配置或下发来源
        </a>}
        {!!g.review_at && <div className="rp-warning">
          {g.review_at<=board.at?'请复核':'复核时间'}　{time(g.review_at)}　{g.note}
        </div>}
        {g.active && <Space wrap size={8}>
          {g.review_at ? <>
            {g.temporary_host ? <>
              <Button type="primary" onClick={()=>edit({...base,action:'return'})}>回切常用</Button>
              <Button onClick={()=>edit({...base,action:'keep'})}>设为常用</Button>
            </>:<Button type="primary" onClick={()=>edit({...base,action:'resume'})}>结束接管</Button>}
            <Button onClick={()=>edit({...base,action:'temporary'})}>{g.temporary_host?'更换临时入口':'切换临时入口'}</Button>
            <Button onClick={()=>edit({...base,action:'extend'})}>延长维护</Button>
          </>:<>
            <Button onClick={()=>edit({...base,action:'host'})}>更换入口</Button>
            <Button onClick={()=>edit({...base,action:'temporary'})}>临时切换</Button>
            <Button onClick={()=>edit({...base,action:'hold'})}>人工接管</Button>
          </>}
          <Button type="link" href={'#/dns-failover?tab=entries&host='+encodeURIComponent(g.host)}>检查监控</Button>
        </Space>}
      </div>
      {g.active && <>
        <div className="rp-inline">
          <h4 className="rp-flex">在册成员</h4>
          <button type="button" className="rp-textlink" onClick={()=>show()}>{count(g.total)} 人 <ArrowRightOutlined/></button>
        </div>
        <div className="rp-breakdown">
          {breakdown.map(([key,label,value])=><button key={key} type="button" disabled={!value} onClick={()=>show(key)}>
            <span>{label}</span><strong>{count(value)}</strong>
          </button>)}
        </div>
        <div className="rp-inline">
          <Tooltip title={receiptHint}>
            <button type="button" className="rp-textlink" onClick={()=>show('actual')}>近 24 小时实际响应　{g.actual>0?count(g.actual)+' 人':'无记录'}</button>
          </Tooltip>
          <span className="rp-sub">{!board.complete?'记录不完整 · ':''}{board.since?'自 '+time(board.since)+' 起':''}</span>
        </div>
      </>}
      {g.active && <div className="rp-detail-section rp-stack">
        <div className="rp-inline">
          <h4 className="rp-flex">自动处理</h4>
          <span>{g.auto_status||policyLabels[g.policy]}</span>
        </div>
        {g.auto_reason && <div className="rp-wrap">{g.auto_reason}</div>}
        <div className="rp-wrap">自动晋级　{g.promotion_reason||'按有效响应、健康与阶段条件判断'}</div>
        {g.roster_frozen && <span className="rp-sub">原名单已冻结。组名不代表系统阶段。</span>}
        {(g.role==='whitelist' || g.role==='stable') && <div className="rp-sub">人工转入时，请从原分组的成员名单选择用户，再点「调整阶段」。</div>}
        <div className="rp-sub">最近探针报告　{g.checked_at?time(g.checked_at):'暂无记录'}
          {g.healthy_since>0 && '　连续健康起点　'+time(g.healthy_since)}
        </div>
      </div>}
      <div className="rp-sub rp-wrap">第 {g.generation} 轮
        {g.root>0 && g.root!==g.id && ' · 原始组 #'+g.root}
        {g.parent>0 && ' · 上一级 #'+g.parent}
        {origins.length>0 && ' · 关联来源 '+origins.map(n=>'#'+n).join('、')}
      </div>
      {g.total===0 && !!deleteNote && <div className="rp-warning">{deleteNote}，再删除空组。</div>}
      {events.length>0 && <><h4>待处理事件</h4><ChangeList rows={events} open={openChange}/></>}
      <h4>近期操作</h4><ChangeList rows={changes} open={openChange}/>
    </div>
  </Drawer>;
}

function ScopeNodes({board,close}:{board:Board;close:()=>void}) {
  const rows=board.nodes.filter(n=>n.address===board.address && !n.independent);
  return <Drawer open title={scopeName(board.address,board.scopes)+' · 绑定节点'} width={710} className="rp-drawer" onClose={close}>
    <div className="rp-stack">
      <div className="rp-toolbar">
        <strong>共 {count(rows.length)} 个节点</strong>
        <a href={'#/server/manage?address='+board.address}>在节点管理中调整绑定</a>
      </div>
      <div className="rp-sub">同一用户可以在不同范围各有一个分组。范围按节点绑定划分，倍率取自节点配置。</div>
      <Table<ManagedNode> rowKey="key" dataSource={rows} scroll={{x:530}} size="small"
        pagination={{pageSize:15,hideOnSinglePage:true,showSizeChanger:false}}
        columns={[
          {title:'节点',render:(_,r)=><div className="rp-wrap"><a href={'#/server/manage?node='+encodeURIComponent(r.key)}>{r.name||r.key}</a>
            <div className="rp-sub">{r.key}{!r.visible && ' · 已隐藏'}</div></div>},
          {title:'倍率',width:110,render:(_,r)=>nodeRate(r)},
          {title:'节点默认地址',render:(_,r)=><span className="rp-host">{r.host||'—'}</span>},
        ]}/>
    </div>
  </Drawer>;
}

function FeedbackGroups({board,initial,members,edit,close}:{
  board:Board;initial:number;members:OpenMembers;edit:Edit;close:()=>void;
}) {
  const [term,setTerm]=useState(initial?'#'+initial:'');
  const rows=(board.feedback||[]).filter(g=>matchesGroup(g,term));
  const show=(g:Group,filter:MemberFilter='',add=false)=>members({
    title:groupName(g)+(add?' · 加入反馈':' · 反馈成员'),
    query:add?{address:0}:{address:0,group:g.id,filter},
    feedback:{group:g.id,action:add?'feedbackAdd':'feedbackRemove'},
  });
  return <Drawer open title="全站反馈" width={860} className="rp-drawer" onClose={close}>
    <div className="rp-stack">
      <div className="rp-info">
        <strong>仅人工维护，保留各范围原分组。</strong>
        <div>反馈入口覆盖用户有权使用的全部普通节点，含未绑定节点。独立节点不受影响，内鬼规则仍优先。</div>
        <div className="rp-sub">点在册人数查看成员、核对原去向或退出反馈。退出后按仍有效的分组和节点默认地址下发。</div>
      </div>
      <div className="rp-toolbar">
        <Input.Search className="rp-search" allowClear placeholder="反馈组号、名称或入口" value={term} onChange={e=>setTerm(e.target.value)}/>
        <Button type="primary" icon={<PlusOutlined/>} onClick={()=>edit({action:'feedbackCreate',address:0})}>新建反馈组</Button>
      </div>
      <Table<Group> rowKey="id" size="middle" dataSource={rows} scroll={{x:700}}
        locale={{emptyText:term?'未找到匹配的反馈组':'暂无手动反馈组'}}
        pagination={{pageSize:12,hideOnSinglePage:true,showSizeChanger:false}}
        columns={[
          {title:'反馈组与入口',render:(_,g)=><div className="rp-wrap">
            <strong>{groupName(g)}</strong>
            <div><a className="rp-host" href={'#/server/manage?host='+encodeURIComponent(g.host)}>{g.host}</a></div>
            <HealthText value={g.health} port={g.check_port}/>
          </div>},
          {title:'在册',width:92,align:'right',render:(_,g)=>
            <button type="button" className="rp-textlink" onClick={()=>show(g)}>{count(g.total)} 人</button>},
          {title:'预计下发',width:104,align:'right',render:(_,g)=>
            <button type="button" className="rp-textlink" onClick={()=>show(g,'expected')}>{count(g.expected)} 人</button>},
          {title:<Tooltip title={receiptHint}>近 24 小时响应</Tooltip>,width:132,align:'right',render:(_,g)=>g.actual?
            <button type="button" className="rp-textlink" onClick={()=>show(g,'actual')}>{count(g.actual)} 人</button>:<span className="rp-sub">无记录</span>},
          {title:'操作',width:174,align:'right',fixed:'right',render:(_,g)=><div>
            <Button type="link" size="small" onClick={()=>show(g,'',true)}>加入成员</Button>
            {!!g.total && <Button type="link" size="small" onClick={()=>show(g)}>退出反馈</Button>}
            <div>
              <Button type="link" size="small" onClick={()=>edit({action:'host',address:0,group:g.id})}>换址</Button>
              <Button type="link" size="small" onClick={()=>edit({action:'rename',address:0,group:g.id,name:g.name})}>改名</Button>
              {g.total===0 && <Tooltip title={emptyGroupProblem(g,board)}><Button type="link" danger size="small" disabled={!!emptyGroupProblem(g,board)}
                onClick={()=>edit({action:'deleteEmpty',address:0,groups:[g.id]})}>删除</Button></Tooltip>}
            </div>
          </div>},
        ]}/>
      {!board.complete && <span className="rp-sub">近 24 小时响应记录不完整，未记录的用户可能仍在使用。</span>}
    </div>
  </Drawer>;
}

const tabs:[GroupTab,string][]=[['main','当前分组'],['attention','待处理'],['empty','预计为零'],['vacant','空组']];

export default function GroupBoard({path,active}:{path:string;active:boolean}) {
  const params=routeParams(path);
  const initial=numericSearch(params.get('investigation')||'');
  const [address,setAddress]=useState(numericSearch(params.get('address')||''));
  const [term,setTerm]=useState(initial?'#'+initial:'');
  const [tab,setTab]=useState<GroupTab>('main');
  const [selected,setSelected]=useState<number[]>([]);
  const [page,setPage]=useState(1);
  const [pageSize,setPageSize]=useState(20);
  const [detail,setDetail]=useState(initial);
  const [feedback,setFeedback]=useState<number|null>(params.has('feedback')?numericSearch(params.get('feedback')||''):null);
  const [bindings,setBindings]=useState(false);
  const [action,setAction]=useState<EditCommand>();
  const [viewer,setViewer]=useState<MemberView>();
  const [history,setHistory]=useState<'events'|'changes'|'migration'>();
  const [change,setChange]=useState(0);
  const result=useRouteQuery('board',{address,history:1,group:address?undefined:initial||undefined},active);
  const board=result.data;
  const scope=board?.scopes.find(s=>s.id===board.address);
  const groups=board?.groups||[];
  const q=term.trim();
  const id=numericSearch(q);
  const requested=multiGroupQuery(q);
  const requestedSet=new Set(requested);
  const origins=id?groups.filter(g=>matchingOrigins(g,id)):[];
  const linkedFeedback=q && !requested.length?board?.feedback?.filter(g=>matchesGroup(g,q))||[]:[];
  const relatedIDs=new Set([id,...origins.map(g=>g.id)]);
  const related=id?board?.changes.filter(c=>c.id===id||c.event===id||
    c.address===board.address&&!c.action.startsWith('insider')&&(relatedIDs.has(c.group)||c.source_groups?.some(g=>relatedIDs.has(g))))||[]:[];
  const current=groups.find(g=>g.id===detail);
  const visible=groups.filter(g=>requested.length ? requestedSet.has(g.id) : q?matchesGroup(g,q):tabFor(g,tab,board.events));
  const groupByID=new Map(groups.map(g=>[g.id,g]));
  const missing=requested.filter(value=>!groupByID.has(value));
  const emptySelection=selected.every(key=>groupByID.get(key)?.total===0);
  const selectedGroups=selected.map(key=>groupByID.get(key)).filter(Boolean);
  const mergeIssue=mergeProblem(selectedGroups);
  const clearNavigation=()=>{setSelected([]);setPage(1);};
  const resetOverlays=()=>{setAction(undefined);setViewer(undefined);setHistory(undefined);setChange(0);setDetail(0);setFeedback(null);setBindings(false);};
  const review=useReview((command,saved)=>{
    if(command.action==='mark')setAction(undefined);
    else if(command.address===0 && feedback!==null){
      setAction(undefined);setViewer(undefined);
      setFeedback(command.action==='deleteEmpty'?0:saved?.group || command.group || 0);
    }
    else {
      resetOverlays();
      if(saved?.group && (command.action==='stageCreate' || command.action==='create' && !command.users?.length)){
        setTerm('#'+saved.group);setPage(1);setDetail(saved.group);
      }
    }
    setSelected([]);result.refresh();
  });
  useEffect(()=>{if(!active){resetOverlays();setSelected([]);}},[active]);
  useEffect(()=>{
    if(detail && board?.feedback?.some(g=>g.id===detail)){
      setFeedback(detail);setDetail(0);setTerm('');
    }
  },[board,detail]);
  useEffect(()=>{if(page>Math.max(1,Math.ceil(visible.length/pageSize)) && board)setPage(1);},[board,page,pageSize,visible.length]);
  if(!active)return null;
  if(!board)return <Wait {...result}/>;
  const base={address:scope?.id};
  const deleteIssue=emptySelection && selectedGroups.map(g=>emptyGroupProblem(g,board)).find(Boolean);
  const edit:Edit=intent=>{
    if(intent.action!=='deleteEmpty'){setAction(intent);return;}
    if(intent.address===0){
      const feedbackRows=intent.groups?.map(id=>board.feedback?.find(g=>g.id===id));
      if(feedbackRows?.length && feedbackRows.every(g=>!!g && !emptyGroupProblem(g,board)))review.launch(intent,'全站反馈');
      return;
    }
    const rows=intent.groups?.map(id=>groupByID.get(id));
    if(!rows?.length || rows.some(g=>!g || emptyGroupProblem(g,board)))return;
    review.launch({...base,action:'deleteEmpty',groups:rows.map(g=>g.id)},scope.name);
  };
  const showMembers=(row:Group,filter:MemberFilter)=>setViewer({title:groupName(row),query:{...base,group:row.id,filter}});
  const showActual=(row:Group)=>setViewer({title:groupName(row)+' · 历史响应',query:{...base,group:row.id,filter:'actual'}});
  const eventCount=board.events.filter(relevantEvent).length;
  const unselect=()=>setSelected([]);
  const allActive=selectedGroups.every(g=>g.active);
  const selectable=(g:Group)=>!g.review_at && !g.temporary_host && (g.active || !emptyGroupProblem(g,board));
  const split=board.breakdown;
  const totals:[MemberFilter,string,number][]=[
    ...coverageRows(split),
    ['expected','分组下发',split?.expected??scope?.expected],
    ['default','走节点默认',split?.defaults??scope?.defaults],
    ['unknown','未能判定',split?.unknown??0],
    ['hidden','无可见节点',split?.hidden??0],
  ];
  const feedbackButton=<Button onClick={()=>setFeedback(0)}>全站反馈{board.feedback?.length?' · '+count(board.feedback.length):''}</Button>;
  const rates=[...new Set(board.nodes.filter(n=>n.address===scope?.id && !n.independent).map(nodeRate))];
  const rateHint=rates.length===1?rates[0]:rates.includes('未提供倍率')?'部分倍率未知':rates.length?'多倍率':'';
  const promotion=sitePromotion(board);
  const scopePromotion=scope?.promotion_paused?'paused':'inherit';
  return <div className="rp-board">
    {!scope?<Empty className="rp-wait" description="还没有可管理的节点范围">
      <Space wrap>
        <Button type="primary" href="#/server/manage?scopes=1">在节点管理中创建地址组</Button>
        {feedbackButton}
        <Button onClick={()=>setHistory('migration')}>切换核对</Button>
      </Space>
    </Empty>:<>
    <div className="rp-toolbar">
      <div className="rp-inline">
        {board.scopes.length===1 ? <h3>{scope.name}</h3> :
          <Select showSearch optionFilterProp="label" value={scope.id} className="rp-scope-select" aria-label="节点范围"
            onChange={n=>{setAddress(n);setTerm('');setTab('main');clearNavigation();resetOverlays();}}
            options={board.scopes.map(s=>({label:s.name,value:s.id}))}/>}
        <button type="button" className="rp-textlink rp-meta-link" onClick={()=>setBindings(true)}>
          {scope.nodes} 个节点{rateHint && ' · '+rateHint}
        </button>
        <Tooltip title="每个范围分别计算和管理，同一用户可同时属于多个范围。"><span className="rp-sub">各范围成员可重叠</span></Tooltip>
      </div>
      <div className="rp-inline rp-actions">
        {feedbackButton}
        <Button onClick={()=>setHistory('events')}>事件与恢复{eventCount>0?' · '+eventCount:''}</Button>
        <Dropdown trigger={['click']} menu={{items:[
          {key:'people',icon:<TeamOutlined/>,label:'查询与分配成员',onClick:()=>setViewer({title:scope.name+' · 分配成员',query:base})},
          {key:'changes',label:'近期操作记录',onClick:()=>setHistory('changes')},
          {key:'migration',label:'切换核对',onClick:()=>setHistory('migration')},
          {type:'divider'},
          {key:'policy',label:'范围设置',onClick:()=>edit({...base,action:'settings',target:scope.receive_group,enabled:scope.enabled})},
          {key:'promotion',label:'自动晋级设置',children:[
            {key:'promotionScope',label:'本范围 · '+promotionLabels[scopePromotion],onClick:()=>edit({...base,action:'promotion',policy:scopePromotion})},
            {key:'promotionSite',label:'全站 · '+promotionLabels[promotion],onClick:()=>edit({action:'promotion',address:0,policy:promotion})},
          ]},
          {key:'all',label:'全站自动处理 · '+(board.auto_enabled?'已开':'已关'),onClick:()=>edit({action:'automatic',enabled:board.auto_enabled})},
          {key:'scopes',label:<a href="#/server/manage?scopes=1">管理节点地址组</a>},
        ]}}>
          <Button aria-label="更多，查看切换核对、分组设置和操作记录">更多 <DownOutlined/></Button>
        </Dropdown>
        <Button type="primary" icon={<PlusOutlined/>} onClick={()=>edit({...base,action:'create'})}>新建分组</Button>
      </div>
    </div>
    {!scope.nodes && <Alert showIcon type="info" message="暂无绑定节点，成员和历史已保留。重新绑定前请核对接管范围。"
      action={<Button href={'#/server/manage?address='+scope.id}>管理绑定</Button>}/>}
    <div className="rp-summary" role="group" aria-label="本范围有效用户预计去向">
      {split && <button className="rp-textlink" type="button" onClick={()=>setViewer({title:scope.name+' · 有效订阅',query:{...base,valid:1}})}>
        有效订阅 <strong>{count(split.valid)}</strong> 人
      </button>}
      {totals.map(([filter,label,n])=>(n>0||filter==='default'||filter==='expected')&&
        <button className={'rp-textlink rp-summary-'+filter} key={filter} type="button"
          onClick={()=>setViewer({title:scope.name+' · '+label,query:{...base,filter}})}>
          {label} <strong>{count(n)}</strong> 人
        </button>)}
      {!board.complete && <span className="rp-sub">近 24 小时响应记录不完整</span>}
    </div>
    {board.issues.length>Number(!board.complete) && <details className="rp-issues">
      <summary>{count(board.issues.length)} 项提醒</summary>
      {board.issues.map((v,i)=><div key={i}>{v}</div>)}
    </details>}
    <div className="rp-toolbar rp-filters">
      <div className="rp-inline rp-filter-options" role="group" aria-label="分组状态">
        {tabs.map(([key,label])=><button type="button" key={key} aria-pressed={!q && key===tab}
          onClick={()=>{setTab(key);setTerm('');clearNavigation();}}>
          {label} <span>{count(groups.filter(g=>tabFor(g,key,board.events)).length)}</span>
        </button>)}
      </div>
      <div className="rp-inline">
        <Input.Search placeholder="组号（可多个）、名称或地址" allowClear className="rp-search"
          value={term} onChange={e=>{setTerm(e.target.value);clearNavigation();}}/>
        <Tooltip title="更新数据"><Button aria-label="更新数据" icon={<ReloadOutlined/>} onClick={()=>{setSelected([]);result.refresh();}}/></Tooltip>
      </div>
    </div>
    {!!q && <div className="rp-sub">在 {scope.name} 范围的当前与历史分组中搜索。结果不自动勾选。</div>}
    {linkedFeedback.length>0 && <div className="rp-inline">
      <span className="rp-sub">全站反馈另有匹配</span>
      {linkedFeedback.slice(0,3).map(g=><button type="button" className="rp-textlink rp-wrap" key={g.id} onClick={()=>setFeedback(g.id)}>{groupName(g)}</button>)}
      {linkedFeedback.length>3 && <Button size="small" type="link" onClick={()=>setFeedback(0)}>查看全部反馈组</Button>}
    </div>}
    {tab==='empty' && !q && <div className="rp-sub">预计无人收到入口的组中，只有在册成员为 0 的空组可删除。过期成员仍计入在册。</div>}
    {tab==='vacant' && !q && <div className="rp-sub">仅列出在册成员为 0 的分组，包含历史空组。可勾选多个组一起删除。</div>}
    {requested.length>0 && <div className="rp-inline">
      <strong>匹配 {count(visible.length)} / {count(requested.length)} 组</strong>
      <Button size="small" onClick={()=>setSelected(visible.filter(selectable).map(g=>g.id))}>
        选中全部可操作组
      </Button>
      {!!missing.length && <span className="rp-warning rp-wrap">本范围未找到 {missing.map(n=>'#'+n).join('、')}</span>}
    </div>}
    {selected.length>0 && <div className="rp-selection rp-inline">
      <strong>已选 {count(selected.length)} 组</strong>
      {allActive && <Button onClick={()=>edit({...base,action:'host',groups:selected})}>批量换址</Button>}
      {allActive && !emptySelection && selected.length>1 && <Tooltip title={mergeIssue}>
        <Button disabled={!!mergeIssue} onClick={()=>edit({...base,action:'merge',groups:selected})}>合并分组</Button>
      </Tooltip>}
      {emptySelection && <Button danger disabled={!!deleteIssue} onClick={()=>edit({...base,action:'deleteEmpty',groups:selected})}>删除空组</Button>}
      {emptySelection ? !!deleteIssue && <span className="rp-sub">{deleteIssue}</span> :
        selected.length>1 && !!mergeIssue && <span className="rp-sub">{mergeIssue}</span>}
      <Button type="link" onClick={unselect}>清空</Button>
    </div>}
    {id>0 && <h4>组号匹配</h4>}
    <Table<Group> rowKey="id" dataSource={visible} size="middle" scroll={{x:830}}
      rowSelection={{
        selectedRowKeys:selected,preserveSelectedRowKeys:true,onChange:keys=>setSelected(keys.map(Number)),
        getCheckboxProps:g=>({disabled:!selectable(g),'aria-label':'选择 '+groupName(g)}),
      }}
      pagination={{current:page,pageSize,showSizeChanger:true,hideOnSinglePage:visible.length<=20&&pageSize===20,
        pageSizeOptions:[20,50,100],onChange:(p,size)=>{setPage(p);setPageSize(size);}}}
      locale={{emptyText:<Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={q?'未找到匹配的组':tab==='main'?'暂无下发中的分组':'没有符合条件的分组'}>
        {tab==='main'&&!q && <Button onClick={()=>setViewer({title:scope.name+' · 分配成员',query:base})}>查找成员</Button>}
      </Empty>}}
      columns={[
        {title:'成员分组',width:'25%',render:(_,g)=><div>
          <button type="button" className="rp-textlink rp-group-name rp-wrap" onClick={()=>setDetail(g.id)}>
            <strong>{g.name||'未命名'}</strong> <span className="rp-sub">#{g.id}</span>
          </button>
          <div className="rp-sub">{memberKind(g)}{g.roster_frozen?' · 名单冻结':''}{g.policy!=='smart'?' · '+policyLabels[g.policy]:''}</div>
        </div>},
        {title:'当前入口',render:(_,g)=><div className="rp-wrap">
          <span className="rp-host">{g.host||'—'}</span>
          {g.temporary_host && <div className="rp-sub">常用　{g.normal_host}</div>}
        </div>},
        {title:<Tooltip title="按有效用户去重。点击查看名单及每人的节点去向。">预计下发</Tooltip>,width:116,align:'right',
          sorter:(a,b)=>a.expected-b.expected,render:(_,g)=>g.active?<div>
            <button type="button" className="rp-textlink" aria-label={'查看分组 #'+g.id+' 预计下发名单'}
              onClick={()=>showMembers(g,'expected')}><strong>{count(g.expected)}</strong> 人</button>
            {!!g.total && g.total!==g.expected && <div className="rp-sub">
              <button type="button" className="rp-textlink" onClick={()=>showMembers(g,'')}>在册 {count(g.total)}</button>
            </div>}
          </div>:'—'},
        {title:<Tooltip title={'近 24 小时按人去重，包含当前订阅失效或已转组的用户。'+receiptHint}>实际响应</Tooltip>,width:112,align:'right',
          sorter:(a,b)=>a.actual-b.actual,render:(_,g)=>g.actual>0?
            <button type="button" className="rp-textlink" onClick={()=>showActual(g)}>{count(g.actual)} 人</button>:
            <span className="rp-sub">无记录</span>},
        {title:'状态',width:155,render:(_,g)=><Status group={g} at={board.at}/>},
        {title:'操作',width:158,align:'right',fixed:'right',render:(_,g)=><Space size={0}>
          {g.active && !g.review_at && !g.temporary_host && <Button type="link" size="small" onClick={()=>edit({...base,action:'host',group:g.id})}>换址</Button>}
          <Button size="small" type="link" onClick={()=>setDetail(g.id)}>{g.review_at?'复核':'详情'}</Button>
          {g.total===0 && <Tooltip title={emptyGroupProblem(g,board)}>
            <Button size="small" type="link" danger disabled={!!emptyGroupProblem(g,board)} aria-label={'删除空组 #'+g.id}
              onClick={()=>edit({...base,action:'deleteEmpty',groups:[g.id]})}>删除</Button>
          </Tooltip>}
        </Space>},
      ]}/>
    {id>0 && <div className="rp-stack rp-search-history">
      <h4>原始来源与关联分组</h4>
      <div className="rp-inline">
        {origins.length===0 ? <span className="rp-sub">没有关联来源</span> : origins.map(g=>
          <Button key={g.id} onClick={()=>setDetail(g.id)}>{groupName(g)}</Button>)}
      </div>
      <h4>历史事件</h4><ChangeList rows={related} open={setChange} label="近期记录中未找到关联事件"/>
    </div>}
    <div className="rp-board-bottom">
      <span>{board.snapshot?'数据截至':'计算时间'}　{time(board.snapshot||board.at)} · 最近已知客户端 · 响应近 24 小时{!board.complete&&'（记录不完整）'}</span>
      <span>{board.snapshot?'自动处理已暂停':!board.auto_enabled?'全站自动处理已暂停':!scope.enabled?'本范围自动处理已暂停':'本范围按组策略处理'+(scope.promotion_paused||board.promotion_paused?' · 自动晋级暂停':board.promotion_observation_only?' · 仅未冻结的普通观察组可晋级':'')}</span>
    </div>
    {current && <GroupDetails group={current} board={board} edit={edit} members={setViewer} openChange={setChange} close={()=>setDetail(0)}/>}
    </>}
    {bindings && scope && <ScopeNodes board={board} close={()=>setBindings(false)}/>}
    {feedback!==null && <FeedbackGroups initial={feedback} board={board} edit={edit} members={setViewer} close={()=>setFeedback(null)}/>}
    {viewer && <MembersDrawer board={board} view={viewer} close={()=>setViewer(undefined)} edit={edit}/>}
    {history==='migration' && <Migration board={board} close={()=>setHistory(undefined)}/>}
    {history && history!=='migration' && <HistoryDrawer board={board} eventsOnly={history==='events'} close={()=>setHistory(undefined)} open={setChange}/>}
    {change>0 && <ChangeDrawer id={change} board={board} locate={(address,group,keepEvent)=>{
      resetOverlays();clearNavigation();
      if(address===0 && group){setFeedback(group);return;}
      setAddress(address);setTab('main');setTerm('');setDetail(group);
      if(keepEvent)setChange(change);
    }} edit={edit} close={()=>setChange(0)}/>}
    {action && <GroupEditor intent={action} board={board} review={review.launch} close={()=>setAction(undefined)}/>}
    {review.dialog}
  </div>;
}
