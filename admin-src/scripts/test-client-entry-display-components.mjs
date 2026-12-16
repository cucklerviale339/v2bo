import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import {createRequire} from 'node:module';
import {test} from 'node:test';
import {runInNewContext} from 'node:vm';
import ts from 'typescript';

const require=createRequire(import.meta.url);
const react=require('react');
const antd=require('antd');
const tick=()=>new Promise(resolve=>setImmediate(resolve));
const plain=value=>JSON.parse(JSON.stringify(value));
const children=value=>Array.isArray(value)?value.flatMap(children):
  value?.props?[value,...children(value.props.children)]:[];
const find=(value,type)=>children(value).find(item=>item.type===type);
const example={
  id:42,code:'existing',name:'可见组',display_name:'可见组',show:1,hide_member_nodes:true,legacy_source_count:2,
  members:[{server_type:'vless',server_id:8},{server_type:'vless',server_id:9}],
};
const nodes=[
  {type:'vless',id:8,show:1,name:'可见',host:'default.example.org'},
  {type:'vless',id:9,show:0,name:'隐藏'},
];

async function source(name,mocks={}) {
  const content=await readFile(new URL('../src/pages/'+name,import.meta.url),'utf8');
  const code=ts.transpileModule(content,{compilerOptions:{
    target:ts.ScriptTarget.ES2020,module:ts.ModuleKind.CommonJS,jsx:ts.JsxEmit.ReactJSX,
  }}).outputText;
  const exports={};
  runInNewContext(code,{AbortController,Error,exports,require:spec=>{
    if(spec in mocks)return mocks[spec];
    if(['react/jsx-runtime','@ant-design/icons'].includes(spec))return require(spec);
    throw Error('Unhandled dependency '+spec);
  }});
  return exports;
}
const helpers=await source('clientEntryHelpers.ts');

// Render page and editor separately. Each has its own state and effect slots.
async function fixture({active=true,rows=[example],result=true,nodeRows=nodes}={}) {
  const reads=[],writes=[],errors=[],notices=[];
  const values={};
  const form={
    setFieldsValue(next){Object.assign(values,next);},
    validateFields:async()=>values,
  };
  const Form=Object.assign(function Form(){},{Item:antd.Form.Item,useForm:()=>[form],useWatch:key=>values[key]});
  const message={success:text=>notices.push(text),error:text=>errors.push(text)};
  let cursor,slots;
  const hooks={...react,default:react,
    useState(initial) {
      const i=cursor++, state=slots;
      if(!state[i])state[i]={value:initial};
      return [state[i].value,value=>{state[i].value=value;}];
    },
    useRef(initial){const i=cursor++;return slots[i]||={current:initial};},
    useEffect(callback,deps) {
      const i=cursor++,key=JSON.stringify(deps);
      if(slots[i]?.key===key)return;
      slots[i]?.cleanup?.();
      slots[i]={key,cleanup:callback()};
    },
  };
  const renderer=fn=>{
    const state=[];
    return ()=>{cursor=0;slots=state;return fn();};
  };
  const api={
    apiGet:async(path,params,options)=>{
      reads.push({path,options});
      if(path==='/server/client-entry/fetch')return {data:rows};
      if(path==='/server/manage/getNodes')return {data:nodeRows};
      throw Error('Unexpected read '+path);
    },
    apiPost:async(path,payload,options)=>{
      writes.push({path,payload,options});
      return {data:result};
    },
  };
  const ui=await source('ClientEntryPage.tsx',{
    react:hooks,antd:{...antd,Form,message},'./clientEntryHelpers':helpers,
    '../lib/api':api,'./route-plan/data':{useRouting:()=>active},
  });
  const render=renderer(ui.default);
  render();
  await tick();
  const root=render();
  const table=find(root,antd.Table)?.props;
  const actions=()=>table.columns.find(column=>column.title==='操作').render(null,table.dataSource[0]);
  const edit=()=>{
    const element=children(actions()).find(item=>item.type?.name==='ClientEntryEditor');
    const draw=renderer(()=>element.type(element.props));
    find(draw(),antd.Button).props.onClick();
    return ()=>find(draw(),antd.Modal);
  };
  return {root,table,actions,edit,values,reads,writes,errors,notices};
}

test('active table and editor expose display and binding only, preserve hidden nodes, and submit once',async()=>{
  const f=await fixture({rows:[{...example,remote_enabled:true,match:['old.example.org']}]});
  assert.deepEqual(f.reads.map(call=>call.path),['/server/client-entry/fetch','/server/manage/getNodes']);
  assert.ok(f.reads.every(call=>call.options.cache==='no-store'));
  assert.deepEqual(plain(f.table.columns.map(column=>column.title)),['客户端显示名称','关联节点','客户端显示','操作']);
  assert.deepEqual(plain(f.table.dataSource[0]),example);
  assert.equal(find(f.actions(),antd.Popconfirm),undefined);
  const modal=f.edit();
  assert.equal(modal().props.open,true);
  const inputs=children(modal()).filter(node=>node.type===antd.Form.Item);
  assert.deepEqual(inputs.map(node=>node.props.name),['display_name','members','show','hide_member_nodes']);
  assert.equal(find(modal(),antd.Select).props.options.length,1);
  assert.deepEqual(plain(f.values.members),['vless:8']);
  Object.assign(f.values,{show:false,hide_member_nodes:false,members:[],remote_enabled:true});
  const save=modal().props.onOk;
  await Promise.all([save(),save()]);
  assert.equal(modal().props.open,false);
  assert.deepEqual(f.errors,[]);
  assert.deepEqual(f.notices,['保存成功']);
  assert.deepEqual(plain(f.writes),[{path:'/server/client-entry/save',payload:{
    id:42,code:'existing',name:'可见组',display_name:'可见组',show:0,hide_member_nodes:false,
    members:[{server_type:'vless',server_id:9,sort:1}],
  }}]);
});

test('only groups without old sources expose confirmed deletion, and unconfirmed responses stay errors',async()=>{
  const f=await fixture({rows:[{...example,legacy_source_count:0}],result:false});
  await find(f.actions(),antd.Popconfirm).props.onConfirm();
  assert.deepEqual(plain(f.writes),[{path:'/server/client-entry/drop',payload:{id:42},options:{form:true}}]);
  assert.match(f.errors[0],/未能确认删除/);
  const modal=f.edit();
  await modal().props.onOk();
  assert.equal(modal().props.open,true);
  assert.match(f.errors[1],/未能确认保存/);
  assert.deepEqual(f.notices,[]);
});

test('incomplete data suppresses stale rows and disables creation until a successful refresh',async()=>{
  for(const data of [{rows:[{...example,members:undefined}]},{nodeRows:null}]) {
    const f=await fixture(data);
    assert.equal(f.table,undefined);
    assert.equal(find(f.root,antd.Alert).props.type,'error');
    const create=children(f.root).find(node=>node.type===antd.Button&&node.props.children==='新建分组');
    assert.equal(create.props.disabled,true);
    assert.deepEqual(f.writes,[]);
  }
});

test('legacy mode retains its source columns and explicit manual refresh',async()=>{
  const f=await fixture({active:false,rows:[{...example,remote_enabled:true}]});
  assert.ok(f.table.columns.some(column=>column.title==='远程拉取结果'));
  const refresh=children(f.actions()).find(node=>node.type==='a'&&node.props.children==='立即拉取');
  await refresh.props.onClick();
  assert.deepEqual(plain(f.writes),[{path:'/server/client-entry/resolve',payload:{id:42},options:{form:true}}]);
});
