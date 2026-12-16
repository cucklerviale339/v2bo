import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import * as module from 'node:module';
import {test} from 'node:test';

const input=await readFile(new URL('../src/pages/clientEntryHelpers.ts',import.meta.url),'utf8');
let source;
if(typeof module.stripTypeScriptTypes==='function')source=module.stripTypeScriptTypes(input);
else {
  const {default:ts}=await import('typescript');
  source=ts.transpileModule(input,{
    compilerOptions:{target:ts.ScriptTarget.ES2020,module:ts.ModuleKind.ESNext},
  }).outputText;
}
const {buildVisibleServerOptions,readDisplayGroup,displaySelection,displayPayload}=
  await import('data:text/javascript;base64,'+Buffer.from(source).toString('base64'));

const visible=new Set(['ss:2','ss:3','vless:2']);
const group={
  id:9,code:'provider-9',name:'仅供内部核对',display_name:'全部节点',show:0,hide_member_nodes:true,
  members:[
    {server_type:'ss',server_id:1},
    {server_type:'ss',server_id:2},
    {server_type:'vless',server_id:7},
  ],
  legacy_source_count:2,
};
const legacy={match:['old.example.org'],remote_enabled:true,remote_host:'unused.example.org',remote_group_ref:'old'};

test('read and save accept only presentation fields and preserve the existing identity and hidden memberships',()=>{
  const row=readDisplayGroup({...group,...legacy});
  assert.deepEqual(row,group);
  const selection=displaySelection(row,visible);
  assert.deepEqual(selection,{display_name:'全部节点',show:false,hide_member_nodes:true,members:['ss:2']});
  const changed={...selection,display_name:' 华东节点 ',members:['ss:3','ss:3','ss:2','vless:2']};
  assert.deepEqual(displayPayload(row,visible,{...changed,...legacy,id:5,code:'another'}),{
    id:group.id,code:group.code,name:group.name,display_name:'华东节点',show:0,hide_member_nodes:true,
    members:[...group.members,{server_type:'ss',server_id:3},{server_type:'vless',server_id:2}]
      .map((member,index)=>({...member,sort:index+1})),
  });
  assert.equal(row.display_name,'全部节点');
  assert.equal(row.members.length,3);
});

test('clearing visible selections does not drop hidden members, even when no nodes are currently visible',()=>{
  for(const options of [visible,new Set()]) {
    const fields={...displaySelection(group,options),show:true,hide_member_nodes:false,members:[]};
    const saved=displayPayload(group,options,fields);
    assert.equal(saved.show,1);
    assert.equal(saved.hide_member_nodes,false);
    const kept=options.size?[group.members[0],group.members[2]]:group.members;
    assert.deepEqual(saved.members,kept.map((member,index)=>({...member,sort:index+1})));
  }
});

test('a new display group requires no address, source, code or members and defaults to showing its nodes',()=>{
  const fields=displaySelection(undefined,visible);
  assert.deepEqual(fields,{display_name:'',show:true,hide_member_nodes:false,members:[]});
  assert.deepEqual(displayPayload(undefined,visible,{...fields,display_name:'  未分配节点  '}),{
    name:'未分配节点',display_name:'未分配节点',show:1,hide_member_nodes:false,members:[],
  });
  const blank=readDisplayGroup({...group,members:[],display_name:'',legacy_source_count:0});
  assert.equal(blank.display_name,blank.name);
  assert.equal(displayPayload(blank,visible,{...fields,display_name:'改名'}).name,'改名');
});

test('stale or incomplete records cannot silently reset membership or display controls',()=>{
  for(const invalid of [{id:0},{code:''},{legacy_source_count:undefined},{legacy_source_count:-1},
    {show:'0'},{show:2},{hide_member_nodes:0},{members:null},{members:[{server_type:'ss',server_id:1.2}]}]) {
    assert.throws(()=>readDisplayGroup({...group,...invalid}),/分组数据不完整|节点关联数据异常/);
  }
  for(const invalid of [{members:undefined},{members:['ss:1']},{members:['ss:99']},{show:1},
    {hide_member_nodes:null},{display_name:'  '}]) {
    assert.throws(()=>displayPayload(group,visible,{...displaySelection(group,visible),...invalid}),/分组名称|显示选项/);
  }
});

test('display mode omits default addresses while legacy mode still shows the endpoint',()=>{
  const nodes=[
    {name:'香港',id:2,type:'ss',show:1,host:'default.example.org',port:1234},
    {name:'首尔',id:3,type:'ss',show:'0'},
  ];
  assert.deepEqual(buildVisibleServerOptions(nodes),[{value:'ss:2',label:'香港 /ss #2 (default.example.org:1234)'}]);
  assert.deepEqual(buildVisibleServerOptions(nodes,true),[{value:'ss:2',label:'香港 /ss #2'}]);
});
