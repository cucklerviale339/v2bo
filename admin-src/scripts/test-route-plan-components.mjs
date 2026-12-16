import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import {createRequire} from 'node:module';
import {webcrypto} from 'node:crypto';
import {test} from 'node:test';
import {runInNewContext} from 'node:vm';
import ts from 'typescript';

const require=createRequire(import.meta.url);
async function component(name,stubs={}) {
  const source=await readFile(new URL('../src/pages/route-plan/'+name,import.meta.url),'utf8');
  const js=ts.transpileModule(source,{
    compilerOptions:{target:ts.ScriptTarget.ES2020,module:ts.ModuleKind.CommonJS,jsx:ts.JsxEmit.ReactJSX},
  }).outputText;
  const exports={};
  runInNewContext(js,{exports,require:spec=>{
    if(spec in stubs)return stubs[spec];
    if(['react','react/jsx-runtime','antd','@ant-design/icons'].includes(spec))return require(spec);
    if(spec.endsWith('.css'))return {};
    throw Error('Missing fixture for '+spec);
  },crypto:webcrypto,AbortController,URL,URLSearchParams,Error,console});
  return exports;
}
const model=await component('model.ts');
const plain=value=>JSON.parse(JSON.stringify(value));
const sample={
  action:'move',address:2,users:[7,9],target:8,
};
const preview={
  revision:'a'.repeat(64),action:'move',committed:false,id:0,total:2,changed:1,same:1,later:0,
  conflicts:0,skipped:0,items:[{user:7,bucket:'changed'},{user:9,bucket:'same'}],warnings:[],blocked:[],
};
test('route command transport uses a review first, preserves a duplicate attempt and checks the committed response',async()=>{
  const calls=[];
  const api={apiJsonPost:async(path,body)=>{
    calls.push({path,body});
    return {data:body.mode==='preview'?preview:{...preview,id:42,committed:true}};
  }};
  const client=await component('data.tsx',{'./model':model,'../../lib/api':api});
  const p=await client.sendCommand(sample);
  const request=client.requestID();
  assert.match(request,/^[a-zA-Z0-9_-]{12,80}$/);
  const confirmation={revision:p.revision,request};
  const submitted=await client.sendCommand(sample,confirmation);
  await client.sendCommand(sample,confirmation);
  assert.equal(submitted.id,42);
  assert.equal(submitted.committed,true);
  assert.equal(calls[0].path,'/server/routePlan/command');
  assert.deepEqual(plain(calls[0].body),{...sample,mode:'preview'});
  assert.deepEqual(plain(calls[1].body),{...sample,mode:'apply',...confirmation});
  assert.deepEqual(plain(calls[1]),plain(calls[2]));
  api.apiJsonPost=async()=>({data:preview});
  await assert.rejects(client.sendCommand(sample,confirmation),/提交结果未确认/);
});

test('members and board reject malformed data and never proceed in legacy mode',async()=>{
  let response;
  const calls=[];
  const api={apiGet:async(path,query,options)=>{calls.push({path,query,options});return response;}};
  const client=await component('data.tsx',{'./model':model,'../../lib/api':api});
  response={data:{enabled:false}};
  await assert.rejects(client.readRoute('board',{}),/分配方式已经变化/);
  response={data:{total:'N/A'}};
  await assert.rejects(client.readRoute('members',{address:4}),/成员数量读取异常/);
  response={data:{total:2,ids:[4,7]}};
  const controller=new AbortController();
  const result=await client.readRoute('members',{address:4,filter:'default',all:1},controller.signal);
  assert.deepEqual(result.ids,[4,7]);
  assert.deepEqual(plain(result.items),[]);
  const last=calls[calls.length-1];
  assert.equal(last.options.signal,controller.signal);
  assert.equal(last.options.cache,'no-store');
  assert.deepEqual(last.query,{address:4,filter:'default',all:1});
});

// Controlled hooks keep requests independently resolvable so ordering can be
// exercised without a browser, a running admin account, or any network access.
function hooks(){
  const slots=[];
  let cursor=0;
  const react={...require('react'),
    useState(initial) {
      const i=cursor++;
      if(!slots[i])slots[i]={value:initial};
      return [slots[i].value,v=>{slots[i].value=typeof v==='function'?v(slots[i].value):v;}];
    },
    useRef(initial){
      const i=cursor++;
      return slots[i]||= {current:initial};
    },
    useCallback(fn){return fn;},
    useMemo(fn){return fn();},
    useEffect(fn,deps){
      const i=cursor++;
      const key=JSON.stringify(deps);
      if(slots[i]?.key===key)return;
      slots[i]?.unmount?.();
      slots[i]={key,unmount:fn()};
    },
  };
  return {react,render(fn){cursor=0;return fn();},unmount(){for(const slot of slots)slot?.unmount?.();}};
}

test('switching address scope clears old names immediately and cancels out-of-order responses',async()=>{
  const h=hooks();
  const calls=[];
  const api={apiGet:(path,query,options)=>new Promise(resolve=>calls.push({query,options,resolve}))};
  const client=await component('data.tsx',{react:h.react,'./model':model,'../../lib/api':api});
  const render=address=>h.render(()=>client.useRouteQuery('members',{address}));
  const tick=()=>new Promise(resolve=>setImmediate(resolve));
  assert.equal(render(1).loading,true);
  assert.equal(render(2).data,undefined);
  assert.equal(calls[0].options.signal.aborted,true);
  calls[1].resolve({data:{total:1,items:[{id:42}]}});
  await tick();
  assert.equal(render(2).data.items[0].id,42);
  calls[0].resolve({data:{total:1,items:[{id:24}]}});
  await tick();
  assert.equal(render(2).data.items[0].id,42);
  assert.equal(render(3).data,undefined);
  h.unmount();
  assert.equal(calls[2].options.signal.aborted,true);
});

test('carrier setup is loaded on demand and sends exactly one reviewed probe change including a clear',async()=>{
  const h=hooks();
  const antd=require('antd');
  const active=[];
  const calls=[];
  const data={carriers:[{id:4,name:'测试探针',carrier:'移动'}]};
  const client={useRouteQuery:(endpoint,query,enabled)=>{
    active.push(enabled);
    assert.equal(endpoint,'board');
    return {data:enabled?data:undefined,refresh:()=>{}};
  }};
  const ui=await component('CarrierSettings.tsx',{react:h.react,'./model':model,'./data':client,
    './Review':{useReview:()=>({launch:(...args)=>calls.push(args)})}});
  const children=(value)=>Array.isArray(value)?value.flatMap(children):
    value&&typeof value==='object'?[value,...children(value.props?.children)]:[];
  const draw=()=>children(h.render(()=>ui.default()));
  const closed=draw();
  assert.equal(closed.some(n=>n.type===antd.Table),false);
  closed.find(n=>n.type===antd.Button).props.onClick();
  const table=draw().find(n=>n.type===antd.Table);
  const select=table.props.columns[1].render(null,data.carriers[0]);
  assert.deepEqual(active,[false,true]);
  assert.equal(select.props.value,'移动');
  assert.deepEqual(plain(select.props.options.map(i=>i.value)),['电信','联通','移动','其他','']);
  select.props.onChange('移动');
  assert.equal(calls.length,0);
  select.props.onChange('');
  assert.equal(calls.length,1);
  assert.deepEqual(plain(calls[0][0]),{action:'carrier',target:4,name:''});
  assert.match(calls[0][1],/移动.*未设置/);
  assert.equal(data.carriers[0].carrier,'移动');
});

test('two rapid launch attempts cannot replace the first command under an existing review',async()=>{
  const h=hooks();
  const ui=await component('Review.tsx',{react:h.react,'./model':model,'./data':{}});
  const state=()=>h.render(()=>ui.useReview());
  const initial=state();
  initial.launch(sample,'第一个');
  initial.launch({...sample,target:9},'第二个');
  assert.equal(state().dialog.props.command.target,8);
  assert.equal(state().dialog.props.description,'第一个');
});

test('group editor freezes chosen members, splits out merge target and does not close before commit',async()=>{
  const h=hooks();
  const antd=require('antd');
  const values={target:8,host:'  example.org ',note:' ok '};
  const form={validateFields:async()=>values};
  const Form=Object.assign(function Form(){},{Item:antd.Form.Item,useForm:()=>[form],useWatch:key=>values[key]});
  const ui=await component('GroupEditor.tsx',{react:h.react,antd:{...antd,Form},'./model':model});
  const groups=[7,8,9].map(id=>({id,active:true,name:'组 '+id,address:2,total:20,host:'host-'+id}));
  const intent={action:'merge',address:2,groups:[7,8,9],description:'核对合并'};
  const board={groups,scopes:[{id:2,name:'A'}]};
  const captures=[];
  let closed=false;
  const modal=h.render(()=>ui.default({
    intent,board,review:(...args)=>captures.push(args),close:()=>{closed=true;},
  }));
  await modal.props.onOk();
  assert.equal(captures.length,1);
  const [draft,description,done]=captures[0];
  assert.deepEqual(plain(draft),{action:'merge',address:2,groups:[7,9],target:8,host:'example.org',note:'ok'});
  assert.match(description,/核对合并/);
  assert.match(description,/#8/);
  assert.equal(closed,false);
  done();
  assert.equal(closed,true);
  assert.deepEqual(intent.groups,[7,8,9]);
});

test('manual transfer from unrestricted search needs separate consent before changing another group',async()=>{
  const h=hooks();
  const antd=require('antd');
  const Form=Object.assign(function Form(){},{Item:antd.Form.Item,
    useForm:()=>[{validateFields:async()=>({target:8})}],useWatch:()=>undefined});
  const ui=await component('GroupEditor.tsx',{react:h.react,antd:{...antd,Form},'./model':model});
  let count=0;
  const props={intent:{...sample,checkTransfer:true},board:{groups:[],scopes:[]},review:()=>count++,close:()=>{}};
  const modal=h.render(()=>ui.default(props));
  await modal.props.onOk();
  assert.equal(count,0);
});

const childrenOf=value=>Array.isArray(value)?value.flatMap(childrenOf):
  value?.props?[value,...childrenOf(value.props.children)]:[];
const byType=(value,type)=>childrenOf(value).find(node=>node.type===type);
const labelOf=value=>Array.isArray(value)?value.map(labelOf).join(''):
  typeof value==='string'||typeof value==='number'?String(value):value?.props?labelOf(value.props.children):'';
const button=(value,label)=>childrenOf(value).find(node=>
  (node.type===require('antd').Button||node.type==='button') && labelOf(node).includes(label));

test('an early block cannot be mistaken for a completed preview affecting zero users',async()=>{
  for(const ready of [false,true]){
    const h=hooks();
    const zero={...preview,action:'host',total:0,changed:0,same:0,items:[],
      blocked:ready?[]:['入口健康未知，需要人工核实并填写原因'],revision:ready?preview.revision:''};
    const ui=await component('Review.tsx',{react:h.react,'./model':model,'./data':{sendCommand:async()=>zero}});
    const draw=()=>h.render(()=>{
      const review=ui.useReview();
      if(!review.dialog){review.launch({action:'host',group:17,host:'target.example'});return null;}
      return review.dialog.type(review.dialog.props);
    });
    draw();draw();
    await new Promise(resolve=>setImmediate(resolve));
    const modal=draw();
    assert.equal(!!byType(modal,ui.Impacts),ready);
    assert.equal(labelOf(modal.props.footer).includes('核对对象 0 人'),ready);
    assert.equal(labelOf(modal.props.footer).includes('尚未计算影响人数'),!ready);
    assert.equal(button(modal.props.footer,'确认提交').props.disabled,!ready);
    h.unmount();
  }
});

test('migration copy follows all filtered rows and source-only lists stay separate from the change table',async()=>{
  const h=hooks(), listHooks=hooks(), copies=[];
  const ids=Array.from({length:41},(_,i)=>i+1);
  const report={epoch:6,effective:{source_only:41,source_only_ids:ids,unknown:1,unknown_ids:[3],
    differences:[{user:90,old_group:11,reason:'换址'},{user:81,old_group:11,reason:'换址'},
      {user:90,old_group:11,reason:'换址'},{user:74,old_group:13,reason:'换址'}]}};
  const antd=require('antd');
  const ui=await component('Migration.tsx',{react:h.react,'./model':model,
    './migrationModel':await component('migrationModel.ts'),'./Members':{UserRouteDrawer:'UserRouteDrawer'},
    './data':{useRouteQuery:()=>({data:report})},'../../lib/clipboard':{copyText:async text=>copies.push(text)},
    antd:{...antd,message:{success:()=>{},error:()=>assert.fail('copy failed')}}});
  const panel=ui.default({board:{nodes:[],scopes:[]},close:()=>{}}).props.children;
  const render=()=>h.render(()=>panel.type(panel.props));
  byType(render(),antd.Input.Search).props.onChange({target:{value:'#11'}});
  await button(render(),'复制筛选的用户 ID').props.onClick();
  assert.deepEqual(copies,['81\n90']);
  const list=childrenOf(render()).find(el=>el.props.title==='只改来源');
  const draw=props=>listHooks.render(()=>list.type(props));
  const previous=h.react.useState;
  h.react.useState=listHooks.react.useState;
  try {
    assert.ok(!button(draw(list.props),'#41'));
    byType(draw(list.props),antd.Pagination).props.onChange(2);
    const second=draw(list.props);
    button(second,'#41').props.onClick();
    await button(second,'复制此名单 ID').props.onClick();
    assert.equal(copies[1],ids.join('\n'));
    assert.equal(button(draw({...list.props,ids:undefined}),'复制此名单 ID'),undefined);
    assert.equal(button(draw({...list.props,ids:[...ids.slice(0,40),1]}),'复制此名单 ID'),undefined);
  } finally {
    h.react.useState=previous;
  }
  assert.equal(byType(render(),'UserRouteDrawer').props.id,41);
  byType(render(),antd.Input.Search).props.onChange({target:{value:'not-found'}});
  assert.equal(button(render(),'复制筛选的用户 ID').props.disabled,true);
});

const scopeGroup={
  id:7,name:'原始组',address:2,host:'a.example.org',normal_host:'a.example.org',
  active:true,expected:0,total:40,review_at:11,role:'ordinary',policy:'smart',health:'unknown',
};
const scopeBoard={
  address:2,scopes:[{id:2,name:'测试组'}],groups:[scopeGroup,{...scopeGroup,id:8,review_at:0}],
  changes:[],events:[],references:[],nodes:[],issues:[],snapshot:42,at:55,
};

const feedbackGroup={...scopeGroup,id:520,address:0,name:'线路反馈',review_at:0,role:'feedback',policy:'fixed',total:13,actual:8};
const r4Board={...scopeBoard,feedback:[feedbackGroup],nodes:[
  {key:'node-12',name:'CN2',address:2,rate:'5',visible:true},
  {key:'node-44',name:'独立',address:0,rate:'1',independent:true},
],promotion_observation_only:true,scopes:[{id:2,name:'X5',nodes:1,enabled:true,promotion_paused:true}]};

test('all-site feedback selection requires an explicit flag on zero and rejects accidental ordinary requests',async()=>{
  const calls=[];
  const api={apiJsonPost:async(path,body)=>{
    calls.push({path,body});
    return {data:{ids:[12],assigned:1,missing:[]}};
  }};
  const client=await component('data.tsx',{'./model':model,'../../lib/api':api});
  await assert.rejects(client.readSelection(0,true,['12']),/节点范围/);
  await assert.rejects(client.readSelection(2,true,['12'],true),/节点范围/);
  const result=await client.readSelection(0,true,['12'],true);
  assert.equal(result.assigned,1);
  assert.deepEqual(plain(calls),[{path:'/server/routePlan/selection',body:{address:0,valid:true,items:['12'],feedback:true}}]);
});

async function boardFixture(board,path='/dns-failover?tab=groups'){
  const h=hooks(),react={...h.react},reviews=[];
  let committed;
  const MembersView=()=>null,Editor=()=>null;
  const ui=await component('GroupBoard.tsx',{
    react,'./model':model,'./data':{useRouteQuery:()=>({data:board,refresh:()=>{}})},
    './Members':{default:MembersView},'./Review':{useReview:fn=>{committed=fn;return {launch:(...args)=>reviews.push(args)};}},
    './GroupEditor':{default:Editor},'./Migration':{default:()=>null},'./History':{ChangeList:()=>null},
  });
  const render=()=>h.render(()=>ui.default({path,active:true}));
  const feedback=()=>{
    const child=childrenOf(render()).find(node=>node.type?.name==='FeedbackGroups');
    const local=hooks();
    Object.assign(react,local.react);
    try{return local.render(()=>child.type(child.props));}finally{Object.assign(react,h.react);}
  };
  return {render,feedback,reviews,MembersView,Editor,commit:(command,result)=>committed(command,result)};
}

test('scope counts open separate winning-action rosters while old boards retain combined coverage',async()=>{
  const breakdown={valid:1584,covered:34,feedback_covered:11,expected:1521,defaults:24,unknown:5,hidden:0};
  for(const [filter,title,n] of [['insider','内鬼覆盖',23],['feedback','反馈覆盖',11]]) {
    const f=await boardFixture({...r4Board,breakdown});
    f.render();
    const total=button(f.render(),title);
    assert.ok(total);
    assert.ok(labelOf(total).includes(String(n)));
    total.props.onClick();
    assert.deepEqual(plain(byType(f.render(),f.MembersView).props.view.query),{address:2,filter});
  }
  assert.deepEqual(plain(model.coverageRows({covered:12})),[['covered','全局覆盖',12]]);
  assert.equal(model.coverageRows(breakdown).reduce((n,row)=>n+row[2],0),34);
});

test('conditional defaults appear in the group filter and the default listing warns about retained memberships',async()=>{
  const antd=require('antd');
  const board={...r4Board,groups:[{...scopeGroup,id:8,review_at:0,defaults:3,covered:2,feedback_covered:1}]};
  for(const group of [8,undefined]){
    const h=hooks(),actions=[];
    const ui=await component('Members.tsx',{react:h.react,'./model':model,
      './data':{useRouteQuery:()=>({data:{items:[{id:7,conditional:true}],total:1}})}});
    const view={query:{address:2,group,filter:'default'}};
    const render=()=>h.render(()=>ui.default({view,board,edit:c=>actions.push(c),close:()=>{}}));
    assert.match(labelOf(render()),/转组保留节点条件/);
    if(group){
      const status=childrenOf(render()).find(n=>n.props?.['aria-label']==='成员状态');
      const options=status.props.options.map(o=>o.value);
      for(const key of ['default','feedback','insider'])assert.ok(options.includes(key));
      assert.ok(!options.includes('covered'));
    } else {
      byType(render(),antd.Table).props.rowSelection.onChange([7]);
      button(render().props.footer,'新建并加入').props.onClick();
      assert.equal(actions[0].checkTransfer,true);
    }
  }
});

test('one board opens the feedback drawer from a direct or historical link even without ordinary scopes',async()=>{
  const antd=require('antd');
  const empty={...feedbackGroup,id:521,total:0};
  for(const query of ['feedback=520','investigation=520']){
    const f=await boardFixture({...r4Board,feedback:[feedbackGroup,empty]},'/dns-failover?tab=groups&'+query);
    f.render();
    const table=byType(f.feedback(),antd.Table).props;
    assert.deepEqual(plain(table.dataSource.map(g=>g.id)),[520]);
    const act=table.columns.at(-1).render(null,feedbackGroup);
    assert.equal(button(act,'删除'),undefined);
    assert.equal(button(act,'拆分'),undefined);
    button(act,'加入成员').props.onClick();
    const view=byType(f.render(),f.MembersView).props.view;
    assert.deepEqual(plain(view.query),{address:0});
    assert.deepEqual(plain(view.feedback),{action:'feedbackAdd',group:520});
    byType(f.render(),f.MembersView).props.close();
    button(act,'退出反馈').props.onClick();
    assert.deepEqual(plain(byType(f.render(),f.MembersView).props.view.query),{address:0,group:520,filter:''});
    const expected=table.columns.find(c=>c.title==='预计下发').render(null,feedbackGroup);
    button(expected,'0 人').props.onClick();
    assert.equal(byType(f.render(),f.MembersView).props.view.query.filter,'expected');
    byType(f.render(),f.MembersView).props.close();
    button(act,'换址').props.onClick();
    assert.deepEqual(plain(byType(f.render(),f.Editor).props.intent),{action:'host',address:0,group:520});
  }
  const lookup=await boardFixture(r4Board);
  byType(lookup.render(),antd.Input.Search).props.onChange({target:{value:'#520'}});
  button(lookup.render(),'#520 线路反馈').props.onClick();
  assert.deepEqual(plain(byType(lookup.feedback(),antd.Table).props.dataSource.map(g=>g.id)),[520]);
  const f=await boardFixture({...r4Board,address:0,groups:[],scopes:[],feedback:[empty]});
  button(f.render(),'全站反馈').props.onClick();
  const table=byType(f.feedback(),antd.Table).props;
  button(table.columns.at(-1).render(null,empty),'删除').props.onClick();
  assert.deepEqual(plain(f.reviews[0][0]),{action:'deleteEmpty',address:0,groups:[521]});
  button(f.feedback(),'新建反馈组').props.onClick();
  assert.deepEqual(plain(byType(f.render(),f.Editor).props.intent),{action:'feedbackCreate',address:0});
});

test('a newly created empty stage or feedback group opens at its confirmed ID even when hidden from the ordinary list',async()=>{
  const antd=require('antd');
  const board={...r4Board,groups:[...r4Board.groups,{...r4Board.groups[1],role:'stable',id:92,total:0}],
    feedback:[feedbackGroup,{...feedbackGroup,id:613,total:0}]};
  const f=await boardFixture(board);
  f.render();
  f.commit({action:'stageCreate',address:2},{group:92});
  const drawer=childrenOf(f.render()).find(i=>i.type?.name==='GroupDetails');
  assert.equal(drawer.props.group.id,92);
  drawer.props.close();
  button(f.render(),'全站反馈').props.onClick();
  f.render();
  f.commit({action:'feedbackCreate',address:0},{group:613});
  assert.deepEqual(plain(byType(f.feedback(),antd.Table).props.dataSource.map(g=>g.id)),[613]);
});

test('scope bindings show configured rates, and site and scope promotion controls open independent intents',async()=>{
  const f=await boardFixture(r4Board),antd=require('antd');
  const control=button(f.render(),'个节点');
  assert.match(labelOf(control),/5×/);
  control.props.onClick();
  const child=childrenOf(f.render()).find(node=>node.type?.name==='ScopeNodes');
  assert.deepEqual(plain(byType(child.type(child.props),antd.Table).props.dataSource.map(n=>n.key)),['node-12']);
  child.props.close();
  const menu=byType(f.render(),antd.Dropdown).props.menu.items.find(v=>v.key==='promotion');
  assert.match(menu.children[0].label,/本范围.*暂停/);
  assert.match(menu.children[1].label,/全站.*普通观察组/);
  for(const [i,expected] of [[0,{action:'promotion',address:2,policy:'paused'}],[1,{action:'promotion',address:0,policy:'observation'}]]){
    menu.children[i].onClick();
    const editor=byType(f.render(),f.Editor);
    assert.deepEqual(plain(editor.props.intent),expected);
    editor.props.close();
  }
});

test('feedback search and exit accept only feedback commands and keep historical responses read-only',async()=>{
  const antd=require('antd');
  for(const adding of [true,false]){
    const h=hooks(),edits=[],reads=[];
    const data={useRouteQuery:(_,query,enabled)=>{
      reads.push({query,enabled});
      return {data:{items:[{id:17,valid:true}],total:1}};
    }};
    const ui=await component('Members.tsx',{react:h.react,'./model':model,'./data':data});
    const action=adding?'feedbackAdd':'feedbackRemove';
    const view={title:'手动反馈',query:adding?{address:0}:{address:0,group:520},feedback:{action,group:520}};
    const render=()=>h.render(()=>ui.default({view,board:r4Board,edit:c=>edits.push(c),close:()=>{}}));
    const before=render();
    if(adding){
      assert.ok(button(before,'粘贴名单'));
      assert.equal(button(before,'跨页选中'),undefined);
      assert.equal(reads.at(-1).enabled,false);
      const search=byType(before,antd.Input.Search).props;
      search.onChange({target:{value:'user@example.org'}});
      search.onSearch('user@example.org');
    }else{
      assert.equal(button(before,'粘贴名单'),undefined);
      assert.equal(reads.at(-1).query.group,520);
    }
    const table=byType(render(),antd.Table).props;
    assert.equal(reads.at(-1).query.address,0);
    if(adding)assert.equal(reads.at(-1).query.q,'user@example.org');
    table.rowSelection.onChange([17]);
    const footer=render().props.footer;
    assert.doesNotMatch(labelOf(footer),/拆分|解除分配|调整阶段|转移成员/);
    button(footer,adding?'加入反馈组':'退出反馈组').props.onClick();
    assert.deepEqual(plain(edits),[{action,group:520,address:0,users:[17]}]);
    if(!adding){
      byType(render(),antd.Select).props.onChange('actual');
      assert.ok(!render().props.footer);
      assert.equal(byType(render(),antd.Table).props.rowSelection,undefined);
    }
  }
});

async function editorFixture(intent,values={},board=r4Board){
  const h=hooks(),antd=require('antd'),reviews=[];
  const Form=Object.assign(function Form(){},{Item:antd.Form.Item,
    useForm:()=>[{validateFields:async()=>values}],useWatch:key=>values[key]});
  const ui=await component('GroupEditor.tsx',{react:h.react,antd:{...antd,Form},'./model':model});
  const render=()=>h.render(()=>ui.default({intent,board,review:(...args)=>reviews.push(args),close:()=>{}}));
  const item=name=>childrenOf(render()).find(i=>i.type===Form.Item && i.props.name===name);
  return {render,item,reviews};
}

test('separate stage transfers carry a scoped source, an eligible destination and a reason through review',async()=>{
  const h=hooks(),antd=require('antd'),actions=[];
  const ordinary=r4Board.groups[1];
  const board={...r4Board,groups:[ordinary,{...ordinary,id:92,role:'stable'},{...ordinary,id:474,role:'whitelist'},
    {...ordinary,id:52,role:'stable',address:3},{...ordinary,id:99,role:'stable',review_at:4}]};
  const ui=await component('Members.tsx',{react:h.react,'./model':model,
    './data':{useRouteQuery:()=>({data:{items:[{id:7}],total:1}})}});
  const draw=()=>h.render(()=>ui.default({view:{query:{address:2,group:8}},board,edit:c=>actions.push(c),close:()=>{}}));
  byType(draw(),antd.Table).props.rowSelection.onChange([7]);
  button(draw().props.footer,'调整阶段').props.onClick();
  assert.deepEqual(plain(actions),[{address:2,group:8,action:'stageMove',users:[7]}]);
  const values={note:' ',target:474};
  const f=await editorFixture(actions[0],values,board);
  const targets=byType(f.item('target'),antd.Select).props.options;
  assert.deepEqual(plain(targets.map(t=>t.value)),[92,474]);
  assert.match(targets[1].label,/老实人组/);
  assert.ok(f.item('note').props.rules[0].required);
  await f.render().props.onOk();
  assert.equal(f.reviews.length,0);
  values.note='人工核对';
  values.target=52;
  await f.render().props.onOk();
  assert.equal(f.reviews.length,0);
  values.target=474;
  await f.render().props.onOk();
  assert.deepEqual(plain(f.reviews[0][0]),{address:2,group:8,action:'stageMove',users:[7],note:'人工核对',target:474});
});

test('new stage rosters start empty and never pass a manual policy or an implicit member transfer',async()=>{
  const antd=require('antd');
  const values={name:'  阶段 A ',host:'a.example.org',policy:'fixed',note:''};
  const f=await editorFixture({action:'create',address:2},values);
  const select=byType(f.render(),antd.Select);
  assert.deepEqual(plain(select.props.options.map(o=>o.value)),['ordinary','stable','whitelist']);
  assert.ok(f.item('policy'));
  select.props.onChange('stable');
  assert.ok(!f.item('policy'));
  assert.ok(f.item('note').props.rules[0].required);
  await f.render().props.onOk();
  assert.equal(f.reviews.length,0);
  values.note='引入稳定阶段';
  await f.render().props.onOk();
  assert.deepEqual(plain(f.reviews[0][0]),{action:'stageCreate',address:2,policy:'stable',note:'引入稳定阶段',
    name:'阶段 A',host:'a.example.org'});
  const batch=await editorFixture({action:'create',address:2,users:[2]},values);
  assert.doesNotMatch(labelOf(batch.render()),/先创建空组/);
  assert.equal(childrenOf(batch.render()).find(i=>i.props.label==='分组阶段'),undefined);
  const feedback=await editorFixture({action:'feedbackCreate',address:0},{name:'反馈',host:'f.example.org'});
  assert.ok(!feedback.item('policy'));
  await feedback.render().props.onOk();
  assert.deepEqual(plain(feedback.reviews[0][0]),{action:'feedbackCreate',address:0,name:'反馈',host:'f.example.org'});
});

test('promotion policies do not grant a scope the power to relax site restrictions',async()=>{
  const antd=require('antd');
  for(const [address,choices,next,invalid] of [[0,['observation','all','paused'],'paused','inherit'],[2,['inherit','paused'],'inherit','all']]){
    const values={policy:invalid};
    const f=await editorFixture({action:'promotion',address,policy:address?'paused':'observation'},values);
    assert.deepEqual(plain(byType(f.item('policy'),antd.Select).props.options.map(o=>o.value)),choices);
    assert.equal(f.item('enabled'),undefined);
    await f.render().props.onOk();
    assert.equal(f.reviews.length,0);
    values.policy=next;
    await f.render().props.onOk();
    assert.deepEqual(plain(f.reviews[0][0]),{action:'promotion',address,policy:next});
    assert.match(f.reviews[0][1],address?/跟随全站/:/暂停自动晋级/);
  }
});

test('an individual shows actual override, feedback after ignoring insiders, and the original scoped destination',async()=>{
  const h=hooks();
  const row={id:7,valid:true,feedback_group:520,routes:[{source:'insider',rule:3,host:'i.example'}],
    under_routes:[{source:'feedback',group:520,host:'f.example'}],base_routes:[{source:'group',group:482,host:'b.example'}]};
  const ui=await component('Members.tsx',{react:h.react,'./model':model,
    './data':{useRouteQuery:()=>({data:{items:[row]}})}});
  const render=()=>h.render(()=>ui.UserRouteDrawer({id:7,scopes:[],nodes:[],close:()=>{}}));
  const screen=render();
  assert.match(labelOf(screen),/全站反馈组 #520.*忽略全部内鬼规则.*忽略内鬼规则和反馈/);
  const decisions=childrenOf(screen).filter(i=>i.type?.name==='DecisionList');
  assert.deepEqual(decisions.map(i=>i.props.routes[0].host),['i.example','f.example','b.example']);
  assert.equal(byType(decisions[1].type(decisions[1].props),'a').props.href,'#/dns-failover?tab=groups&feedback=520');
  row.routes=row.under_routes;
  assert.match(labelOf(render()),/退出反馈后的下层去向/);
  assert.doesNotMatch(labelOf(render()),/忽略全部内鬼规则/);
});

test('a feedback-release migration review distinguishes downloadable accounts, stage transfers and old guards',async()=>{
  const h=hooks(),antd=require('antd');
  const report={epoch:7,effective:{changed:0},feedback_release:{changed:0,members:13},stage_entries:2,
    feedback_groups:1,feedback_members:13,independent_guards:3,promotion_observation_only:true,
    scope_groups:[{group:520,address:0,role:'feedback',roster_frozen:true,users:13},
      {group:92,address:2,role:'stable',stage_entry:true,users:18}]};
  const ui=await component('Migration.tsx',{react:h.react,'./model':model,
    './migrationModel':await component('migrationModel.ts'),'./Members':{UserRouteDrawer:'UserRouteDrawer'},
    './data':{useRouteQuery:()=>({data:report})},'../../lib/clipboard':{copyText:async()=>{}}});
  const panel=ui.default({board:r4Board,close:()=>{}}).props.children;
  const render=()=>h.render(()=>panel.type(panel.props));
  button(render(),'退出反馈后').props.onClick();
  assert.match(labelOf(render()),/下载资格.*核对 13 人/);
  const child=childrenOf(render()).find(i=>i.type?.name==='GroupTransfers');
  const details=child.type(child.props);
  assert.match(labelOf(details),/全站反馈 13 人.*旧内鬼规则 3 条.*普通观察组/);
  const table=byType(details,antd.Table).props;
  assert.equal(table.columns[0].render(null,report.scope_groups[0]).props.href,'#/dns-failover?tab=groups&feedback=520');
  assert.equal(table.columns[3].render(null,report.scope_groups[1]),'已用作组入口');
  report.direct_groups=2;
  report.direct_members=500;
  assert.match(labelOf(child.type(child.props)),/2 个固定组.*500 条现有归属/);
  assert.match(labelOf(table.columns[1].render(null,{origin_rule:11,address:2})),/原直发规则 #11/);
  Object.assign(report,{condition_members:24});
  assert.match(labelOf(child.type(child.props)),/24 条按节点条件生效的归属/);
  Object.assign(report,{adopt_roles:true,restored_scopes:7,feedback_members:11,direct_groups:1,direct_members:1,condition_members:0});
  assert.match(labelOf(child.type(child.props)),/7 人恢复原组.*1 人由原直发规则转入固定组.*3 人保留节点默认/);
  assert.match(labelOf(render()),/接续升级核对.*差异不代表当前订阅改道/);
  assert.doesNotMatch(labelOf(render()),/退役旧规则/);
});

test('a single validity-aware POST checks up to fifty thousand entries without fetching paginated member lists',async()=>{
  const calls=[];
  const items=Array.from({length:50000},(_,i)=>String(i+1));
  const api={apiJsonPost:async(path,body)=>{
    calls.push({path,body});
    return {data:{ids:items.slice(0,-1).map(Number),missing:['50000'],assigned:1500}};
  }};
  const data=await component('data.tsx',{'./model':model,'../../lib/api':api});
  const selection=await data.readSelection(2,true,items);
  assert.equal(selection.ids.length,49999);
  assert.equal(selection.assigned,1500);
  assert.equal(calls.length,1);
  assert.equal(calls[0].path,'/server/routePlan/selection');
  assert.deepEqual(plain(calls[0].body),{address:2,valid:true,items});
  await assert.rejects(data.readSelection(2,true,[...items,'50001']),/名单数量/);
  assert.equal(calls.length,1);
});

test('pasting into valid subscribers excludes the expired ID and only hands verified IDs to transfer review',async()=>{
  const h=hooks(),child=hooks(),antd=require('antd'),calls=[],edits=[];
  const react={...h.react};
  const data={
    useRouteQuery:()=>({data:{items:[{id:7,valid:true}],total:1}}),
    readSelection:async(...args)=>{calls.push(args);return {ids:[7],missing:['9'],assigned:1};},
  };
  const ui=await component('Members.tsx',{react,'./model':model,'./data':data});
  const props={board:scopeBoard,view:{query:{address:2,valid:1}},edit:cmd=>edits.push(cmd),close:()=>{}};
  const render=()=>h.render(()=>ui.default(props));
  button(render(),'粘贴名单').props.onClick();
  const paste=childrenOf(render()).find(node=>node.type?.name==='SelectionPaste');
  Object.assign(react,child.react);
  const modal=()=>child.render(()=>paste.type(paste.props));
  byType(modal(),antd.Input.TextArea).props.onChange({target:{value:'#7,7,9'}});
  const lookup=modal().props.onOk;
  await Promise.all([lookup(),lookup()]);
  assert.deepEqual(plain(calls),[[2,true,['7','9']]]);
  assert.match(byType(modal(),antd.Alert).props.message,/不符合当前筛选/);
  await modal().props.onOk();
  Object.assign(react,h.react);
  button(render().props.footer,'加入已有组').props.onClick();
  assert.deepEqual(plain(edits[0].users),[7]);
  assert.equal(edits[0].checkTransfer,true);
});

test('cross-page selection locks older selections and editing until the entire list is ready',async()=>{
  const h=hooks(),antd=require('antd'),edits=[],calls=[];
  const data={
    useRouteQuery:()=>({data:{items:[{id:7}],total:16000}}),
    readRoute:(resource,query,signal)=>new Promise(resolve=>calls.push({resource,query,signal,resolve})),
  };
  const ui=await component('Members.tsx',{react:h.react,'./model':model,'./data':data});
  const render=()=>h.render(()=>ui.default({board:scopeBoard,view:{query:{address:2,valid:1}},
    edit:cmd=>edits.push(cmd),close:()=>{}}));
  const table=()=>byType(render(),antd.Table).props;
  table().rowSelection.onChange([7]);
  table().pagination.onChange(2,50);
  const oldAction=button(render().props.footer,'加入已有组');
  assert.equal(oldAction.props.disabled,false);
  const wait=button(render(),'跨页选中').props.onClick();
  assert.equal(calls[0].query.all,1);
  assert.equal(calls[0].query.valid,1);
  assert.equal(calls[0].query.page,1);
  oldAction.props.onClick();
  assert.equal(edits.length,0);
  for(const label of ['加入已有组','新建并加入','清空'])assert.equal(button(render().props.footer,label).props.disabled,true);
  assert.equal(button(render(),'粘贴名单').props.disabled,true);
  assert.equal(table().rowSelection.getCheckboxProps().disabled,true);
  const ids=Array.from({length:16000},(_,i)=>i+1);
  calls[0].resolve({total:ids.length,ids});
  await wait;
  button(render().props.footer,'加入已有组').props.onClick();
  assert.deepEqual(plain(edits[0].users),ids);
  const retry=button(render(),'跨页选中').props.onClick();
  byType(render(),antd.Input.Search).props.onChange({target:{value:'33'}});
  assert.equal(calls[1].signal.aborted,true);
  calls[1].resolve({total:ids.length,ids});
  await retry;
  assert.equal(button(render().props.footer,'加入已有组').props.disabled,true);
});

test('group board displays one data cutoff when frozen and the calculation time with real automation state when live',async()=>{
  const h=hooks();
  const board={...scopeBoard,auto_enabled:true,scopes:[{...scopeBoard.scopes[0],enabled:true}]};
  const ui=await component('GroupBoard.tsx',{
    react:h.react,'./model':model,'./data':{useRouteQuery:()=>({data:board})},
    './Members':{default:()=>null},'./Review':{useReview:()=>({launch:()=>{}})},
    './GroupEditor':{default:()=>null},'./Migration':{default:()=>null},'./History':{ChangeList:()=>null},
  });
  const render=()=>labelOf(h.render(()=>ui.default({path:'/dns-failover?tab=groups',active:true})));
  const frozen=render();
  assert.equal(frozen.match(/数据截至/g)?.length,1);
  assert.ok(frozen.includes(model.time(board.snapshot)));
  assert.match(frozen,/自动处理已暂停/);
  board.snapshot=0;
  const live=render();
  assert.doesNotMatch(live,/数据截至|自动处理已暂停/);
  assert.match(live,/计算时间/);
  assert.ok(live.includes(model.time(board.at)));
  assert.match(live,/本范围按组策略处理/);
  board.auto_enabled=false;
  assert.match(render(),/全站自动处理已暂停/);
});

test('group table keeps zero expected separate from the full roster and offers maintenance replacement in details',async()=>{
  const h=hooks(),antd=require('antd');
  const MembersView=()=>null,Editor=()=>null;
  const ui=await component('GroupBoard.tsx',{
    react:h.react,'./model':model,'./data':{useRouteQuery:()=>({data:scopeBoard})},
    './Members':{default:MembersView},'./Review':{useReview:()=>({launch:()=>{}})},
    './GroupEditor':{default:Editor},'./Migration':{default:()=>null},'./History':{ChangeList:()=>null},
  });
  const render=()=>h.render(()=>ui.default({path:'/dns-failover?tab=groups',active:true}));
  assert.ok(button(render(),'更多'));
  assert.ok(byType(render(),antd.Dropdown).props.menu.items.some(row=>row.label==='切换核对'));
  const table=byType(render(),antd.Table).props;
  const cell=table.columns.find(column=>labelOf(column.title)==='预计下发').render(null,scopeGroup);
  button(cell,'0 人').props.onClick();
  assert.deepEqual(plain(byType(render(),MembersView).props.view.query),{address:2,group:7,filter:'expected'});
  button(cell,'在册').props.onClick();
  assert.deepEqual(plain(byType(render(),MembersView).props.view.query),{address:2,group:7,filter:''});
  byType(render(),MembersView).props.close();
  button(table.columns[0].render(null,scopeGroup),'原始组').props.onClick();
  const detail=childrenOf(render()).find(node=>node.type?.name==='GroupDetails');
  const held=detail.type(detail.props);
  assert.ok(button(held,'切换临时入口'));
  const temporary=detail.type({...detail.props,group:{...scopeGroup,temporary_host:'b.example.org',host:'b.example.org'}});
  button(temporary,'更换临时入口').props.onClick();
  assert.deepEqual(plain(byType(render(),Editor).props.intent),{address:2,group:7,action:'temporary'});
});

test('only a genuinely empty group offers deletion in the row, details and batch toolbar',async()=>{
  const h=hooks(),antd=require('antd'),calls=[];
  const empty={...scopeGroup,id:14,total:0,review_at:0};
  const expired={...empty,id:2073,total:1,inactive:1};
  const board={...scopeBoard,groups:[empty,{...empty,id:27},expired]};
  const ui=await component('GroupBoard.tsx',{
    react:h.react,'./model':model,'./data':{useRouteQuery:()=>({data:board})},
    './Members':{default:()=>null},'./Review':{useReview:()=>({launch:(...a)=>calls.push(a)})},
    './GroupEditor':{default:()=>null},'./Migration':{default:()=>null},'./History':{ChangeList:()=>null},
  });
  const render=()=>h.render(()=>ui.default({path:'/dns-failover?tab=groups',active:true}));
  button(render(),'预计为零').props.onClick();
  const table=()=>byType(render(),antd.Table).props;
  const cell=g=>table().columns.find(c=>c.title==='操作').render(null,g);
  assert.equal(table().dataSource.length,3);
  assert.equal(button(cell(expired),'删除'),undefined);
  assert.equal(button(cell({...empty,active:false}),'删除').props.disabled,false);
  assert.equal(button(cell({...empty,active:false}),'换址'),undefined);
  assert.equal(button(cell({...empty,review_at:22}),'删除').props.disabled,true);
  assert.equal(button(cell({...empty,temporary_host:'temporary.example'}),'删除').props.disabled,true);
  board.scopes=[{id:2,name:'测试组',receive_group:14}];
  assert.equal(button(cell(empty),'删除').props.disabled,true);
  board.scopes[0].receive_group=0;
  board.events=[{group:55,source_groups:[14],action:'split',address:2}];
  assert.equal(button(cell(empty),'删除').props.disabled,true);
  board.events[0].closed_at=1;
  button(cell(empty),'删除').props.onClick();
  button(cell(empty),'详情').props.onClick();
  const detail=childrenOf(render()).find(node=>node.type?.name==='GroupDetails');
  const drawer=detail.type(detail.props);
  button(drawer.props.footer,'删除空组').props.onClick();
  drawer.props.onClose();
  table().rowSelection.onChange([14,2073]);
  assert.equal(button(render(),'删除空组'),undefined);
  table().rowSelection.onChange([14,27]);
  assert.doesNotMatch(labelOf(render()),/归档空组/);
  button(render(),'删除空组').props.onClick();
  assert.deepEqual(plain(calls.map(c=>c[0])),[[14],[14],[14,27]].map(groups=>({action:'deleteEmpty',address:2,groups})));
  board.groups[0].active=false;
  button(render(),'空组 ').props.onClick();
  assert.deepEqual(plain(table().dataSource.map(g=>g.id)),[14,27]);
  table().rowSelection.onChange([14,27]);
  assert.equal(button(render(),'批量换址'),undefined);
  button(render(),'删除空组').props.onClick();
  assert.deepEqual(plain(calls.at(-1)[0]),{action:'deleteEmpty',address:2,groups:[14,27]});
});

test('delete preview and result must cover the selected IDs and scope with zero users',()=>{
  const command={action:'deleteEmpty',address:2,groups:[27,14]};
  const rows=[14,27].map(id=>({id,address:2,name:'空组',host:'a.example.org'}));
  const value={...preview,action:command.action,address:2,deleted_groups:rows,total:0,changed:0,same:0,items:[]};
  for(const committed of [false,true]){
    const result={...value,committed,id:committed?77:0};
    assert.ok(model.commandResponse(result,command,committed));
    for(const change of [{address:3},{deleted_groups:null},{deleted_groups:[rows[0],rows[0]]},
      {deleted_groups:[rows[1]]},{total:1,changed:1,items:[{user:9,bucket:'changed'}]}]){
      assert.throws(()=>model.commandResponse({...result,...change},command,committed),/空组或成员信息不一致/);
    }
  }
});

test('changing temporary host starts blank, preserves the normal target and never submits either current address',async()=>{
  const h=hooks(),antd=require('antd');
  const values={hours:4,note:'重新检测',host:'A.example.org.'};
  const Form=Object.assign(function Form(){},{Item:antd.Form.Item,
    useForm:()=>[{validateFields:async()=>values}],useWatch:key=>values[key]});
  const ui=await component('GroupEditor.tsx',{react:h.react,antd:{...antd,Form},'./model':model});
  const calls=[];
  const board={...scopeBoard,groups:[{...scopeGroup,temporary_host:'b.example.org',host:'b.example.org'}]};
  const render=()=>h.render(()=>ui.default({intent:{address:2,group:7,action:'temporary'},board,
    review:(...args)=>calls.push(args),close:()=>{}}));
  assert.equal(render().props.title,'更换临时入口');
  const initial=byType(render(),Form).props.initialValues;
  assert.equal(initial.hours,undefined);
  assert.equal(initial.note,'');
  assert.equal(initial.host,'');
  await render().props.onOk();
  assert.equal(calls.length,0);
  values.host='B.example.org';
  await render().props.onOk();
  assert.equal(calls.length,0);
  values.host='c.example.org';
  await render().props.onOk();
  assert.deepEqual(plain(calls[0][0]),{address:2,group:7,action:'temporary',...values});
  assert.match(calls[0][1],/保留常用入口 a\.example\.org/);
});

test('personal routing separates downloadable configurations from validity and explains ignoring every insider rule',async()=>{
  const h=hooks(),antd=require('antd');
  const row={id:9,valid:false,reason:'流量不足',downloadable:true,routes:[{node:'node-1',source:'insider',rule:3}],under_routes:[]};
  const data={useRouteQuery:()=>({data:{items:[row]}})};
  const ui=await component('Members.tsx',{react:h.react,'./model':model,'./data':data});
  const render=()=>h.render(()=>ui.UserRouteDrawer({id:9,scopes:[],nodes:[],close:()=>{}}));
  const view=render();
  assert.match(labelOf(view),/订阅无效/);
  assert.match(labelOf(view),/忽略全部内鬼规则时的去向/);
  assert.match(labelOf(view),/停用预览/);
  const info=byType(view,antd.Alert).props;
  assert.equal(info.message,'流量不足');
  assert.match(info.description,/仍可获取节点配置.*不计入有效订阅人数/);
  row.downloadable=false;
  assert.equal(byType(render(),antd.Alert).props.description,undefined);
});
