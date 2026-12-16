import React, { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react';
import { Alert, Button, Spin } from 'antd';
import { apiGet, apiJsonPost } from '../../lib/api';
import type { RoutingState, Command, Board, Members, MemberQuery, Preview, ChangeDetails } from './model';
import {checkedSelection,commandResponse,expandImpactNodes,selectionLimit,type SelectionResult} from './model';
import type {MigrationReport} from './migrationModel';
import './routePlan.css';

const root = '/server/routePlan/';
export const RoutePlanContext = createContext<RoutingState|null>(null);
export const useRouting = () => useContext(RoutePlanContext)?.enabled === true;
export const errorMessage = (reason:unknown) => reason instanceof Error && reason.message ? reason.message : '请求失败，请重试';

type Endpoints = {
  state: RoutingState;
  board: Board;
  members: Members;
  change: ChangeDetails;
  migration: MigrationReport;
};
type Queries = {
  state: Record<string,never>;
  board: {address?:number;q?:string;history?:number;group?:number};
  members: MemberQuery;
  change: {id:number};
  migration: Record<string,never>;
};
function payload<T>(response: {data?:T}) {
  if(!response || typeof response.data!=='object' || !response.data || Array.isArray(response.data))
    throw new Error('没有收到有效结果，请刷新后重试');
  return response.data;
}
export async function readRoute<K extends keyof Endpoints>(kind:K,query:Queries[K],signal?:AbortSignal):Promise<Endpoints[K]> {
  const raw=await apiGet(root+kind,query,{signal,cache:'no-store',keepEmpty:true});
  if(kind==='migration' && raw?.data===null)return {} as Endpoints[K];
  const data=payload<Record<string,unknown>>(raw);
  if((kind==='state'||kind==='board') && typeof data.enabled!=='boolean') throw new Error('无法确认分配状态，请刷新重试');
  if(kind==='board' && data.enabled!==true) throw new Error('分配方式已经变化，请重新打开管理后台');
  if(kind==='members' && !Number.isSafeInteger(data.total)) throw new Error('成员数量读取异常，请刷新重试');
  if(kind==='change' && !data.change) throw new Error('找不到这条变更记录');
  const arrays=kind==='board'?['groups','feedback','scopes','nodes','changes','issues','insiders','references','events','carriers']:kind==='members'?['items','ids']:kind==='change'?['items']:[];
  for(const key of arrays){
    if(data[key]==null) data[key]=[];
    if(!Array.isArray(data[key])) throw new Error('列表数据格式异常，请刷新重试');
  }
  if(kind==='change'){
    const detail=data as unknown as ChangeDetails;
    detail.items=expandImpactNodes(detail.items,detail.node_sets);
  }
  return data as unknown as Endpoints[K];
}

// Changing the query immediately hides previous results. A slow response must never move a
// member, open an event or populate a dialog under another address scope.
export function useRouteQuery<K extends keyof Endpoints>(kind:K,query:Queries[K],enabled=true) {
  const [version,setVersion]=useState(0);
  const [result,setResult]=useState<{key:string;value?:Endpoints[K];error?:string}>();
  const params=JSON.stringify(query);
  const key=(enabled?kind:'off')+':'+params+':'+version;
  const serial=useRef(0);
  const refresh=useCallback(()=>setVersion(old=>old+1),[]);
  useEffect(()=>{
    const controller=new AbortController();
    const seq=++serial.current;
    if(!enabled){setResult(undefined);return;}
    readRoute(kind,JSON.parse(params),controller.signal).then(value=>{
      if(!controller.signal.aborted && serial.current===seq) setResult({key,value});
    }).catch(reason=>{
      if(!controller.signal.aborted && serial.current===seq) setResult({key,error:errorMessage(reason)});
    });
    return ()=>controller.abort();
  },[key,kind,enabled,params]);
  const fresh=enabled && result?.key===key;
  return {loading:enabled && !fresh,data:fresh?result?.value:undefined,error:fresh?result?.error:undefined,refresh};
}

export function Wait({error,refresh}:{error?:string;refresh:()=>void}) {
  return <div className="rp-wait">
    {error ? <Alert type="error" showIcon message={error} action={<Button onClick={refresh}>重试</Button>}/> :
      <Spin aria-label="加载中"/>}
  </div>;
}

export async function readSelection(address:number,valid:boolean,items:string[],feedback=false) {
  if(!Number.isSafeInteger(address) || (feedback?address!==0:address<=0) || !items.length || items.length>selectionLimit)
    throw new Error('请选择节点范围并核对名单数量');
  const response=await apiJsonPost(root+'selection',{address,valid,items,...(feedback?{feedback:true}:{})});
  return checkedSelection(payload<SelectionResult>(response),items);
}

export function requestID(){
  const b=new Uint8Array(16);
  crypto.getRandomValues(b);
  return 'rp-'+Array.from(b,v=>v.toString(16).padStart(2,'0')).join('');
}
export async function sendCommand(command:Command,confirmed?:{revision:string;request:string}) {
  const raw=await apiJsonPost(root+'command',{...command,...confirmed,mode:confirmed?'apply':'preview'});
  const result=payload<Preview>(raw);
  return commandResponse(result,command,!!confirmed);
}
