import React, { useEffect, useRef, useState } from 'react';
import { Alert, Button, Checkbox, Form, Input, InputNumber, Modal, Select, Space, Switch, Table, Tabs, Tag, Tooltip, Typography, message } from 'antd';
import { apiGet, apiJsonPost, apiPut, unwrapData, unwrapList } from '../lib/api';
import DispatchMonitorStatus, { type DispatchMonitorStatusEntry } from './DispatchMonitorStatus';
import { UserEmailSelect } from './AddressPicker';
import '../styles/investigation.css';

type Settings = { enabled: boolean; lifecycle_enabled: boolean; scope: 'all' | 'multi_range'; revision: number; entry_window_minutes: number; global_window_minutes: number; global_max: number };
type OrdinaryEntry = { host: string; address_group_id: number };
type Group = { id: number; root_id: number; parent_id: number; name: string; kind: string; host: string; monitor_id: number; manual_only: boolean; revision: number; reason: string; user_ids: string[]; effective_user_ids?: string[]; excluded_user_ids?: string[]; manual_roster_user_ids?: string[]; no_pull_count: number; confirmed_at?: number; route_scope: 'business' | 'global'; lifecycle_role: 'ordinary' | 'stable' | 'whitelist' | 'review'; normal_since: number; normal_observed_at: number; member_count: number; valid_subscription_count: number; pulled_count: number; policy: 'smart' | 'failover' | 'fixed'; observation_repair_pending?: boolean; promotion_blocked_count?: number; promotion_hold_count?: number; confirmation_proof?: { version?: number; user_id?: number; first_failure_at?: number }; ordinary_entry?: OrdinaryEntry };
type AddressGroup = { id: number; name: string; enabled: number | boolean };
type GroupEdit = Group & { stop_admission?: boolean; member_ids: string[]; ordinary_host?: string; ordinary_address_group_id?: number };
const canEditOrdinaryEntry = (g?: Group) => g?.route_scope === 'business' && (g.lifecycle_role === 'stable' || g.lifecycle_role === 'whitelist');
const canEditMembers = (g?: Group) => g?.manual_roster_user_ids !== undefined || canEditOrdinaryEntry(g);
const editableMemberIDs = (g?: Group) => g?.manual_roster_user_ids ?? g?.user_ids ?? [];
const parseMemberIDs = (value: string[] = []) => [...new Set(value.map(id => id.trim()).filter(Boolean))];
type Event = { id: number; root_id: number; group_id: number; kind: string; first_failure_at: number; created_at: number; payload: { before?: Group; pulled_ids?: number[]; unpulled_ids?: number[]; recent_ids?: number[]; older_ids?: number[]; recent_window_minutes?: number; partitions?: { name?: string; group_id: number; user_ids: number[]; kind: string; host: string; merged_into?: number }[]; confirmation?: { version: number; user_id: number }; evidence?: { controls?: Record<string, string[]>; mode?: string; cutoff_source?: string; warnings?: string[] }; reason?: string; host?: string; user_ids?: number[]; after?: any } };
type Monitor = DispatchMonitorStatusEntry & { id: number; host: string; check_port?: number };
const endpoint = '/dns-failover/dispatch-investigation';
const stamp = (v: number) => v ? new Date(v * 1000).toLocaleString() : '—';
const kindName: Record<string, string> = { candidate: '卧底', recent: '120分钟', observation: '观察', confirmed: '实锤内鬼', filtered: '已筛选', branch_fault: '故障已确认 · 待补入口', bisected: '全部拉取 · 已二分', no_pulls: '无人拉取 · 已换入口', started: '开始观察', settings: '设置变更', edited: '人工编辑', confirmed_entry: '人工确认入口', manual_trigger: '人工立即触发' };
Object.assign(kindName, { observation_corrected: '纠正观察组误标', observation_repaired: '观察组补发入口', observation_imported: '承接历史观察', recovered: '整组故障转移', stable_promoted: '进入稳定组', whitelist_promoted: '加入老实人', whitelist_failed_over: '老实人故障转移', whitelist_bisected: '老实人二次故障 · 已二分', whitelist_returned: '复核通过', global_released: '退出全站管理', members_admitted: '接收新增用户', members_moved: '人工移出成员' });
const policyNames = { smart: '智能筛选', failover: '仅故障转移', fixed: '固定下发' };
kindName.confirmation_corrected = '撤销历史实锤误标';
kindName.stage_corrected = '纠正历史晋级';
function memberRanges(ids: string[]) {
 const sorted = [...new Set(ids.filter(id => /^[1-9]\d*$/.test(id)))].map(BigInt).sort((a, b) => a < b ? -1 : a > b ? 1 : 0);
 const ranges: string[] = [];
 for (let i = 0; i < sorted.length; i++) { const first = sorted[i]; let last = first; while (i + 1 < sorted.length && sorted[i + 1] === last + 1n) last = sorted[++i]; ranges.push(first === last ? String(first) : `${first}-${last}`); }
 return ranges.join(', ');
}
const processStates: Record<string, [string, string]> = {
 "维护中，暂停自动处理":["维护中","waiting"],
 '正常观察中': ['观察中', 'active'],
 '等待入口正常后开始观察': ['待入口恢复', 'waiting'],
 '等待入口恢复正常后重新观察': ['待入口恢复', 'waiting'],
 '等待新入口确认正常': ['待入口确认', 'waiting'],
 '新入口尚未确认正常，不按本轮失败筛选': ['待入口确认', 'waiting'],
 '等待连续超时满 10 分钟，或探针结果不一致': ['故障确认中', 'waiting'],
 '等待全部探针新鲜且一致超时': ['待探针确认', 'waiting'],
 '等待全部探针新鲜且一致检测失败': ['待故障确认', 'waiting'],
 '等待当前连续检测失败满 10 分钟，原观察数据保留': ['故障计时中', 'waiting'],
 '故障起点不明，保留本轮观察数据，可人工立即触发': ['可人工触发', 'paused'],
 '故障期间存在未知检测空档，可人工立即触发': ['可人工触发', 'paused'],
 '缺少贯穿当前故障确认窗口的独立正常对照入口': ['待正常对照', 'waiting'],
 '连续超时未满 10 分钟，保留本轮首次故障起点': ['超时计时中', 'waiting'],
 '故障起点不明，保留本轮观察数据，暂停处理': ['起点待核实', 'paused'],
 '故障检测记录不连续或与当前配置不一致': ['检测证据不完整', 'paused'],
 '故障期间存在 DNS、取消或未知检测错误，暂停处理': ['检测错误待核实', 'paused'],
 '缺少贯穿故障期间的独立正常对照入口，等待确认': ['待对照确认', 'waiting'],
 '同一原始组及其后代处于频率限制窗口': ['组内限频', 'paused'],
 '达到全局自动处理频率限制': ['全局限频', 'paused'],
 '不在当前生效范围，保留分组和地址，暂停自动处理': ['范围外暂停', 'paused'],
 '监控未启用、探针离线或数据过期': ['监控未就绪', 'paused'],
 '实际下发关系已变化，暂停自动处理': ['下发已变更', 'paused'],
 '下发规则发生变化，等待重新确认': ['待规则确认', 'waiting'],
 '故障起点早于有效观察期': ['等待新一轮', 'waiting'],
 '探针会话重置中': ['探针重置中', 'waiting'],
 '证据写入曾失败，请恢复正常后重新观察': ['记录异常', 'error'],
 '人工编辑后重新观察': ['重新观察', 'waiting'],
 '人工确认入口，重新观察': ['已人工确认', 'active'],
 '新成员加入，重新观察': ['重新观察', 'waiting'],
 '监控配置或会话变更，重新观察': ['重新观察', 'waiting'],
 '证据恢复后重新开始观察': ['重新观察', 'waiting'],
 '本轮无人拉取，成员不变，已更换入口': ['已换入口', 'waiting'],
 '本轮已完成筛选': ['已筛选', 'paused'],
 '老实人自动处理已关闭': ['已暂停', 'paused'],
 '整组已切换健康备用入口': ['已换入口', 'waiting'],
 '全站复核完成': ['复核通过', 'active'],
 '入口仍向组外用户下发，暂停独立稳定观察': ['待名单隔离', 'paused'],
 '稳定，等待全站白名单复核完成': ['稳定', 'active'],
 '历史筛选事件尚未定位实锤，暂停相关成员晋级；继续监控和故障处理': ['观察中·限晋级', 'active'],
 '候选分支追查中，暂停个人晋级计时；继续监控和故障处理': ['暂停计时', 'paused'],
 '阶段入口未确认正常，暂停接收新成员': ['待阶段入口确认', 'waiting'],
 '阶段入口异常，暂停接收新成员': ['阶段入口异常', 'paused'],
 '阶段入口必须与当前入口不同': ['待独立阶段入口', 'waiting'],
 '等待至少两名合格用户建立阶段分组': ['待合格成员', 'waiting'],
 '等待健康未占用备用 IP': ['待补 IP', 'waiting'],
 '独立复核中，确认故障并完成细分前不参与晋级': ['待复核·不晋级', 'paused'],
 '历史晋级成员独立复核，确认故障并完成细分前禁止晋级': ['待复核·不晋级', 'paused'],
 '历史错误晋级已纠正，等待新入口正常后继续筛选': ['待入口确认', 'waiting'],
 '已将历史错误晋级成员移回观察，其余成员进度保留': ['已纠正晋级', 'active'],
};
function singletonManual(g: Group, count = g.user_ids.length) {
 return count === 0 || g.kind === 'confirmed';
}
function processState(g: Group, enabled?: boolean) {
 if (g.ordinary_entry) return { label: '独立监控', tone: 'paused', detail: '普通节点入口独立监控。暂停根据原入口探测结果进行分组筛选。' };
 if (g.manual_only || singletonManual(g)) return { label: '仅人工', tone: 'paused', detail: '仅人工操作，不参与自动筛选或入口分配' };
 if (g.policy === 'fixed') return { label: '固定下发', tone: 'paused', detail: '仅监控，不自动更换入口或分组' };
 if (enabled === undefined) return { label: '—', tone: 'paused', detail: '等待设置加载' };
 if (!enabled) return { label: '已关闭', tone: 'paused', detail: '总开关已关闭，暂停自动处理' };
 if (g.reason === '自动处理超时，等待重试') return { label: '超时待重试', tone: 'error', detail: g.reason };
 if ((g.promotion_hold_count || 0) > 0) return { label: '待复核·不晋级', tone: 'paused', detail: '本组确认故障并完成细分前不参与晋级，监控与故障处理继续执行' };
 if (g.observation_repair_pending) return { label: '待补入口', tone: 'waiting', detail: g.reason || '历史误标组等待补发健康观察入口' };
 if (g.reason.startsWith('待纠正 ')) return { label: '待纠正·缺 IP', tone: 'waiting', detail: g.reason };
 if (g.reason.startsWith('阶段纠正')) return { label: '纠正待重试', tone: 'error', detail: g.reason };
 if (g.reason.startsWith('正常观察中')) return { label: '观察中', tone: 'active', detail: g.reason };
 if (g.reason.startsWith('老实人，')) return { label: '持续监控', tone: 'active', detail: g.reason };
 if (g.reason.startsWith('稳定组')) return { label: '稳定', tone: 'active', detail: g.reason };
 const [label, tone] = processStates[g.reason] || (/^等待 \d+ 个同检测端口的健康未占用备用 IP$/.test(g.reason) ? ['待补 IP', 'waiting'] : g.reason.startsWith('本轮未修改：') ? ['处理受阻', 'error'] : ['待处理', 'waiting']);
 return { label, tone, detail: g.reason || '等待自动处理' };
}

export default function DispatchInvestigationPanel({ active = true, allocation, changed }: { active?: boolean; allocation?: number; changed?:()=>void }) {
 const [form] = Form.useForm<Settings>(), [editForm] = Form.useForm<GroupEdit>();
 const editingMemberIDs = Form.useWatch('member_ids', editForm);
 const [settings, setSettings] = useState<Settings>(), [groups, setGroups] = useState<Group[]>([]), [events, setEvents] = useState<Event[]>([]);
 const [siteValidSubscriptions, setSiteValidSubscriptions] = useState<number>();
 const [monitors, setMonitors] = useState<Monitor[]>([]), [error, setError] = useState(''), [workerError, setWorkerError] = useState('');
 const [addressGroups, setAddressGroups] = useState<AddressGroup[]>([]);
 const [addressGroupsLoading, setAddressGroupsLoading] = useState(false);
 const [addressGroupsError, setAddressGroupsError] = useState('');
 const [historyIssue, setHistoryIssue] = useState<{ event_id: number; group_id: number }>();
 const [saving, setSaving] = useState(false), [editing, setEditing] = useState<Group>(), [page, setPage] = useState(1), [total, setTotal] = useState(0);
 const [action, setAction] = useState<{ group: Group; kind: 'confirm' | 'trigger' }>(), [actionBusy, setActionBusy] = useState(false), [actionError, setActionError] = useState('');
 const [releasing, setReleasing] = useState<Group>(), [releaseIDs, setReleaseIDs] = useState('');
 const [effectiveOnly, setEffectiveOnly] = useState(true);
 const [historyCategory, setHistoryCategory] = useState('screening');
 const editingManualRoster = editing?.manual_roster_user_ids !== undefined;
 const editingMemberCount = canEditMembers(editing) ? parseMemberIDs(editingMemberIDs ?? editableMemberIDs(editing)).length : editing?.user_ids.length || 0;
 useEffect(() => { if (editing && singletonManual(editing, editingMemberCount)) editForm.setFieldValue('manual_only', true); }, [editing, editingMemberCount]);
 const selectedGroup=groups.find(g=>g.id===allocation);
 const openEditor = (g: Group) => {
  editForm.resetFields();
  setEditing(g);
  editForm.setFieldsValue({
   ...g,
   member_ids: [...editableMemberIDs(g)],
   manual_only: g.manual_only || singletonManual(g),
   ordinary_host: g.ordinary_entry?.host || '',
   ordinary_address_group_id: g.ordinary_entry?.address_group_id || undefined,
  });
 };
 const editingAddressGroupScope = editing?.id && canEditOrdinaryEntry(editing) ? editing.id : undefined;
 useEffect(() => {
  if (!editingAddressGroupScope) return;
  let current = true;
  setAddressGroupsLoading(true);
  setAddressGroupsError('');
  apiGet('/server/address/fetch').then(res => {
   if (current) setAddressGroups(unwrapList(res) as AddressGroup[]);
  }).catch((e: Error) => {
   if (current) setAddressGroupsError(e.message || '节点地址组读取失败');
  }).finally(() => {
   if (current) setAddressGroupsLoading(false);
  });
  return () => { current = false; };
 }, [editingAddressGroupScope]);
 const generation = useRef(0), initialized = useRef(false), revision = useRef(0);
 const load = async () => {
  const seq = ++generation.current;
  try {
   const [res, monitorRes] = await Promise.all([apiGet(endpoint, { page, category: historyCategory }), apiGet('/dns-failover/dispatch-entries', { include_deleted: true })]);
   if (seq !== generation.current) return;
   const data = unwrapData(res), nextMonitors = unwrapList(monitorRes) as Monitor[];
   // The investigation response keeps editable manual rosters available even
   // when they have no active recipients in the dispatch monitor inventory.
   const currentMonitorKeys = new Set(nextMonitors.filter(m => !m.deleted).map(m => `${m.id}:${m.host}`));
   const isCurrent = (g: Group) => g.manual_roster_user_ids !== undefined || !!g.ordinary_entry || currentMonitorKeys.has(`${g.monitor_id}:${g.host}`);
   const nextGroups = ((data.groups || []) as Group[]).filter(isCurrent);
   setSiteValidSubscriptions(data.site_valid_subscription_count);
   setSettings(data.settings); setGroups(nextGroups); setEvents(data.events || []); setTotal(data.total || 0); setMonitors(nextMonitors); setError(''); setWorkerError(data.worker_error || ''); setHistoryIssue(data.risk_history_issue);
   setEditing(current => current && (!isCurrent(current) || !nextGroups.some(g => g.id === current.id)) ? undefined : current);
   if (!initialized.current) { form.setFieldsValue(data.settings); revision.current = data.settings.revision; initialized.current = true; }
  } catch (e: any) { if (seq === generation.current) setError(e.message || '读取失败'); }
 };
 useEffect(() => { if (!active) return; void load(); const timer = window.setInterval(() => void load(), 15000); return () => { generation.current++; clearInterval(timer); }; }, [active, page, historyCategory]);
 const save = async () => {
  try { const values = await form.validateFields(); setSaving(true); generation.current++; const data = unwrapData(await apiPut(endpoint, { ...values, revision: revision.current })); revision.current = data.settings.revision; setSettings(data.settings); form.setFieldsValue(data.settings); message.success('设置已保存'); await load(); }
  catch (e: any) { if (!e.errorFields) message.error(e.message || '保存失败'); } finally { setSaving(false); }
 };
 const saveEdit = async () => {
  if (!editing) return;
  try {
   const values = await editForm.validateFields();
   setSaving(true);
   generation.current++;
   const ordinaryHost = values.ordinary_host?.trim() || '';
   const addressGroupID = ordinaryHost ? values.ordinary_address_group_id || 0 : 0;
   const ordinaryEntryChanged = ordinaryHost !== (editing.ordinary_entry?.host || '')
    || addressGroupID !== (editing.ordinary_entry?.address_group_id || 0);
   const memberIDs = parseMemberIDs(values.member_ids);
   const currentMembers = new Set(editableMemberIDs(editing));
   const membersChanged = memberIDs.length !== currentMembers.size || memberIDs.some(id => !currentMembers.has(id));
   await apiPut(endpoint + '/groups', {
    id: editing.id,
    revision: editing.revision,
    name: values.name,
    ...(!editing.ordinary_entry ? { host: values.host } : {}),
    manual_only: singletonManual(editing, editingMemberCount) || values.manual_only,
    policy: values.policy,
    ...(canEditMembers(editing) && membersChanged ? { user_ids: memberIDs, ...(editing.route_scope === 'business' ? {visible_before:editing.user_ids,stop_admission:!!values.stop_admission} : {}) } : {}),
    ...(canEditOrdinaryEntry(editing) && ordinaryEntryChanged ? { ordinary_entry: { host: ordinaryHost, address_group_id: addressGroupID } } : {}),
   });
   setEditing(undefined);
   message.success('分组已保存'); changed?.();
   await load();
  }
  catch (e: any) { if (!e.errorFields) message.error(e.message || '保存失败'); } finally { setSaving(false); }
 };
 const release = async () => {
  if (!releasing) return;
  const ids = [...new Set(releaseIDs.split(/[\s,，]+/).filter(Boolean))];
  if (!ids.length || ids.some(id => !(effectiveOnly ? releasing.effective_user_ids || [] : [...releasing.user_ids, ...(releasing.excluded_user_ids || [])]).includes(id))) { message.error('请填写本组的具体用户 ID'); return; }
  setSaving(true);
  try { await apiJsonPost(endpoint + '/release', { id: releasing.id, revision: releasing.revision, user_ids: ids, effective_only: effectiveOnly }); setReleasing(undefined); message.success('已退出所选全站分配'); changed?.(); await load(); }
  catch (e: any) { message.error(e.message || '操作失败'); } finally { setSaving(false); }
 };
 const runAction = async () => {
  if (!action || actionBusy) return;
  setActionBusy(true); setActionError(''); generation.current++;
  try {
   await apiJsonPost(endpoint + '/' + action.kind, { id: action.group.id, revision: action.group.revision });
   message.success(action.kind === 'confirm' ? '入口已确认，开始新一轮观察' : '本轮处理已完成'); setAction(undefined); changed?.(); await load();
  } catch (e: any) { setActionError(e.message || '操作失败，请刷新后重试'); }
  finally { setActionBusy(false); }
 };
 return <div className="investigation-panel">
  {!allocation && <div className="investigation-heading"><Space size={10}><Typography.Text strong>自动处理</Typography.Text><span className={`investigation-switch-state${settings?.enabled ? ' is-on' : ''}`}>{settings?.enabled ? '运行中' : '已关闭'}</span></Space><span className="investigation-caption">{groups.length} 个分组{siteValidSubscriptions !== undefined && ` · 全站有效订阅（去重）${siteValidSubscriptions.toLocaleString()} 人`}</span></div>}
  {error && <Alert type="error" showIcon message={error} style={{ marginBottom: 12 }} />}
  {workerError && <Alert type="error" showIcon message={workerError} style={{ marginBottom: 12 }} />}
  {historyIssue && <Alert type="warning" showIcon message={`分组 #${historyIssue.group_id} 的筛选历史事件 #${historyIssue.event_id} 待核对。自动晋级和单人确认已暂停，故障筛选继续运行。`} style={{ marginBottom: 12 }} />}
  {allocation ? (selectedGroup ? <Space wrap>
    <Button disabled={saving || actionBusy} onClick={()=>openEditor(selectedGroup)}>编辑成员与策略</Button>
    {selectedGroup.route_scope==='global' && <Button onClick={()=>{setReleasing(selectedGroup);setEffectiveOnly(true);setReleaseIDs((selectedGroup.effective_user_ids||[]).join(', '))}}>退出全站管理</Button>}
    {!selectedGroup.ordinary_entry && !selectedGroup.manual_only && selectedGroup.policy!=='fixed' && !singletonManual(selectedGroup) &&
     <><Button disabled={!settings?.enabled || saving || actionBusy} onClick={()=>{setActionError('');setAction({group:selectedGroup,kind:'confirm'})}}>确认入口</Button>
     <Button danger type="text" disabled={!settings?.enabled || saving || actionBusy} onClick={()=>{setActionError('');setAction({group:selectedGroup,kind:'trigger'})}}>人工触发</Button></>}
    {!!selectedGroup.excluded_user_ids?.length && <Typography.Text type="secondary">{selectedGroup.excluded_user_ids.length} 名未显示成员保留原分配</Typography.Text>}
  </Space> : <Typography.Text type="secondary">{settings ? '此分配没有可编辑的当前成员' : '正在读取分配…'}</Typography.Text>) : <>
  <Form form={form} layout="vertical" disabled={!settings || saving} className="investigation-settings">
   <Form.Item name="enabled" label="总开关" valuePropName="checked"><Switch aria-label="谁是卧底总开关" /></Form.Item>
   <Form.Item name="lifecycle_enabled" label="稳定与老实人" valuePropName="checked" tooltip="成功拉取原入口并观察3天后，进入稳定组、领取入口A；成功拉取A后再观察7天，进入老实人、领取入口B。按具体用户晋级，保留原节点下发范围。"><Switch aria-label="稳定与老实人" /></Form.Item>
   <Form.Item name="scope" label="生效范围" rules={[{ required: true }]}><Select style={{ width: 180 }} options={[{ value: 'all', label: '全部入口组' }, { value: 'multi_range', label: '仅多ID范围组' }]} /></Form.Item>
   <Form.Item name="entry_window_minutes" label="单组间隔（分钟）" tooltip="同一原始组及其子组共享间隔，每个间隔最多处理一次" rules={[{ required: true }]}><InputNumber min={1} max={10080} precision={0} /></Form.Item>
   <Form.Item name="global_window_minutes" label="全局窗口（分钟）" rules={[{ required: true }]}><InputNumber min={1} max={10080} precision={0} /></Form.Item>
   <Form.Item name="global_max" label="窗口内最多次数" rules={[{ required: true }]}><InputNumber min={1} max={100} precision={0} /></Form.Item>
   <Space className="investigation-settings-actions"><Button type="primary" disabled={!settings} loading={saving} onClick={save}>保存</Button><Button onClick={() => { initialized.current = false; void load(); }}>刷新</Button></Space>
  </Form>
  <div className="investigation-history-heading"><Space><Typography.Text strong>历史记录</Typography.Text><Select aria-label="历史分类" value={historyCategory} style={{ width: 160 }} onChange={value => { generation.current++; setEvents([]); setTotal(0); setPage(1); setHistoryCategory(value); }} options={[{ value: 'screening', label: '故障与筛选' }, { value: 'lifecycle', label: '稳定与老实人' }, { value: 'management', label: '管理操作' }]} /></Space><span className="investigation-caption">{total} 条记录</span></div>
  <Table<Event> rowKey="id" size="small" dataSource={events} pagination={{ current: page, pageSize: 20, total, onChange: setPage, showSizeChanger: false }} scroll={{ x: 1100 }} columns={[
   { title: '时间', render: (_, e) => stamp(e.created_at) }, { title: '原始组 / 来源组', render: (_, e) => e.root_id ? `#${e.root_id} / #${e.group_id}` : '—' },
   { title: '结果', render: (_, e) => <Tag>{kindName[e.kind] || e.kind}</Tag> }, { title: '筛选截止', render: (_, e) => stamp(e.first_failure_at) },
   { title: '拉取 / 未拉取', render: (_, e) => e.payload.pulled_ids ? `${e.payload.pulled_ids.length} / ${e.payload.unpulled_ids?.length || 0}` : '—' },
   { title: '处理后入口', render: (_, e) => e.payload.partitions?.map((p, i) => <div key={i}>#{p.group_id} · {p.kind === 'confirmed' && !(e.payload.confirmation?.version === 1 && p.user_ids.length === 1 && p.user_ids[0] === e.payload.confirmation.user_id) ? '单人待复核' : p.name || kindName[p.kind]} · {p.user_ids.length} 人 → {p.host}{p.merged_into ? '（归并）' : ''}</div>) || e.payload.host || '—' },
  ]} expandable={{ expandedRowRender: e => <div>{e.payload.evidence?.mode && <div>执行方式：{e.payload.evidence.mode === 'manual' ? '人工立即触发' : e.payload.evidence.mode === 'observation_repair' ? '历史观察组补发' : '自动触发'} · 截止依据：{({ established_incident: '已记录故障起点', first_observed_failure: '首次观察失败', manual_snapshot: '人工操作时点', original_unpulled_partition: '原筛选未拉取分支' } as Record<string, string>)[e.payload.evidence.cutoff_source || ''] || '—'}</div>}{e.payload.evidence?.warnings?.map((warning, i) => <div key={i}>{warning}</div>)}{e.payload.before && <div>原入口：{e.payload.before.host}</div>}{e.payload.user_ids && <div>相关用户 ID：{e.payload.user_ids.join(', ')}</div>}{e.payload.pulled_ids && <><div>已拉取 ID：{e.payload.pulled_ids.join(', ') || '无'}</div><div>未拉取 ID：{e.payload.unpulled_ids?.join(', ') || '无'}</div>{e.payload.recent_ids && <><div>120分钟内拉取 ID：{e.payload.recent_ids.join(', ') || '无'}</div><div>更早拉取 ID：{e.payload.older_ids?.join(', ') || '无'}</div></>}</>}{e.payload.evidence?.controls && Object.entries(e.payload.evidence.controls).map(([probe, hosts]) => <div key={probe}>探针 #{probe} · 正常对照：{hosts.join(', ')}</div>)}{e.payload.reason && <div>{e.payload.reason}</div>}</div> }} locale={{ emptyText: '暂无记录' }} />
  </>}
  <Modal open={!!editing} title={editingManualRoster ? `编辑${editing?.name}` : editing?.lifecycle_role === 'stable' ? '编辑稳定组' : editing?.lifecycle_role === 'whitelist' ? '编辑老实人组' : '编辑分组'} width={canEditMembers(editing) ? 960 : 520} onCancel={() => setEditing(undefined)} onOk={saveEdit} confirmLoading={saving} okText="保存" destroyOnClose>
   <Form form={editForm} layout="vertical" className={canEditMembers(editing) ? 'investigation-maintenance-form' : undefined}>
    <div className="investigation-edit-fields">
     <Form.Item name="name" label="组名" rules={[{ required: true }]}><Input maxLength={200} /></Form.Item>
     {!editing?.ordinary_entry && <Form.Item name="host" label="下发地址" rules={[{ required: true }]}><Input readOnly /></Form.Item>}
     <Form.Item name="policy" label="自动策略" rules={[{ required: true }]}><Select options={Object.entries(policyNames).map(([value, label]) => ({ value, label }))} /></Form.Item>
     <Form.Item name="manual_only" label="仅人工操作" valuePropName="checked"><Switch disabled={!!editing && singletonManual(editing, editingMemberCount)} /></Form.Item>
     {canEditOrdinaryEntry(editing) && <>
      <Form.Item name="ordinary_host" label="普通节点入口" tooltip="本分组只覆盖所选地址组，其余节点沿用各自的入口规则。" rules={[{ required: !!editing?.ordinary_entry, whitespace: true, message: '请填写普通节点入口' }]}><Input maxLength={253} /></Form.Item>
      <Form.Item name="ordinary_address_group_id" label="普通节点地址组" dependencies={['ordinary_host']} rules={[
       ({ getFieldValue }) => ({ validator: (_, value) => !getFieldValue('ordinary_host')?.trim() || value > 0 ? Promise.resolve() : Promise.reject(new Error('请选择普通节点地址组')) }),
      ]}><Select allowClear={!editing?.ordinary_entry} loading={addressGroupsLoading} options={addressGroups.filter(group => Number(group.enabled) === 1 || group.id === editing?.ordinary_entry?.address_group_id).map(group => ({ value: group.id, label: group.name }))} /></Form.Item>
     </>}
    </div>
    {canEditOrdinaryEntry(editing) && addressGroupsError && <Alert type="warning" message={addressGroupsError} showIcon />}
    {canEditMembers(editing) ? <div className="investigation-edit-members">
     <Form.Item name="member_ids" label={`用户成员（${editingMemberCount} 人）`} tooltip={editingManualRoster ? '输入用户 ID 或邮箱，从结果中选择后保存。移除成员后恢复其原有下发规则。' : '按具体用户保存。移出后恢复原业务下发；新增成员从成功拉取新入口后重新计时。'} rules={[{ validator: (_, value) => { const ids = parseMemberIDs(value); return (editingManualRoster || ids.length > 0) && ids.length <= 20000 && ids.every(id => /^[1-9]\d*$/.test(id)) ? Promise.resolve() : Promise.reject(new Error(editingManualRoster ? '请选择最多20000个具体用户，不支持ID范围' : '请选择1至20000个具体用户，不支持ID范围')); } }]}><UserEmailSelect key={editing?.id} selectionOnly={editingManualRoster} /></Form.Item>
     {editing?.route_scope==='business' && <Form.Item name="stop_admission" valuePropName="checked"><Checkbox>移出时同时解除这条业务分配，停止自动接收。未勾选时回到普通观察。</Checkbox></Form.Item>}
     <div className="investigation-edit-member-ids"><Typography.Text type="secondary">成员 ID</Typography.Text><Typography.Paragraph copyable={{ text: memberRanges(editingMemberIDs ?? editableMemberIDs(editing)) }} ellipsis={{ rows: 3, expandable: true, symbol: '展开' }}>{memberRanges(editingMemberIDs ?? editableMemberIDs(editing)) || '—'}</Typography.Paragraph></div>
    </div> : <Form.Item label="ID 范围"><Input.TextArea aria-label="ID 范围" readOnly value={editing ? memberRanges(editing.user_ids) || '—' : ''} autoSize={{ minRows: 2, maxRows: 5 }} /></Form.Item>}
   </Form>
  </Modal>
  <Modal open={!!releasing} title="退出全站管理" onCancel={() => setReleasing(undefined)} onOk={release} confirmLoading={saving} okText="确认退出" destroyOnClose>
   <Typography.Paragraph>选中的用户退出全站入口覆盖，恢复原业务规则及有效业务分组下发，之后可以使用原有规则指定入口。</Typography.Paragraph>
   <Select style={{width:'100%', marginBottom:12}} value={effectiveOnly ? 'current' : 'all'} aria-label="退出范围"
    options={[{value:'current', label:'当前有效下发 · '+(releasing?.valid_subscription_count || 0)+' 人'},{value:'all', label:'完整名册 · '+(releasing?.member_count || 0)+' 人（含订阅无效和被覆盖成员）'}]}
    onChange={v => {setEffectiveOnly(v==='current'); setReleaseIDs((v==='current' ? releasing?.effective_user_ids || [] : [...(releasing?.user_ids || []), ...(releasing?.excluded_user_ids || [])]).join(', '));}} />
   <Alert type="warning" message={'将退出 '+new Set(releaseIDs.split(/[\s,，]+/).filter(Boolean)).size+' 人，关联业务组将开始新一轮观察。'} />
   <Input.TextArea aria-label="退出全站管理的用户ID" value={releaseIDs} onChange={e => setReleaseIDs(e.target.value)} autoSize={{ minRows: 3, maxRows: 8 }} />
  </Modal>
  <Modal open={!!action} title={action?.kind === 'confirm' ? '确认入口' : '立即触发'} onCancel={() => { if (!actionBusy) setAction(undefined); }} onOk={runAction} confirmLoading={actionBusy} cancelButtonProps={{ disabled: actionBusy }} closable={!actionBusy} maskClosable={!actionBusy} keyboard={!actionBusy} okText={action?.kind === 'confirm' ? '确认并开始观察' : '立即触发'} destroyOnClose>
   <Typography.Paragraph><strong>{action?.group.name}</strong> · #{action?.group.id}<br />入口：{action?.group.host}<br />成员：{action?.group.user_ids.length} 人</Typography.Paragraph>
   <Typography.Paragraph>{action?.kind === 'confirm' ? '确认当前入口进入新一轮观察，从本次确认后重新记录拉取与检测结果。成员和下发地址不变，不立即换 IP。此前记录不参与本轮筛选。' : action?.group.lifecycle_role === 'whitelist' ? '按白名单策略整组切换到健康入口。人工操作不累计独立故障次数，不伪造24小时第二次故障。' : '立即按当前轮次的拉取记录执行筛选、二分或换 IP。使用已记录的首次失败作为截止时间；没有失败记录时，以本次操作时点为截止时间。不等待自动故障确认、正常对照或自动限频。需要足够的健康备用 IP，处理成功后会改变相关用户的实际下发入口。人工触发不会跳过实锤所需的健康基线、唯一拉取者和连续故障确认。'}</Typography.Paragraph>
   {actionError && <Alert type="error" showIcon message={actionError} />}
  </Modal>
 </div>;
}
