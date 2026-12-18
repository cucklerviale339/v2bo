import { MonitoringHistoryModal } from './MonitoringHistoryPanel';
import DispatchMonitorStatus from './DispatchMonitorStatus';
import { useRouting } from './route-plan/data';
import { Health, healthLabels, parseAdditionalPorts } from './route-plan/model';
import React, { useEffect, useRef, useState } from 'react';
import { Alert, Button, Descriptions, Form, Grid, Input, InputNumber, Modal, Popconfirm, Select, Space, Switch, Table, Tag, Typography, message } from 'antd';
import { DeleteOutlined, ReloadOutlined, SettingOutlined } from '@ant-design/icons';
import { apiGet, apiJsonPost, apiPut, unwrapList } from '../lib/api';
import { getMonitorPort, rememberMonitorPort } from '../lib/monitorPortPreference';

type Probe = { id: number; name: string; enabled: boolean; version?: string };
type ProbeState = {
  probe_id: number; probe_name: string; online: boolean; stale: boolean;
  success: boolean | null; latency_ms: number | null; error: string;
  resolved_ip: string; reported_at: number | null;
};
type Entry = {
  host: string; user_ids: string[]; user_id_ranges: string[]; sources: string[];
  id: number; version: number; probe_mode?: 'all' | 'selected';
  check_port: number; enabled: boolean; deleted: boolean; check_interval_sec: number;
  tcp_timeout_ms: number; probe_ids: number[]; states: ProbeState[];
  pool_health?: Health;
  ports?: {port:number; health:Health; states:ProbeState[]}[];
};

const ENDPOINT = '/dns-failover/dispatch-entries';
const time = (value?: number | null) => value ? new Date(value * 1000).toLocaleString() : '—';
const rangeLabel = (value: string) => value === '1-9223372036854775807'
  ? '全部 ID' : value.replace(/-9223372036854775807$/, ' 及以上');
const scopeLabel = (entry: Entry) => [...(entry.user_id_ranges || []).map(rangeLabel), ...(entry.user_ids || [])].join('、');

export default function DispatchMonitorPanel({ probes, initialHost = '', live = true }: { probes: Probe[]; initialHost?: string; live?: boolean }) {
  const active = useRouting();
  const compact = Grid.useBreakpoint().lg === false;
  const changedPorts = useRef(false);
  const [batch, setBatch] = useState(false);
  const [entries, setEntries] = useState<Entry[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [calculatedAt, setCalculatedAt] = useState<number>();
  const [search, setSearch] = useState(initialHost);
  useEffect(() => { setSearch(initialHost); setSelected([]); }, [initialHost]);
  const [selected, setSelected] = useState<React.Key[]>([]);
  const [view, setView] = useState<'active' | 'deleted' | 'unbound' | 'all' | 'selected'>('active');
  const showDeleted = view === 'deleted';
  const [switching, setSwitching] = useState(false);
  const [pendingSwitch, setPendingSwitch] = useState<Entry[]>([]);
  const [deleting, setDeleting] = useState(false);
  const [historyHost, setHistoryHost] = useState<string>();
  const [editing, setEditing] = useState<string[]>([]);
  const [saving, setSaving] = useState(false);
  const [form] = Form.useForm();
  const mode = Form.useWatch('probe_mode', form);
  const enabledProbes = probes.filter(p => p.enabled);
  const request = useRef(0);
  const alive = useRef(true);

  const load = async (quiet = false) => {
    const sequence = ++request.current;
    if (!quiet) setLoading(true);
    try {
      const response = await apiGet(ENDPOINT, { include_deleted: true });
      if (!alive.current || sequence !== request.current) return;
      const rows: Entry[] = unwrapList(response).map(row=>({
        ...row,states:row.states||[],probe_ids:row.probe_ids||[],sources:row.sources||[],ports:row.ports||[],
      }));
      setEntries(rows);
      setSelected(previous => previous.filter(host => rows.some(entry => entry.host === host)));
      setCalculatedAt(response.calculated_at);
      setError('');
    } catch (cause: any) {
      if (alive.current && sequence === request.current) setError(cause.message || '加载入口监控失败');
    } finally {
      if (alive.current && sequence === request.current) setLoading(false);
    }
  };

  useEffect(() => {
    alive.current = true;
    if (!live) return () => { alive.current = false; request.current++; };
    load();
    const timer = window.setInterval(() => { if (!document.hidden) load(true); }, 15000);
    return () => { alive.current = false; request.current++; window.clearInterval(timer); };
  }, [live]);

  const configure = (hosts: string[]) => {
    const entry = hosts.length === 1 ? entries.find(item => item.host === hosts[0]) : undefined;
    setBatch(hosts.length > 1);
    changedPorts.current = false;
    form.resetFields();
    form.setFieldsValue({
      check_port: entry?.id || entry?.pool_health ? entry.check_port : getMonitorPort('entry'),
      enabled: entry?.pool_health ? true : entry?.enabled ?? true,
      check_interval_sec: entry?.check_interval_sec ?? 30, tcp_timeout_ms: entry?.tcp_timeout_ms ?? 3000,
      // Preserve the existing choice. A mixed batch requires an explicit selection.
      probe_mode: entry ? (entry.probe_mode || (entry.id ? 'selected' : 'all'))
        : hosts.every(host => !entries.find(e => e.host === host)?.id) ? 'all' : undefined,
      probe_ids: entry?.probe_ids ?? [],
      additional_ports: active && entry ? (entry.ports || []).map(item => String(item.port)) : undefined,
    });
    setEditing(hosts);
  };

  const save = async () => {
    if (saving || deleting) return;
    let value;
    try { value = await form.validateFields(); } catch { return; }
    if (value.probe_mode === 'all') value.probe_ids = [];
    if (active && !batch && changedPorts.current) {
      value.additional_ports = parseAdditionalPorts(value.additional_ports || [], value.check_port);
    } else {
      delete value.additional_ports;
    }
    setSaving(true);
    const failed: string[] = [];
    let failureMessage = '';
    for (const host of editing) {
      try {
        const entry = entries.find(row => row.host === host);
        const primary = active && batch && (entry?.pool_health || entry?.enabled && entry.id) ? entry.check_port : value.check_port;
        await apiPut(ENDPOINT, { host, ...value, check_port: primary });
      }
      catch (cause: any) { failed.push(host); failureMessage ||= cause.message || '请刷新后重试'; }
    }
    if (!alive.current) return;
    setSaving(false);
    if (failed.length) {
      setEditing(failed);
      message.error(`有 ${failed.length} 个入口保存失败：${failureMessage}。成功 ${editing.length - failed.length} 个，重试时仅处理失败项`);
    } else {
      message.success(`已保存 ${editing.length} 个入口的监控配置`);
      setEditing([]);
    }
    load();
  };

  const remove = async (hosts: string[]) => {
    setDeleting(true);
    try {
      await apiJsonPost(`${ENDPOINT}/delete`, { hosts });
      if (!alive.current) return;
      // Invalidate any refresh started before the mutation completed.
      request.current++;
      setEntries(previous => previous.map(entry => hosts.includes(entry.host) ? { ...entry, deleted: true, enabled: false, probe_ids: [], states: [] } : entry));
      setSelected(previous => previous.filter(host => !hosts.includes(String(host))));
      message.success(`已删除 ${hosts.length} 个入口监控`);
      await load();
    } catch (cause: any) {
      if (alive.current) message.error(cause.message || '删除失败，请刷新后确认');
    } finally {
      if (alive.current) setDeleting(false);
    }
  };

  const single = !batch && editing.length === 1 ? entries.find(e => e.host === editing[0]) : undefined;
  const unbound = (entry: Entry) => !!entry.id && entry.enabled && !entry.deleted && !entry.probe_ids.length;
  const visible = entries.filter(entry => {
    if (!!entry.deleted !== showDeleted) return false;
    if (view === 'unbound' && !unbound(entry)) return false;
    if ((view === 'all' || view === 'selected') && (!entry.id || entry.probe_mode !== view)) return false;
    return `${entry.host} ${active ? '' : scopeLabel(entry)} ${(entry.sources || []).join(' ')}`.toLowerCase().includes(search.trim().toLowerCase());
  });
  const chosen = visible.filter(entry => selected.includes(entry.host));
  const canSwitch = !!selected.length && selected.length <= 500 && chosen.length === selected.length
    && chosen.every(e => e.id > 0 && e.version > 0 && e.enabled && !e.deleted && e.probe_mode === 'selected');
  const switchToAll = async () => {
    if (switching || !pendingSwitch.length) return;
    setSwitching(true);
    try {
      const targets = pendingSwitch.map(({ id, host, version }) => ({ id, host, version }));
      await apiJsonPost(`${ENDPOINT}/auto-probes`, { targets });
      if (!alive.current) return;
      message.success(`已将 ${targets.length} 个入口切换为全部启用探针`);
      setSelected([]);
    } catch (cause: any) {
      if (alive.current) message.error(cause.message || '切换失败，请刷新后核对');
    } finally {
      if (alive.current) { setSwitching(false); setPendingSwitch([]); load(); }
    }
  };
  const unboundCount = entries.filter(unbound).length;
  const probeScope = (entry: Entry) => entry.pool_health ? '随备用池' : !entry.id ? '—' : <>
    <span>{entry.probe_mode === 'all' ? '全部启用探针' : '指定探针'}</span>
    <span className="rp-sub" style={{ display: compact ? 'inline' : 'block' }}> {entry.states.filter(state => state.online).length} / {entry.probe_ids.length} 在线</span>
  </>;
  const health = (entry: Entry) => active && entry.pool_health
    ? <span className={'rp-health rp-health-'+entry.pool_health}>{healthLabels[entry.pool_health]}</span>
    : <DispatchMonitorStatus entry={entry} />;
  const actions = (entry: Entry) => <Space size={0} wrap>
    <Button type="link" size="small" href={(active ? '#/server/manage?host=' : '#/server/address?host=') + encodeURIComponent(entry.host)}>{active ? '查询去向' : '分配'}</Button>
    <Button type="link" size="small" onClick={() => setHistoryHost(entry.host)}>历史</Button>
    <Button type="link" size="small" icon={<SettingOutlined />} disabled={deleting || switching} onClick={() => configure([entry.host])}>{entry.deleted ? '恢复配置' : '配置'}</Button>
    {!entry.deleted && <Popconfirm title={`删除 ${entry.host} 的入口监控？`} description="仍有生效分配时禁止删除。仅需暂停探测时请关闭监控。" onConfirm={() => remove([entry.host])} disabled={deleting || switching}>
      <Button danger type="link" size="small" icon={<DeleteOutlined />} disabled={deleting || saving || switching}>删除</Button>
    </Popconfirm>}
  </Space>;

  return <>
    {historyHost && <MonitoringHistoryModal host={historyHost} source={entries.find(row=>row.host===historyHost)?.pool_health ? 'pool' : 'entry'} onClose={() => setHistoryHost(undefined)} />}
    <div style={{ padding: 16 }}>
      <Space wrap>
        <Input.Search allowClear value={search} onChange={event => { setSearch(event.target.value); setSelected([]); }} placeholder={active ? "搜索入口或来源" : "搜索入口、ID 范围或来源"} style={{ width: 280 }} />
        <Button icon={<ReloadOutlined />} loading={loading} onClick={() => load()}>刷新入口与状态</Button>
        <Button type="primary" icon={<SettingOutlined />} disabled={!selected.length || switching} onClick={() => configure(selected.map(String))}>批量配置{selected.length ? `（${selected.length}）` : ''}</Button>
        {!showDeleted && <Button disabled={!canSwitch || deleting || saving || switching} onClick={() => setPendingSwitch(chosen)}
          title="仅选择已启用的指定探针监控，最多 500 个">仅切换为全部探针</Button>}
        {!showDeleted && <Popconfirm title={`删除选中的 ${selected.length} 个入口监控？`} description="有生效分配时整批取消。仅需暂停探测时请在配置中关闭监控。" onConfirm={() => remove(selected.map(String))} disabled={!selected.length || selected.length > 500 || deleting}>
          <Button danger icon={<DeleteOutlined />} loading={deleting} disabled={!selected.length || selected.length > 500 || saving}>批量删除{selected.length ? `（${selected.length}）` : ''}</Button>
        </Popconfirm>}
        <Select aria-label="入口监控视图" value={view} onChange={value => { setView(value); setSelected([]); }}
          options={[
            { value: 'active', label: '全部入口' }, { value: 'unbound', label: `启用未绑定（${unboundCount}）` },
            { value: 'all', label: '全部探针模式' }, { value: 'selected', label: '指定探针模式' },
            { value: 'deleted', label: `已删除入口（${entries.filter(entry => entry.deleted).length}）` },
          ]} style={{ minWidth: 170 }} />
        <Typography.Text type="secondary">更新于 {time(calculatedAt)} · 每 15 秒刷新</Typography.Text>
      </Space>
      {unboundCount > 0 && !showDeleted && <Alert type="warning" showIcon style={{ marginTop: 12 }}
        message={`${unboundCount} 个入口已启用监控，但没有绑定探针`}
        description={compact ? undefined : "请核对需要监测的入口。指定模式可切换为全部探针，自动模式会在探针启用后接管。"}
        action={<Button size="small" onClick={() => { setView('unbound'); setSearch(''); setSelected([]); }}>查看未绑定</Button>} />}
      {error && <Alert type="error" showIcon message={error} description="当前显示可能是旧数据，请刷新后确认。" style={{ marginTop: 12 }} />}
    </div>
    <Table<Entry> rowKey="host" dataSource={visible} loading={loading} size={compact ? "small" : "middle"} scroll={compact ? undefined : { x: 1090 }}
      rowSelection={{ selectedRowKeys: selected, onChange: setSelected }}
      pagination={{ defaultPageSize: 20, showSizeChanger: true }}
      locale={{ emptyText: showDeleted ? '暂无已删除入口' : '暂无可监控的节点入口，可检查节点下发地址或已删除入口' }}
      expandable={{ expandedRowRender: entry => <div style={{ padding: '0 8px 8px' }}>
        <Descriptions size="small" column={1} items={[
          ...(active ? [] : [{ key: 'users', label: '下发 ID / ID 范围', children: <span style={{ overflowWrap: 'anywhere' }}>{scopeLabel(entry)||"—"}</span> }]),
          { key: 'sources', label: '地址来源', children: (entry.sources || []).join('；') },
        ]} />
        {active && entry.pool_health ? <div>使用备用 IP 池的检测端口 {entry.check_port}。可在「历史」查看探测记录。</div>
          : active && !entry.id ? <div className="rp-sub">尚未配置入口监控</div>
          : [{port:entry.check_port, states:entry.states, health:undefined}, ...(active ? entry.ports || [] : [])].map((port, i) => <div key={port.port}>
          {active && <div className="rp-inline rp-monitor-port">
            <strong>{i ? '附加端口' : '主端口'}　{port.port}</strong>
            {port.health && <span className={'rp-health-' + port.health}>{healthLabels[port.health]}</span>}
          </div>}
        <Table<ProbeState> size="small" rowKey="probe_id" dataSource={port.states || []} pagination={false} scroll={{ x: 760 }} locale={{ emptyText: '尚未选择探针' }} columns={[
          { title: '探针', dataIndex: 'probe_name' },
          { title: '状态', render: (_, state) => !entry.enabled ? <Tag>监控已停用</Tag> : !state.online ? <Tag>探针离线 / 已撤销</Tag> : state.stale || state.success==null ? <Tag color="warning">等待上报 / 数据过期</Tag> : <Tag color={state.success ? 'success' : 'error'}>{state.success ? '正常' : '异常'}</Tag> },
          { title: '延迟', render: (_, state) => !state.stale && state.latency_ms != null ? `${state.latency_ms} ms` : '—' },
          { title: '解析 IP', render: (_, state) => !state.stale ? state.resolved_ip || '—' : '—' },
          { title: '最近上报', render: (_, state) => time(state.reported_at) },
          { title: '错误', render: (_, state) => !state.stale ? state.error || '—' : '—' },
        ]} />
        </div>)}
      </div> }}
      columns={compact ? [{title: '入口与监控', render: (_, entry) => <div style={{ overflowWrap: 'anywhere', lineHeight: 1.8 }}>
        <Typography.Text strong copyable>{entry.host}</Typography.Text>
        <div>{health(entry)}{(!!entry.id || !!entry.pool_health) && <span>端口 {entry.check_port}{entry.ports?.length ? ` · 附加 ${entry.ports.length} 个` : ''}</span>}</div>
        <div>{probeScope(entry)}</div>
        {actions(entry)}
      </div>}] : [
        { title: '节点入口', dataIndex: 'host', width: 195, render: host => <Typography.Text copyable style={{ overflowWrap: 'anywhere' }}>{host}</Typography.Text> },
        { title: active ? '端口' : 'port', dataIndex: 'check_port', width: active ? 96 : 80,
          render: (port, entry) => <div>{active && !entry.id && !entry.pool_health ? '—' : port || '—'}
            {active && entry.pool_health && <div className="rp-sub">备用 IP 池</div>}
            {active && !!entry.ports?.length && <div className="rp-sub">附加 {entry.ports.length} 个
              {entry.ports.some(p => p.health === 'unhealthy') ? <span className="rp-health-unhealthy"> · 异常</span>
                : entry.ports.some(p => p.health === 'unknown') ? ' · 待核实' : ' · 正常'}</div>}
          </div> },
        { title: active ? '主端口监控' : '监控状态', width: 160, render: (_, entry) => health(entry) },
        { title: active ? '地址来源' : '下发 ID / ID 范围', render: (_, entry) => <Typography.Paragraph ellipsis={{ rows: 2, expandable: true, symbol: '展开' }} style={{ margin: 0, overflowWrap: 'anywhere' }}>{active ? (entry.sources||[]).join('、') || '—' : scopeLabel(entry)}</Typography.Paragraph> },
        { title: '探针范围', width: 132, render: (_, entry) => probeScope(entry) },
        { title: '操作', width: active ? 285 : 268, fixed: 'right', render: (_, entry) => actions(entry) },
      ]} />
    <Modal open={!!pendingSwitch.length} title={`切换 ${pendingSwitch.length} 个入口的探针范围`}
      onOk={switchToAll} okText="切换为全部探针" onCancel={() => !switching && setPendingSwitch([])} cancelText="取消"
      confirmLoading={switching} closable={!switching} maskClosable={!switching}>
      <p>保留各入口的端口、间隔、超时和分配。当前与以后启用的探针都会接管，健康状态将等待新的检测结果。</p>
      {!enabledProbes.length && <Alert type="warning" message="当前没有启用的探针，切换后将等待接入。" />}
      <div style={{maxHeight: 245, overflow: 'auto', overflowWrap: 'anywhere'}}>
        {pendingSwitch.map(entry => <div key={entry.id}>{entry.host} · {entry.check_port} · {entry.probe_ids.length ? `已指定 ${entry.probe_ids.length} 台` : '未绑定'}</div>)}
      </div>
    </Modal>
    <Modal open={!!editing.length} title={editing.length === 1 ? `入口监控 · ${editing[0]}` : `批量配置 ${editing.length} 个入口`} onCancel={() => !saving && setEditing([])}
      onOk={save} confirmLoading={saving} okText="保存" cancelText="取消" maskClosable={!saving} closable={!saving} forceRender>
      <Form form={form} layout="vertical" preserve={false}>
        <Form.Item name="check_port" label={active ? '主端口' : '探测 port'} extra={active && batch ? '已启用的主端口、备用池检测端口和附加端口都会保留。' : single?.pool_health ? '当前由备用 IP 池检测。保存后以此处配置的入口监控为准。' : undefined} rules={[{ required: true, message: '请输入端口' }]}><InputNumber disabled={active && !!(single?.id && single.enabled)} min={1} max={65535} precision={0} onChange={value => rememberMonitorPort('entry', value)} style={{ width: '100%' }} /></Form.Item>
        {active && !batch && <Form.Item name="additional_ports" label="附加端口" dependencies={['check_port']}
          extra="附加端口用于单独排查。入口健康、切换和晋级以主端口为准。按回车添加，最多 64 个。"
          rules={[({getFieldValue}) => ({ validator: async (_, values) => {
            parseAdditionalPorts(values || [], getFieldValue('check_port'));
          } })]}>
          <Select mode="tags" tokenSeparators={[' ', ',', '，', '、']} options={[]} notFoundContent={null}
            onChange={() => { changedPorts.current = true; }} placeholder="输入其他业务端口" allowClear/>
        </Form.Item>}
        <Form.Item name="probe_mode" label="探针范围" rules={[{ required: true, message: '请选择探针范围' }]}
          extra={mode === 'all' ? `当前启用 ${enabledProbes.length} 台。新增或重新启用的探针会自动接管。` : mode === 'selected' ? '仅使用所选探针，删除后需要重新指定。' : '批量配置将更新所有选中入口，请明确选择探针范围。'}>
          <Select placeholder="选择探针范围" options={[{ value: 'all', label: '全部启用探针' }, { value: 'selected', label: '指定探针' }]} />
        </Form.Item>
        {mode === 'all' && !enabledProbes.length && <Alert type="warning" showIcon message="当前没有启用的探针，保存后将等待接入。" style={{marginBottom: 12}} />}
        <Form.Item name="probe_ids" hidden={mode !== 'selected'} label="绑定探针" dependencies={['enabled','probe_mode']}
          rules={[({ getFieldValue }) => ({ validator: (_, ids) => getFieldValue('probe_mode') === 'selected' && getFieldValue('enabled') && !ids?.length ? Promise.reject(new Error('启用监控前请选择探针')) : Promise.resolve() })]}>
          <Select mode="multiple" placeholder="选择已部署的探针" options={enabledProbes.map(probe => ({ value: probe.id, label: `${probe.name} (#${probe.id})` }))} />
        </Form.Item>
        <Form.Item name="check_interval_sec" label="检测间隔（秒）" rules={[{ required: true }]}><InputNumber min={1} max={86400} /></Form.Item>
        <Form.Item name="tcp_timeout_ms" label="TCP 超时（毫秒）" rules={[{ required: true }]}><InputNumber min={1} max={60000} /></Form.Item>
        <Form.Item name="enabled" label="启用探测" extra="关闭后暂停探测，保留入口分配。" valuePropName="checked"><Switch /></Form.Item>
      </Form>
    </Modal>
  </>;
}
