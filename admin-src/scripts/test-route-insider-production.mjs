import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import {createRequire} from 'node:module';
import {test} from 'node:test';
import {runInNewContext} from 'node:vm';
import ts from 'typescript';

const require=createRequire(import.meta.url);
const antd=require('antd');
const plain=value=>JSON.parse(JSON.stringify(value));
const children=value=>Array.isArray(value)?value.flatMap(children):value?.props?[value,...children(value.props.children)]:[];
const find=(tree,type)=>children(tree).find(item=>item.type===type);
const text=value=>Array.isArray(value)?value.map(text).join(''):typeof value==='string'||typeof value==='number'?String(value):value?.props?text(value.props.children):'';

async function load(name,stubs={}) {
  const source=await readFile(new URL('../src/pages/'+name,import.meta.url),'utf8');
  const js=ts.transpileModule(source,{compilerOptions:{
    target:ts.ScriptTarget.ES2020,module:ts.ModuleKind.CommonJS,jsx:ts.JsxEmit.ReactJSX,
  }}).outputText;
  const exports={};
  runInNewContext(js,{exports,Error,AbortController,URLSearchParams,require:spec=>{
    if(spec in stubs)return stubs[spec];
    if(['react/jsx-runtime','@ant-design/icons'].includes(spec))return require(spec);
    throw new Error('Unexpected import '+spec);
  }});
  return exports;
}
const model=await load('route-plan/model.ts');
const rule={id:7,name:'指定地址',enabled:1,host:'east.example.org',match_user_ids:['12','32'],
  match_user_id_ranges:['200-300'],extra_nodes:[],extra_nodes_position:'replace'};

async function fixture(active,path='/server/insider',primary=rule) {
  const reads=[],posts=[],reviews=[],errors=[];
  const values={};
  const rows=[primary,{...rule,id:17,name:'附加',host:'',extra_nodes:['test-node'],extra_nodes_position:'before'}];
  const api={
    apiGet:async endpoint=>{reads.push(endpoint);return {data:rows};},
    apiPost:async(...args)=>{posts.push(args);return {data:true};},
  };
  const plan=await load('route-plan/InsiderRules.tsx',{
    './model':model,'./Review':{useReview:()=>({launch:(...args)=>reviews.push(args),dialog:null})},
  });
  const form={
    resetFields:()=>{for(const key of Object.keys(values))delete values[key];},
    setFieldsValue:next=>Object.assign(values,next),validateFields:async()=>({...values}),
  };
  const Form=Object.assign(function Form(){},{Item:antd.Form.Item,useForm:()=>[form]});
  const UserEmailSelect=()=>null;
  let cursor,slots;
  const react={
    useState(initial){
      const i=cursor++,state=slots;
      if(!state[i])state[i]={value:initial};
      return [state[i].value,v=>{state[i].value=typeof v==='function'?v(state[i].value):v;}];
    },
    useRef(initial){const i=cursor++;return slots[i]||={current:initial};},
    useEffect(fn){const i=cursor++;if(!slots[i])slots[i]={stop:fn()};},
  };
  const renderer=element=>{
    const state=[];
    return ()=>{cursor=0;slots=state;return element.type(element.props);};
  };
  const ui=await load('InsiderPage.tsx',{
    react,antd:{...antd,Form,message:{error:value=>errors.push(value),success:()=>{}}},
    '../lib/api':api,'./NodeAddressPage':{UserEmailSelect},
    './route-plan/data':{useRouting:()=>active},'./route-plan/InsiderRules':plan,
  });
  const entry=ui.default({path});
  const view=active?children(renderer(entry)()).find(child=>child.type?.name==='LegacyInsiderPage'):entry;
  const draw=renderer(view);
  draw();
  await new Promise(resolve=>setImmediate(resolve));
  const table=()=>find(draw(),antd.Table).props;
  const actions=()=>table().columns.at(-1).render(null,table().dataSource[0]);
  const editor=(create=false)=>{
    const trigger=children(create?draw():actions()).find(item=>item.type?.name==='Editor');
    const render=renderer(trigger);
    find(render(),'span').props.onClick();
    return ()=>find(render(),antd.Modal).props;
  };
  return {reads,posts,reviews,values,errors,table,actions,editor,draw,UserEmailSelect,plan};
}

test('both modes have the production seven-column table, user tags, controls and 860px form',async()=>{
  for(const active of [false,true]) {
    const f=await fixture(active);
    assert.deepEqual(f.reads,['/server/insider/fetch']);
    assert.equal(find(f.draw(),antd.Alert),undefined);
    assert.equal(find(f.draw(),antd.Button).props.children,'新建规则');
    const table=f.table();
    assert.deepEqual(plain(table.columns.map(c=>c.title)),['规则名称','匹配用户','生效范围','节点地址','额外节点','状态','操作']);
    assert.equal(table.scroll.x,1050);
    assert.equal(table.pagination,false);
    assert.deepEqual(children(table.columns[1].render(null,rule)).filter(n=>n.type===antd.Tag).map(text),['ID 12','ID 32','200-300']);
    assert.equal(table.columns[2].render(),'全部节点');
    assert.equal(table.columns[4].render(['x'],{extra_nodes_position:'before'}),'1 个（前置）');
    assert.equal(text(f.actions()),'编辑删除');
    const editor=f.editor();
    assert.equal(editor().width,860);
    assert.equal(editor().title,'编辑内鬼规则');
    assert.deepEqual(children(editor().children).filter(n=>n.type===antd.Form.Item).map(n=>n.props.label),
      ['规则名称','启用','指定用户','用户 ID 范围','节点下发地址',...(active?['命中时隐藏独立节点']:[]),'额外下发节点','额外节点方式']);
    assert.ok(find(editor().children,f.UserEmailSelect));
    assert.equal(find(editor().children,antd.Select).props.mode,'tags');
    assert.equal(find(editor().children,antd.Input.TextArea).props.rows,5);
    assert.deepEqual(plain(find(editor().children,antd.Segmented).props.options),
      [{label:'覆盖原节点',value:'replace'},{label:'置于原节点之前',value:'before'}]);
  }
});

test('routed edit keeps original values and closes the production editor only after unified confirmation',async()=>{
  const f=await fixture(true,'/server/insider?rule=7');
  assert.deepEqual(plain(f.table().dataSource.map(row=>row.id)),[7]);
  assert.equal(find(f.draw(),antd.Alert).props.action.props.href,'#/server/insider');
  const editor=f.editor();
  assert.equal(editor().okText,'预览影响');
  f.values.enabled=false;
  f.values.name='  暂停  ';
  await editor().onOk();
  assert.equal(f.errors.length,0);
  assert.equal(f.posts.length,0);
  assert.equal(f.reviews.length,1);
  assert.deepEqual(plain(f.reviews[0][0]),{action:'insider',insider:{...rule,enabled:0,exclude_independent:false,name:'暂停'}});
  assert.equal(editor().open,true);
  assert.equal(f.reads.length,1);
  f.reviews[0][2]();
  assert.equal(editor().open,false);
  assert.equal(f.reads.length,2);
  const missing=await fixture(true,'/server/insider?rule=999');
  assert.equal(missing.table().dataSource.length,0);
  assert.match(find(missing.draw(),antd.Alert).props.message,/未找到规则 #999/);
});

test('new rules use existing segmented modes, reject incompatible replacement and omit old transport fields',async()=>{
  const f=await fixture(true);
  const editor=f.editor(true);
  assert.equal(editor().title,'新建内鬼规则');
  assert.equal(f.values.enabled,true);
  assert.equal(f.values.extra_nodes_position,'replace');
  Object.assign(f.values,{name:'新规则',match_user_ids:['42'],host:'a.example.org',extra_nodes:'node-one\nnode-two'});
  await editor().onOk();
  assert.match(f.errors[0],/清空节点下发地址/);
  assert.equal(f.reviews.length,0);
  f.values.extra_nodes_position='before';
  await editor().onOk();
  const expected={name:'新规则',enabled:1,exclude_independent:false,match_user_ids:['42'],match_user_id_ranges:[],host:'a.example.org',
    extra_nodes:['node-one','node-two'],extra_nodes_position:'before'};
  assert.deepEqual(plain(f.reviews[0][0]),{action:'insider',insider:expected});
  assert.doesNotMatch(f.reviews[0][1],/node-one|node-two/);
  assert.equal(f.posts.length,0);
  assert.deepEqual(plain(f.plan.ruleFromEditor({...expected,host:''})),{...expected,host:''});
  assert.deepEqual(plain(f.plan.ruleFromEditor({...expected,host:'',extra_nodes_position:'replace'})),
    {...expected,host:'',extra_nodes_position:'replace'});
});

test('migrated rules keep the independent-node guard until explicitly changed without affecting the old editor',async()=>{
  const guarded={...rule,exclude_independent:true};
  const f=await fixture(true,'/server/insider?rule=7',guarded);
  assert.equal(f.table().columns[2].render(null,guarded),'隐藏独立节点');
  const edit=f.editor();
  assert.equal(f.values.exclude_independent,true);
  await edit().onOk();
  assert.deepEqual(plain(f.reviews[0][0].insider),guarded);
  assert.match(f.reviews[0][1],/普通节点使用.*隐藏独立节点/);
  f.values.exclude_independent=false;
  await edit().onOk();
  assert.equal(f.reviews[1][0].insider.exclude_independent,false);
  assert.doesNotMatch(f.reviews[1][1],/隐藏独立节点/);
  const create=f.editor(true);
  assert.equal(f.values.exclude_independent,false);
  assert.equal(create().title,'新建内鬼规则');
  assert.equal(f.posts.length,0);
});

test('routed delete goes through review and legacy writes still use the production endpoints',async()=>{
  const active=await fixture(true,'/server/insider?rule=17');
  await find(active.actions(),antd.Popconfirm).props.onConfirm();
  assert.equal(active.posts.length,0);
  assert.deepEqual(plain(active.reviews[0][0]),{action:'insiderDelete',group:17});
  assert.equal(active.reads.length,1);
  active.reviews[0][2]();
  assert.equal(active.reads.length,2);
  const legacy=await fixture(false);
  const editor=legacy.editor();
  await editor().onOk();
  await find(legacy.actions(),antd.Popconfirm).props.onConfirm();
  assert.equal(legacy.reviews.length,0);
  assert.deepEqual(plain(legacy.posts[0]),['/server/insider/save',{...rule,members:[],sort:null}]);
  assert.deepEqual(plain(legacy.posts[1]),['/server/insider/drop',{id:7},{form:true}]);
});
