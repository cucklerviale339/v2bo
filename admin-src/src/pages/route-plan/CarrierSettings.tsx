import React,{useState} from 'react';
import {Button,Drawer,Select,Table} from 'antd';
import {useRouteQuery,Wait} from './data';
import {probeCarriers} from './model';
import type {ProbeCarrier} from './model';
import {useReview} from './Review';

const choices=probeCarriers.map(value=>({value,label:value||'未设置'}));

export default function CarrierSettings() {
  const [open,setOpen]=useState(false);
  const result=useRouteQuery('board',{},open);
  const review=useReview(()=>result.refresh());
  const update=(probe:ProbeCarrier,name:ProbeCarrier['carrier'])=>{
    if(name===probe.carrier)return;
    review.launch({action:'carrier',target:probe.id,name},
      probe.name+' · 探针 #'+probe.id+'　'+(probe.carrier||'未设置')+' → '+(name||'未设置'));
  };
  return <>
    <Button onClick={()=>setOpen(true)}>探针运营商</Button>
    {open && <Drawer title="探针运营商" open width={540} className="rp-drawer" onClose={()=>setOpen(false)}>
      {!result.data?<Wait {...result}/>:<div className="rp-stack">
        <div>请按探针实际接入网络选择。多个入口同时异常时，系统会参考同一运营商的其他探针，辅助判断线路故障。</div>
        <div className="rp-sub">仅电信、联通、移动分别参与同网判断。选择“未设置”可清除原有归属。每次变更均需预览并确认。</div>
        <Table<ProbeCarrier> size="middle" rowKey="id" dataSource={result.data.carriers||[]}
          pagination={{pageSize:12,showSizeChanger:false,hideOnSinglePage:true}}
          locale={{emptyText:'暂无探针，可先在探针页创建'}}
          columns={[
            {title:'探针',render:(_,r)=><div className="rp-wrap">{r.name} <span className="rp-sub">#{r.id}</span></div>},
            {title:'运营商',width:160,render:(_,r)=><Select<ProbeCarrier['carrier']> aria-label={r.name+' #'+r.id+' 运营商'}
              options={choices} value={r.carrier||''} style={{width:'100%'}} onChange={name=>update(r,name)}/>},
          ]}/>
      </div>}
    </Drawer>}
    {review.dialog}
  </>;
}
