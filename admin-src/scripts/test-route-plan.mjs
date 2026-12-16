import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import * as module from 'node:module';

// Pure data helpers use erasable TypeScript. Support direct Node 24 and the project's
// Node 18/20 + TypeScript setup, without importing the browser or network layers.
async function readTS(path) {
  const input = await readFile(new URL('../src/' + path, import.meta.url), 'utf8');
  let code;
  if (typeof module.stripTypeScriptTypes === 'function') code = module.stripTypeScriptTypes(input);
  else {
    const { default: ts } = await import('typescript');
    code = ts.transpileModule(input, { compilerOptions: {
      target: ts.ScriptTarget.ES2020, module: ts.ModuleKind.ESNext,
    } }).outputText;
  }
  return import('data:text/javascript;base64,'+Buffer.from(code).toString('base64'));
}
const model=await readTS('pages/route-plan/model.ts');
const clients=await readTS('pages/clientEntryHelpers.ts');
const migration=await readTS('pages/route-plan/migrationModel.ts');
const group={
  id:17,address:2,name:'主组',host:'a.example.org',normal_host:'b.example.org',root:16,parent:15,
  role:'ordinary',kind:'observation',policy:'fixed',active:true,total:50,expected:40,
  health:'healthy',review_at:0,unknown:0,
};

test('feedback is an explicit global roster, never an ordinary scope, receiver or merge source',()=>{
  const feedback={...group,id:520,role:'feedback',address:0,total:0};
  const board={address:group.address,scopes:[{id:group.address}],events:[],feedback:[feedback]};
  assert.equal(model.memberKind(feedback),'手动反馈组');
  assert.equal(model.describeSource({source:'feedback',group:520}),'反馈组 #520');
  assert.equal(model.feedbackRoute(520),'/dns-failover?tab=groups&feedback=520');
  assert.equal(model.canReceive(feedback),false);
  assert.ok(model.mergeProblem([feedback,{...feedback,id:521,total:1}]));
  assert.equal(model.emptyGroupProblem(feedback,board),'');
  assert.ok(model.emptyGroupProblem({...feedback,total:1},board));
  assert.ok(model.emptyGroupProblem(feedback,{...board,feedback:[]}));
  assert.ok(model.emptyGroupProblem({...feedback,role:'ordinary'},board));
  assert.equal(model.canPasteSelection({address:0}),false);
  assert.equal(model.canPasteSelection({address:0},true),true);
  assert.equal(model.canPasteSelection({address:0,valid:1},true),true);
  for(const query of [{address:1},{},{address:0,group:520},{address:0,q:'x'},{address:0,filter:'actual'}])
    assert.equal(model.canPasteSelection(query,true),false);
  const ref={address:3,host:'feedback.example',group:520,source:'feedback'};
  assert.deepEqual(model.referenceMemberQuery(ref),{...ref,rule:undefined});
  assert.equal(model.referenceMemberQuery({...ref,address:0}).unbound,1);
});

test('manual stage transfers require an eligible same-scope source and a separate stage destination',()=>{
  const stable={...group,role:'stable',id:92};
  const trusted={...group,role:'whitelist',id:474};
  const groups=[stable,trusted,group,{...stable,id:11,address:8},{...trusted,id:13,active:false},
    {...stable,id:15,kind:'confirmed'},{...stable,id:16,review_at:1},{...stable,id:18,temporary_host:'a.example.org'}];
  assert.deepEqual(model.stageTargets(groups,group),[stable,trusted]);
  assert.deepEqual(model.stageTargets(groups,stable),[trusted]);
  for(const values of [{role:'feedback'},{role:'review'},{address:0},{kind:'confirmed'},{active:false},{review_at:1}])
    assert.deepEqual(model.stageTargets(groups,{...group,...values}),[]);
  assert.deepEqual(model.stageTargets(groups),[]);
  assert.equal(model.memberKind(stable),'稳定组');
  assert.equal(model.memberKind(trusted),'老实人组');
  assert.equal(model.matchesGroup(trusted,'老实人组'),true);
  assert.equal(model.matchesGroup({...group,roster_frozen:true},'名单冻结'),true);
  assert.equal(model.memberKind({...group,name:'3天稳定',roster_frozen:true}),'观察中');
  assert.equal(model.canReceive(stable),false);
  assert.equal(model.canReceive(trusted),false);
});

test('promotions, legacy guards and real multipliers do not depend on group naming',()=>{
  assert.equal(model.sitePromotion({promotion_paused:true,promotion_observation_only:true}),'paused');
  assert.equal(model.sitePromotion({promotion_paused:false,promotion_observation_only:true}),'observation');
  assert.equal(model.sitePromotion({promotion_observation_only:false}),'all');
  assert.equal(model.nodeRate({name:'X5',rate:'2.5'}),'2.5×');
  assert.equal(model.nodeRate({name:'X3'}),'未提供倍率');
  assert.equal(model.nodeRate({rate:'5×'}),'5×');
  const rule={name:'保留',enabled:true,match_user_ids:['1'],host:'r.example'};
  for(const value of [true,false,undefined]){
    const saved=model.normalizeInsider({...rule,exclude_independent:value},'host');
    assert.equal(saved.exclude_independent,value);
  }
  assert.match(migration.comparisonNotes.feedback_release,/下载资格.*忽略内鬼规则和反馈/);
});

test('a reviewed feedback deletion requires an explicit matching global address and zero roster',()=>{
  const command={action:'deleteEmpty',address:0,groups:[520]};
  const row={address:0,id:520,name:'反馈',host:'feedback.example'};
  const data={action:command.action,address:0,deleted_groups:[row],items:[],revision:'r',
    total:0,changed:0,same:0,later:0,conflicts:0,skipped:0,blocked:[],warnings:[]};
  for(const committed of [true,false]){
    const value={...data,committed,id:committed?10:0};
    assert.ok(model.commandResponse(value,command,committed));
    for(const address of [undefined,null,-1,0.5]){
      assert.throws(()=>model.commandResponse({...value,address,deleted_groups:[{...row,address}]},{...command,address},committed));
    }
    assert.throws(()=>model.commandResponse({...value,deleted_groups:[{...row,address:3}]},command,committed));
    assert.throws(()=>model.commandResponse({...value,address:3},command,committed));
  }
});

test('legacy entry routes remain compatible until activation and then lead to one owner',()=>{
  const old='/server/address?allocation=34';
  assert.equal(model.canonicalRoute(old,false),old);
  assert.equal(model.canonicalRoute('/dns-failover?tab=groups&investigation=34',false),old);
  assert.equal(model.canonicalRoute(old,true),'/dns-failover?tab=groups&investigation=34');
  assert.equal(model.canonicalRoute('/server/address?host=2001%3Adb8%3A%3A1',true),'/server/manage?host=2001%3Adb8%3A%3A1');
  assert.equal(model.canonicalRoute('/server/address?address=5&allocation=44&auth_data=bad',true),
    '/dns-failover?tab=groups&address=5&investigation=44');
  assert.equal(model.canonicalRoute('/server/insider?rule=77',true),'/server/insider?rule=77');
  assert.equal(model.canonicalRoute('/dns-failover?tab=entries',true),'/dns-failover?tab=entries');
});

test('current group numbers, historical roots, origins and hosts are separate search dimensions',()=>{
  const input={...group,origin_ids:[14,17]};
  assert.ok(model.matchesGroup(input,'#17'));
  assert.ok(!model.matchesGroup(input,'#16'));
  assert.ok(!model.matchesGroup(input,'1'));
  assert.ok(model.matchingOrigins(input,16));
  assert.ok(model.matchingOrigins(input,15));
  assert.ok(model.matchingOrigins(input,14));
  assert.ok(!model.matchingOrigins(input,17));
  assert.ok(model.matchesGroup(input,'B.Example.org'));
  assert.ok(model.matchesGroup({...input,temporary_host:'temp.example.org'},'TEMP'));
  for (const q of ['0','-8','1.5','1abc','1e2','9007199254740992']) assert.equal(model.numericSearch(q),0);
});

test('active zero-delivery groups stay discoverable, unresolved incidents remain in the main view',()=>{
  const quiet={...group,expected:0};
  for(const tab of ['main','attention'])assert.equal(model.tabFor(quiet,tab),false);
  assert.equal(model.tabFor(quiet,'empty'),true);
  for(const change of [{review_at:9},{temporary_host:'x'},{unknown:1},{health:'unhealthy'}]){
    assert.equal(model.tabFor({...quiet,...change},'attention'),true);
    assert.equal(model.tabFor({...quiet,...change},'main'),true);
  }
  for(const active of [true,false]){
    assert.equal(model.tabFor({...quiet,active,total:0},'vacant'),true);
    assert.equal(model.tabFor({...quiet,active,total:1,inactive:1},'vacant'),false);
    assert.equal(model.tabFor({...quiet,active,total:undefined},'vacant'),false);
  }
  assert.equal(model.tabFor({...quiet,active:false},'empty'),false);
  const open={action:'split',group:group.id,address:group.address,recoverable:true};
  assert.equal(model.tabFor(quiet,'main',[open]),true);
  assert.equal(model.tabFor(quiet,'main',[{...open,address:999}]),false);
  assert.equal(model.isGroupChange({...open,action:'insiderDelete'},group),false);
  assert.equal(model.isGroupChange({...open,action:'insider'},group),false);
  assert.equal(model.isGroupChange({...open,action:'host'},group),true);
  assert.equal(model.tabFor(quiet,'main',[{...open,closed_at:10}]),false);
  assert.equal(model.tabFor(quiet,'main',[{...open,group:21}]),false);
  assert.equal(model.tabFor(quiet,'main',[{...open,action:'move'}]),false);
  assert.equal(model.tabFor(quiet,'main',[{...open,action:'move',marked_at:9}]),true);
  assert.equal(model.relevantEvent({action:'temporary',actor:0}),true);
  assert.equal(model.relevantEvent({action:'temporary',actor:1}),false);
});

test('pasted group numbers and event dates do not broaden a transfer selection',()=>{
  assert.deepEqual(model.multiGroupQuery('#311, 288；#311、900'),[311,288,900]);
  assert.deepEqual(model.multiGroupQuery('A 组'),[]);
  assert.deepEqual(model.multiGroupQuery('#311 #bad'),[]);
  assert.deepEqual(model.parseSelection('#311,311,#321'),{items:['311','321'],duplicates:1});
  const item={id:14,group:417,at:new Date(2026,11,9,9).getTime()/1000,action:'split'};
  for(const term of ['#14','417','12.9','2026-12-09','2026/12/9','拆分'])assert.ok(model.eventMatches(item,term));
  for(const term of ['#4','12.19','2025-12-09'])assert.equal(model.eventMatches(item,term),false);
});

test('migration review matches exact users and groups, exporting only offline review fields',()=>{
  const row={user:123,reason:'地址变化',old_group:21,new_group:32,count:2,rule:1,nodes:['vmess-1','v2node-2','extra/insider/1/1','extra/address/3/1']};
  for(const term of ['123','#21','#32','VMESS','地址'])assert.ok(migration.matchesDifference(row,term,''));
  for(const term of ['#123','23','#2','vless']) assert.equal(migration.matchesDifference(row,term,''),false);
  assert.equal(migration.matchesDifference(row,'123','其他'),false);
  const report={epoch:3,snapshot:5700,revision:'private'};
  const copy={...row,email:'private@example.org',url:'example://not-for-export',nodes:[...row.nodes,'example://hidden','extra/insider/1/token','unknown-field']};
  const json=JSON.parse(migration.migrationData(report,'effective',[copy,row]));
  assert.deepEqual(json,{epoch:3,snapshot:5700,comparison:'effective',users:1,differences:[row,row]});
  const changed={...row,old_host:'before.example',new_host:'192.0.2.21'};
  assert.ok(migration.matchesDifference(changed,'BEFORE',''));
  assert.ok(migration.matchesDifference(changed,'192.0.2.21',''));
  assert.deepEqual(JSON.parse(migration.migrationData(report,'effective',[changed])).differences,[changed]);
  assert.deepEqual(JSON.parse(migration.migrationData(report,'effective',[{...row,old_host:'scheme://private',new_host:'secret@example.org'}])).differences,[row]);
});

test('bulk review reconstructs exact node lists without aliasing different sets or accepting missing references',()=>{
  const a={user:101,node_set:1,nodes:null},b={user:102,node_set:2,nodes:null};
  const sets=[['node A','node B'],['node C']];
  const rows=model.expandImpactNodes([a,b,{...a,user:103}],sets);
  assert.equal(rows[0].nodes,rows[2].nodes);
  assert.deepEqual(rows[1].nodes,['node C']);
  assert.equal(rows[2].user,103);
  assert.equal(a.nodes,null);
  for(const bad of [0,-1,3,1.5,'1'])assert.throws(()=>model.expandImpactNodes([{...a,node_set:bad}],sets));
  assert.throws(()=>model.expandImpactNodes([a]));
  assert.throws(()=>model.expandImpactNodes([{...a,nodes:['changed']}],sets));
  assert.throws(()=>model.expandImpactNodes([a],[[42]]));
  assert.deepEqual(model.expandImpactNodes([{user:104,nodes:['old']}]),[{user:104,nodes:['old']}]);
});

test('plain transfers cannot skip observation or assign a confirmed identity',()=>{
  assert.ok(model.canReceive(group));
  for(const override of [
    {role:'stable'},{role:'review'},{role:'whitelist'},{kind:'confirmed'},
    {active:false},{review_at:4},{temporary_host:'x'},
  ])assert.equal(model.canReceive({...group,...override}),false);
});

test('merges are explicit, keep just one selected target and reject incompatible stages',()=>{
  const other={...group,id:18};
  assert.equal(model.mergeProblem([group,other]),'');
  assert.equal(model.mergeProblem([group,{...other,total:0}]),'');
  for(const override of [{policy:'smart'},{role:'stable'},{address:99},{review_at:99},{active:false},{kind:'confirmed'}])
    assert.ok(model.mergeProblem([group,{...other,...override}]));
  assert.ok(model.mergeProblem([{...group,total:0},{...other,total:0}]));
  assert.deepEqual(model.mergeSources([6,8,4,8,4],8),[4,6]);
  assert.throws(()=>model.mergeSources([6,8],7));
  assert.throws(()=>model.mergeSources([6,6],6));
});

test('partial recovery re-previews only verified members and never a conflict or previous restoration',()=>{
  const items=[
    {user:3,bucket:'same'},{user:7,bucket:'changed'},{user:2,bucket:'later'},
    {user:1,bucket:'skipped'},{user:4,bucket:'conflict'},{user:3,bucket:'conflict'},
  ];
  assert.deepEqual(model.eligibleForRestore(items),[2,7]);
  assert.deepEqual(model.eligibleForRestore([{user:1,bucket:'conflict'}]),[]);
});

test('pasting is limited to whole scope or valid members and only verified IDs are retained',()=>{
  const base={address:12,hours:24,page:2,size:50};
  assert.equal(model.canPasteSelection(base),true);
  assert.equal(model.canPasteSelection({...base,valid:1}),true);
  for(const change of [{address:0},{address:undefined},{group:8},{user:9},{source:'default'},{rule:1},
      {host:'site.example'},{filter:'default'},{filter:'actual'},{q:'42'},{ua:''},{unbound:1},{all:1}]){
    assert.equal(model.canPasteSelection({...base,...change}),false);
  }
  const items=['8','7','6','seven@example.org'];
  const result={ids:[8,7],missing:['6'],assigned:1};
  assert.deepEqual(model.checkedSelection(result,items),{...result,ids:[7,8]});
  assert.deepEqual(model.checkedSelection({ids:[],missing:items,assigned:0},items),{ids:[],missing:items,assigned:0});
  for(const change of [{ids:[7,7]},{ids:['7']},{ids:[0]},{assigned:-1},{assigned:3},
      {missing:null},{missing:['alien']},{missing:['6','6']},{ids:[],assigned:0}]){
    assert.throws(()=>model.checkedSelection({...result,...change},items),/选人结果不完整/);
  }
  assert.equal(model.selectionLimit,50000);
});

test('event search includes source groups without confusing a global rule number with a group',()=>{
  const event={id:99,group:2089,source_groups:[311],action:'split'};
  for(const term of ['#99','#2089','311','#311'])assert.ok(model.eventMatches(event,term));
  assert.equal(model.eventMatches(event,'31'),false);
  assert.ok(model.eventMatches({...event,action:'merge',source_groups:[514,311,312]},'#311'));
  assert.equal(model.eventMatches({...event,group:311,action:'insider'},'#311'),false);
  assert.equal(model.eventMatches({...event,action:'insiderDelete'},'#311'),false);
  assert.ok(model.eventMatches({...event,action:'restore',event:12},'#12'));
});

test('maintenance preserves the ordinary host and accepts only a different temporary host',()=>{
  const held={...group,review_at:20,host:'a.example.org',normal_host:'a.example.org'};
  const temporary={...held,host:'new.example.org',temporary_host:'new.example.org'};
  for(const item of [held,temporary]){
    assert.match(model.temporaryHostProblem(item,' A.EXAMPLE.org. '),/常用/);
    assert.ok(model.temporaryHostProblem(item,'  '));
    assert.equal(model.temporaryHostProblem(item,'safe.example.org'),'');
  }
  assert.match(model.temporaryHostProblem(temporary,'NEW.example.org'),/当前/);
  assert.match(model.temporaryHostProblem({...temporary,host:'[2001:db8::1]'},'2001:0db8:0::1'),/当前/);
});

test('manual selection normalizes exact ID and mailbox inputs and drops invalid numeric keys',()=>{
  const raw='42，a@Example.org; 42、A@example.ORG\r\n88； 90';
  assert.deepEqual(model.parseSelection(raw),{items:['42','a@example.org','88','90'],duplicates:2});
  assert.deepEqual(model.normalizedIDs([42,-2,0,7,NaN,7,1.2,2**53]),[7,42]);
});

test('full subscription modes distinguish append, host with extra nodes and replacement',()=>{
  const form={id:7,name:'  指定  ',host:' a.example.org ',extra_nodes:['  node-1 ','','node-2 '],
    enabled:true,match_user_ids:[' 19','19'],match_user_id_ranges:['110-130'],
    members:['legacy'],sort:0,actor:432,unrelated:true};
  const host=model.normalizeInsider(form,'host');
  assert.deepEqual(host,{id:7,name:'指定',enabled:1,host:'a.example.org',match_user_ids:['19'],
    match_user_id_ranges:['110-130'],extra_nodes:['node-1','node-2'],extra_nodes_position:'before'});
  assert.equal(model.insiderMode(host),'host');
  for(const mode of ['replace','append']){
    const rule=model.normalizeInsider(form,mode);
    assert.equal(model.insiderMode(rule),mode);
    assert.equal(rule.host,'');
    assert.equal(rule.extra_nodes_position,mode==='replace'?'replace':'before');
  }
  assert.equal(model.normalizeInsider({...form,enabled:false},'host').enabled,0);
  assert.throws(()=>model.normalizeInsider({...form,host:' '},'host'));
  assert.throws(()=>model.normalizeInsider({...form,extra_nodes:[]},'replace'));
  assert.throws(()=>model.normalizeInsider({...form,extra_nodes:[]},'append'));
  assert.throws(()=>model.normalizeInsider({...form,match_user_ids:[],match_user_id_ranges:[]},'host'));
  assert.throws(()=>model.normalizeInsider({...form,name:''},'host'));
  assert.throws(()=>model.normalizeInsider({...form,match_user_ids:Array.from({length:5001},(_,i)=>String(i+1))},'host'));
});

test('global rule lookup distinguishes exact user ID, ID intervals and rule numbers',()=>{
  const row={id:42,name:'名单',host:'a.example.org',match_user_ids:['3'],match_user_id_ranges:['100-200']};
  for(const query of ['#42','3','100','115','200','A.EXAMPLE','名单'])assert.equal(model.matchRule(row,query),true);
  for(const query of ['#3','#115','42','201','99'])assert.equal(model.matchRule(row,query),false);
});

test('same address can represent multiple sources, preserve rule and group identity for drilldown',()=>{
  const base={address:9,source:'group',host:'a.example.org',group:4,rule:0};
  const lines=[{...base,node:'a'},{...base,node:'b'},{...base,group:14},{...base,address:10},
    {...base,rule:42,source:'extra'},{...base,rule:42,source:'insider'},{...base,unknown:true}];
  const groups=model.collapsedDecisions(lines);
  assert.deepEqual(groups[0].map(r=>r.node),['a','b']);
  assert.equal(groups.length,6);
  assert.deepEqual(model.referenceMemberQuery(base),{address:9,group:4,source:'group',rule:undefined,host:'a.example.org'});
  assert.deepEqual(model.addressSummaryQuery(base.host),{address:0,host:base.host,valid:1,hours:24,size:1});
  assert.equal(model.referenceMemberQuery({...base,rule:42,source:'extra'}).rule,42);
  assert.equal(model.referenceMemberQuery({...base,address:0,source:'default'}).unbound,1);
  assert.equal(model.addressSummaryQuery(base.host).unbound,undefined);
});

test('independent nodes keep their own scope even under a global override',()=>{
  const unbound={source:'insider',address:0,host:'entry.example.org',reason:'指定地址',node:'v2node-10'};
  const independent={...unbound,independent:true,node:'v2node-1'};
  assert.equal(model.decisionScope(unbound,[]),'未绑定');
  assert.equal(model.decisionScope(independent,[]),'独立节点');
  assert.equal(model.decisionScope({...independent,source:'extra'},[]),'额外内容');
  assert.equal(model.decisionScope({...unbound,address:3},[{id:3,name:'9929'}]),'9929');
  assert.equal(model.collapsedDecisions([unbound,independent]).length,2);
  const node={type:'v2node',id:10,host:'example.org',port:443,name:'us-1',internal:'demo-private'};
  assert.equal(model.searchManagedNode(node,'#v2node-1'),false);
  assert.equal(model.searchManagedNode(node,'demo-private'),false);
  for(const term of ['us-1','#V2NODE-10','EXAMPLE.ORG','443'])assert.equal(model.searchManagedNode(node,term),true);
});

test('absence of editable binding is different from an intentional unbind',()=>{
  const data={name:'node',entry_group_id:123,entry_group_ids:[123,124],entry_group_names:['demo'],
    independent_entry:false,address_group_id:'7'};
  assert.deepEqual(model.managedPayload(data,7,true),{name:'node'});
  assert.deepEqual(model.managedPayload(data,4,false),{name:'node'});
  assert.deepEqual(model.managedPayload(data,4,true),{name:'node',address_group_id:7});
  assert.deepEqual(model.managedPayload({...data,address_group_id:null},7,true),{name:'node',address_group_id:null});
  assert.deepEqual(model.managedPayload({...data,address_group_id:null},7,false),{name:'node'});
  assert.deepEqual(model.managedPayload({...data,address_group_id:null},undefined,true),{name:'node'});
  assert.deepEqual(model.managedPayload({name:'node'},7,true),{name:'node'});
  assert.equal(data.entry_group_id,123);
});

test('client entry edits retain hidden associations in original order without exposing them as choices',()=>{
  const row={members:[1,2,3,4].map(server_id=>({server_type:'vmess',server_id}))};
  const visible=new Set(['vmess:1','vmess:3','vmess:5']);
  assert.deepEqual(clients.normalizeEntryForVisibleMembers(row,visible).members,['vmess:1','vmess:3']);
  assert.deepEqual(clients.retainHiddenMembers(row,visible,['vmess:3','vmess:5','vmess:7','vmess:3']),
    ['vmess:2','vmess:3','vmess:4','vmess:5']);
  assert.deepEqual(clients.retainHiddenMembers(row,visible,[]),['vmess:2','vmess:4']);
  assert.deepEqual(clients.retainHiddenMembers(undefined,visible,['vmess:3']),['vmess:3']);
});

test('command preview is validated independently of server errors before any submission',()=>{
  const command={action:'move'};
  const good={revision:'approved',action:'move',committed:false,id:0,changed:1,same:1,
    later:1,skipped:1,conflicts:0,total:3,blocked:[],warnings:[],
    items:['changed','same','later','skipped'].map((bucket,i)=>({user:i+1,bucket}))};
  assert.deepEqual(model.commandResponse(good,command,false),good);
  assert.equal(model.canSubmit(good,false,false),true);
  assert.equal(model.canSubmit(good,true,false),false);
  assert.equal(model.canSubmit({...good,warnings:['共享']},false,false),false);
  assert.equal(model.canSubmit({...good,warnings:['共享']},false,true),true);
  for(const bad of [{revision:''},{blocked:['当前地址不可用']},{conflicts:3},{committed:true}])
    assert.equal(model.canSubmit({...good,...bad},false,true),false);
  for(const bad of [{revision:''},{action:'serverDelete'},{changed:3},{items:[]},
    {items:good.items.map(row=>({...row,user:4}))},{items:[{user:-1,bucket:'skipped'}]},
    {committed:true},{total:'3'},{warnings:'异常'}]) {
    assert.throws(()=>model.commandResponse({...good,...bad},command,false));
  }
  assert.throws(()=>model.commandResponse(good,command,true));
  const committed={...good,id:45,committed:true};
  assert.deepEqual(model.commandResponse(committed,command,true),committed);
  const blocked={...good,revision:'',blocked:['请检查'],items:[]};
  assert.deepEqual(model.commandResponse(blocked,command,false),blocked);
});

test('only unknown health or a shared reference offers a manual review, never failure evidence',()=>{
  assert.deepEqual(model.verificationOptions({blocked:['当前入口有近期失败证据']},{}),{health:false,shared:false});
  assert.deepEqual(model.verificationOptions({blocked:['目标健康未知，需要人工核实']},{}),{health:true,shared:false});
  assert.deepEqual(model.verificationOptions({blocked:['请先确认允许共用该地址']},{}),{health:false,shared:true});
  assert.deepEqual(model.verificationOptions({blocked:[]},{accept_unknown:true,shared:true}),{health:true,shared:true});
});

test('route reads and writes put authorization in headers and preserve the explicit global scope',async(t)=>{
  const api=await readTS('lib/api.ts');
  const calls=[];
  const fake='test-only';
  const original={window:globalThis.window,location:globalThis.location,localStorage:globalThis.localStorage,fetch:globalThis.fetch};
  t.after(()=>{
    for(const [key,value] of Object.entries(original)){
      if(value===undefined) delete globalThis[key];
      else globalThis[key]=value;
    }
  });
  globalThis.location={pathname:'/admin/server/manage'};
  globalThis.window={settings:{secure_path:'admin'}};
  globalThis.localStorage={getItem:key=>key==='forest_admin_auth_data'?fake:null};
  globalThis.fetch=async(url,options)=>{
    calls.push({url,options});
    return {ok:true,status:200,text:async()=>'{"data":{}}'};
  };
  await api.apiGet('/server/routePlan/members',{address:0,host:'app.example.org',valid:1});
  await api.apiGet('/server/routePlan/members',{user:12,ua:''},{keepEmpty:true});
  await api.apiJsonPost('/server/routePlan/command',{mode:'preview',action:'scope',name:'A'});
  await api.apiJsonPost('/server/routePlan/selection',{address:8,valid:true,items:['16','bob@example.org']});
  assert.equal(calls.length,4);
  for(const {url,options} of calls){
    assert.doesNotMatch(url,/auth_data|test-only/);
    assert.equal(options.headers.Authorization,fake);
    assert.doesNotMatch(options.body||'',/auth_data|test-only/);
  }
  assert.match(calls[0].url,/members\?address=0&host=app.example.org&valid=1/);
  assert.match(calls[1].url,/members\?user=12&ua=$/);
  assert.equal(calls[2].options.method,'POST');
  assert.deepEqual(JSON.parse(calls[2].options.body),{mode:'preview',action:'scope',name:'A'});
  assert.match(calls[3].url,/\/server\/routePlan\/selection$/);
  assert.equal(calls[3].options.method,'POST');
  assert.deepEqual(JSON.parse(calls[3].options.body),{address:8,valid:true,items:['16','bob@example.org']});
});

test('monitor port lists distinguish untouched from cleared, exclude the primary, enforce bounds and deduplicate',()=>{
  assert.equal(model.parseAdditionalPorts(undefined,443),undefined);
  assert.deepEqual(model.parseAdditionalPorts([],443),[]);
  assert.deepEqual(model.parseAdditionalPorts(['1',8122,'8122','65535'],443),[1,8122,65535]);
  for(const invalid of ['443',0,-1,65536,'1e3','1.1','abc',true]){
    assert.throws(()=>model.parseAdditionalPorts([invalid],443));
  }
  assert.throws(()=>model.parseAdditionalPorts(Array.from({length:65},(_,i)=>i+1),443));
});
