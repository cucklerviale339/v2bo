import React,{useState} from 'react';
import {Alert,Checkbox,Form,Input,InputNumber,Modal,Select,Switch} from 'antd';
import {actionName,canReceive,count,groupName,memberKind,mergeSources,policyLabels,promotionLabels,scopeName,sitePromotion,stageLabels,stageTargets,temporaryHostProblem,time} from './model';
import type {Action,Board,Command,Policy,PromotionPolicy,StageRole} from './model';
import type {EditCommand} from './Members';
import type {Review} from './Review';

const noteRequired:Action[]=['mark','dismiss','restore','temporary','hold','resume','return','keep','extend','split','stageMove'];
const policyChoices=(Object.keys(policyLabels) as Policy[]).map(value=>({value,label:policyLabels[value]}));
const policyNotes:Record<Policy,string>={
  fixed:'保留监控。只允许管理员手动调整分配和入口。',
  failover:'允许临时切换到可用入口，成员名单保持不变。',
  smart:'根据实际下发和监控证据自动处理。仍受全站及所选范围的开关限制。',
};

export default function GroupEditor({intent,board,review,close}:{
  intent:EditCommand;board:Board;review:Review;close:()=>void;
}) {
  const {checkTransfer,description,...command}=intent;
  const {action,address,group,users,groups}=command;
  const [approved,setApproved]=useState(false);
  const [stage,setStage]=useState<StageRole|'ordinary'>('ordinary');
  const emptyCreate=action==='create' && !users?.length && !groups?.length && !group;
  const stageCreate=emptyCreate && stage!=='ordinary';
  const [form]=Form.useForm();
  const [error,setError]=useState('');
  const target=Form.useWatch('target',form) ?? command.target;
  const selectedPolicy=(Form.useWatch('policy',form)||command.policy||'fixed') as Policy;
  const feedback=address===0 && ['feedbackCreate','feedbackAdd','feedbackRemove','rename','host'].includes(action);
  const sameScope=(feedback?board.feedback||[]:board.groups).filter(g=>g.active && g.address===address);
  const local=board.scopes.find(s=>s.id===address);
  const promotionOptions:PromotionPolicy[]=address?['inherit','paused']:['observation','all','paused'];
  const promotion=sitePromotion(board);
  const promotionHelp=address?'全站设置为「'+promotionLabels[promotion]+'」。本范围可暂停或跟随全站。':
    '仅观察组模式保留稳定组当前阶段，并跳过名单冻结的组。选择所有符合条件的组后，稳定组也可继续晋级。';
  const current=sameScope.find(g=>g.id===group);
  const receiver=sameScope.find(g=>g.id===target);
  const targetOptions=action==='stageMove'?stageTargets(sameScope,current).map(g=>({
    label:memberKind(g)+' · '+groupName(g)+' · '+g.host,value:g.id,
  })):sameScope
    .filter(g=>action==='merge'?groups.includes(g.id) && !sameScope.some(x=>x.id!==g.id && groups.includes(x.id) && !x.total):
      action==='settings'?(canReceive(g)&&g.policy==='smart'&&!g.manual_only)||g.id===command.target:canReceive(g)&&g.id!==group)
    .map(g=>({label:groupName(g)+' · '+g.host, value:g.id}));
  const hasHost=['temporary','host','create','split','merge','nodeHost','feedbackCreate'].includes(action);
  const hasHours=['temporary','hold','extend'].includes(action);
  const replacingTemporary=action==='temporary' && !!current?.review_at;
  const hasName=['create','rename','split','scope','feedbackCreate'].includes(action);
  const hasPolicy=!stageCreate && ['create','policy'].includes(action);
  const name=scopeName(address,board.scopes);
  const title=action==='scope'?(address?'重命名节点地址组':'新建节点地址组'):
    replacingTemporary?(current?.temporary_host?'更换临时入口':'切换临时入口'):
    action==='move' && group?'转移成员':actionName(action);
  const currentChoices=(groups||[]).map(id=>sameScope.find(g=>g.id===id)).filter(Boolean);
  const objectHint=[
    address ? '节点范围 '+name:feedback?'全站反馈':action==='promotion'?'全站自动晋级':'',
    current ? groupName(current)+' · '+current.host:'',
    groups?.length?currentChoices.map(g=>groupName(g)).join('、'):'',
    users?.length?'已选 '+count(users.length)+' 人':'',
    command.event?'事件 #'+command.event:'',
    command.nodes?.length?'已选 '+count(command.nodes.length)+' 个节点':'',
  ].filter(Boolean).join('　');
  const submit=async()=>{
    setError('');
    try {
      const values=await form.validateFields();
      const draft:Command={...command,...values};
      for(const key of ['name','host','note'] as const) if(typeof draft[key]==='string')draft[key]=draft[key].trim();
      if(stageCreate){
        if(!draft.note)throw new Error('请填写新建阶段组的原因');
        draft.action='stageCreate';
        draft.policy=stage;
      }
      if(action==='stageMove' && (!draft.note || !targetOptions.some(g=>g.value===draft.target))){
        throw new Error('请选择同一范围内的稳定组或老实人组，并填写调整原因');
      }
      if(action==='promotion' && !promotionOptions.includes(draft.policy as PromotionPolicy))throw new Error('请核对自动晋级设置');
      if(action==='temporary' && current){
        const issue=temporaryHostProblem(current,draft.host);
        if(issue)throw new Error(issue);
      }
      if(action==='merge')draft.groups=mergeSources(command.groups,draft.target);
      if(action==='settings' && !draft.target) draft.target=0;
      if(checkTransfer && !approved)throw new Error('请确认已有分配的成员也要转入');
      const to=draft.target && receiver?'转入 '+groupName(receiver)+' · '+receiver.host:'';
      const toHost=draft.host?'新地址 '+draft.host:'';
      const newName=draft.name?(action==='scope'?'地址组 ':'组名 ')+draft.name:'';
      const policy=stageCreate?stageLabels[stage]+' · 自动处理':draft.policy && (action==='promotion'?promotionLabels[draft.policy as PromotionPolicy]:policyLabels[draft.policy as Policy]);
      const deadline=draft.hours?(action==='extend'?'延期 ':'复核时长 ')+draft.hours+' 小时':'';
      const enabled=draft.enabled==null?'':(draft.enabled?'开启':'暂停')+(action==='settings'?'本范围自动处理':'全站自动处理');
      const receive=action==='settings'?(receiver?'指定接收组 '+groupName(receiver):'不自动接收新用户'):to;
      const summary=[description||objectHint,replacingTemporary?'保留常用入口 '+current.normal_host:'',receive,toHost,newName,policy,deadline,enabled].filter(Boolean).join('　');
      review(draft,summary,close);
    } catch(e) {
      if(e instanceof Error)setError(e.message);
    }
  };
  return <Modal open title={title} onCancel={close} onOk={submit} okText="预览影响" width={560}
    className="rp-modal" zIndex={1340} maskClosable={false}>
    {!!(description||objectHint) && <div className="rp-review-caption rp-wrap">{description||objectHint}</div>}
    <Form form={form} layout="vertical" requiredMark="optional" initialValues={{
      ...command,...(hasHours?{hours:command.hours||24}:{}),
      ...(replacingTemporary?{hours:undefined,note:'',host:''}:{}),
      ...(hasPolicy?{policy:command.policy||'fixed'}:{}),
    }}>
      {emptyCreate && <Form.Item label="分组阶段" extra={stageCreate?
        '先创建空组，策略为自动处理。成员通过人工调整阶段或符合条件的自动流程加入。':undefined}>
        <Select value={stage} onChange={setStage} options={[
          {value:'ordinary',label:'普通组'},
          {value:'stable',label:stageLabels.stable},
          {value:'whitelist',label:stageLabels.whitelist},
        ]}/>
      </Form.Item>}
      {feedback && <div className="rp-review-caption">{action==='feedbackRemove'?
        '仅退出反馈组。仍有效的范围分组继续生效，未分配节点走节点默认地址。内鬼规则仍优先。':
        '反馈组只由人工维护。反馈入口优先于各范围分组，适用于含未绑定节点在内的普通节点，保留原分组，跳过独立节点。'}</div>}
      {action==='stageMove' && <Form.Item name="target" label="转入阶段组" rules={[{required:true,message:'请选择稳定组或老实人组'}]}
        extra="仅调整本范围。反馈中、已确认限制或待复核的成员需先处理。请核对目标阶段及入口。">
        <Select options={targetOptions} showSearch optionFilterProp="label" placeholder="选择同一范围内的稳定组或老实人组"/>
      </Form.Item>}
      {action==='promotion' && <>
        <Form.Item name="policy" label={address?'本范围自动晋级':'全站自动晋级'} extra={promotionHelp} rules={[{required:true,message:'请选择晋级方式'}]}>
          <Select options={promotionOptions.map(value=>({value,label:promotionLabels[value]}))}/>
        </Form.Item>
        <div className="rp-review-caption">
          <div>本次设置仅影响自动晋级，原有接收、监控和故障处理设置保持不变。</div>
          <div className="rp-sub">{!board.auto_enabled?'全站自动处理已暂停。':address && !local?.enabled?'本范围自动处理已暂停。':'仅在已开启自动处理的范围执行。'}
            {board.snapshot?'当前为快照，自动处理已暂停。':''}人工调整阶段仍需单独预览。</div>
        </div>
      </>}
      {action==='move' && <Form.Item name="target" label="目标分组" rules={[{required:true,message:'请先选择目标组'}]}>
        <Select options={targetOptions} showSearch optionFilterProp="label" placeholder="选择同一范围内的组" disabled={!!command.target}/>
      </Form.Item>}
      {action==='merge' && <Form.Item name="target" label="保留哪个组" rules={[{required:true,message:'请选择保留组'}]}
        extra="其他组全部在册成员一起转入，空出的源组将归档。">
        <Select options={targetOptions} placeholder="选择要保留的组号、入口与策略"/>
      </Form.Item>}
      {hasName && <Form.Item name="name" label={action==='scope'?'节点地址组名称':'分组名称'} rules={[{required:action!=='split',whitespace:true,message:'请填写名称'}]}>
        <Input autoFocus maxLength={100} placeholder={action==='scope'?'例如 9929':feedback?'例如 线路反馈':'例如 常用组 A'}/>
      </Form.Item>}
      {replacingTemporary && <div className="rp-review-caption rp-wrap">
        常用入口 <strong>{current.normal_host}</strong> 保持不变。本次从现在起重新计算复核时间，请填写新的时长和原因。
      </div>}
      {hasHost && <Form.Item name="host" label={action==='temporary'?'临时入口':action==='nodeHost'?'新默认地址':action==='merge'?'同时更换保留组的入口':'入口地址'}
        extra={action==='merge'?'留空沿用保留组入口。填写后保留组的原成员也会受到影响。':action==='nodeHost'?'仅支持普通地址，带条件的配置需单独编辑。':'只调整分组引用，不修改域名解析。'}
        rules={[{required:action!=='merge',whitespace:true,message:'请填写目标地址'}]}>
        <Input autoFocus={!hasName} placeholder={action==='merge' && receiver ? receiver.host:'域名或 IP'}/>
      </Form.Item>}
      {hasPolicy && <Form.Item name="policy" label="处理策略" extra={policyNotes[selectedPolicy]} rules={[{required:true}]}>
        <Select options={policyChoices}/>
      </Form.Item>}
      {hasHours && <Form.Item name="hours" label={action==='extend'?'延期时长':'复核时间'} extra="到期提醒管理员复核，不会自动回到故障入口。" rules={[{required:true}]}>
        <InputNumber min={1} max={168} precision={0} placeholder="1 至 168" addonAfter="小时后" />
      </Form.Item>}
      {action==='settings' && <>
        <Form.Item name="enabled" label="本范围自动处理" valuePropName="checked"
          extra={board.auto_enabled?'各成员组按自己的策略执行。':'全站自动处理已暂停。恢复后才会执行此范围的策略。'}>
          <Switch checkedChildren="开" unCheckedChildren="关"/>
        </Form.Item>
        <Form.Item name="target" label="新用户接收组" extra="仅接收开启后新注册且首次开通的成员。已有账号、续订和主动解除者不会重新分组。维护中的接收组可随范围暂停。">
          <Select options={[{value:0,label:'不自动接收，沿用节点默认'},...targetOptions]}/>
        </Form.Item>
      </>}
      {action==='automatic' && <Form.Item name="enabled" label="全站自动处理" valuePropName="checked"
        extra="作用于已开启自动处理的范围。暂停后仍可监控、手工保通和管理成员。">
        <Switch checkedChildren="开" unCheckedChildren="关"/>
      </Form.Item>}
      {action==='release' && <p>仅解除本范围的分配。其他范围、全站反馈和内鬼规则保持不变。</p>}
      {action==='scopeArchive' && <p>保留变更历史，仅归档没有分组及活动依赖的节点地址组。</p>}
      {action==='restore' && <p>按当时的归属逐人核对，保留之后的人工调整。如有冲突，可选择仅恢复能核实的人。</p>}
      {action==='mark' && <p>将本次异常归因为服务器故障，保留后续人工变更。请再核对受影响的分配。</p>}
      {action==='dismiss' && <p>保留现有分配并结束复核。请确认未恢复的成员已有明确去向。</p>}
      {action==='extend' && current?.review_at>0 && <p>原复核时间　{time(current.review_at)}</p>}
      {action==='keep' && <p>将当前临时入口设为常用，原常用入口不再作为回切目标。</p>}
      {action==='return' && <p className="rp-wrap">拟回切至　<strong>{current?.normal_host}</strong></p>}
      {action==='resume' && <p>重新按当前策略判断，接管期间的旧操作不会补跑。</p>}
      <Form.Item name="note" label="操作说明" rules={[{required:stageCreate||noteRequired.includes(action),whitespace:true,message:'请填写操作原因'}]}>
        <Input.TextArea rows={2} maxLength={240} showCount placeholder="便于后续核对变更与恢复"/>
      </Form.Item>
      {checkTransfer && <Checkbox checked={approved} onChange={e=>setApproved(e.target.checked)}>
        如所选用户已经在本范围的其他组，允许一起转入。目标组原有成员不会重复加入。
      </Checkbox>}
      {!!error && <Alert type="error" showIcon message={error}/>}
    </Form>
  </Modal>;
}
