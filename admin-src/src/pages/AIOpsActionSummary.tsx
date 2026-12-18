import { Alert, Descriptions, Table, Typography } from 'antd';
import type { AIAction } from './aiOpsModel';
import { aiServerConnection } from './aiOpsServerIdentity';

export const aiActionNames: Record<string, string> = {
  ssh_command: '服务器命令', server_register: '登记 SSH 服务器', server_group_set: '修改 SSH 服务器分组', node_change: '修改节点',
  user_update: '修改用户', ticket_update: '处理工单', ticket_settings: '全站工单设置',
  entry_probe_run: '探针单次复测',
  panel_operation: '后台业务操作',
  node_update: '修改节点连接配置',
};
const fieldNames: Record<string, string> = {
  plan_id: '套餐 ID', group_id: '节点权限组 ID', transfer_enable: '总流量配额', expired_at: '有效期',
  device_limit: '设备数上限', speed_limit: '限速', banned: '账号状态', balance: '账户余额',
  commission_balance: '佣金余额', discount: '专属折扣', commission_rate: '返佣比例',
  commission_type: '返佣类型', remarks: '管理员备注',
  name: '名称', enabled: '启用状态', sort: '排序', action: '分配动作', conditions: '匹配条件',
  members: '生效节点', entry_host: '入口地址', resolve_entry_host: '解析入口域名', host: '连接地址',
  port: '订阅连接端口', server_port: '服务监听端口', show: '显示状态', rate: '流量倍率',
  tags: '标签', tls: 'TLS 设置', server_name: 'TLS / SNI 主机名',
  tls_settings: 'TLS 配置', tlsSettings: 'TLS 配置', network: '传输方式', network_settings: '传输配置', networkSettings: '传输配置',
  allow_insecure: '允许不验证证书', flow: '流控模式', alpn: 'ALPN',
};
const modeNames: Record<string, string> = { all: '所有用户可提交', paid_only: '仅付费用户可提交', disabled: '关闭用户提交工单' };
function valueText(key: string, value: unknown): string {
  if (value === null) return key === 'expired_at' ? '永久有效' : '未设置 / 使用默认';
  if (value === undefined) return '—';
  if (['enabled', 'show'].includes(key)) return Number(value) === 1 ? '开启' : '关闭';
  if (key === 'action') return ({ override: '替换入口', original: '使用原节点', hide: '隐藏节点' } as Record<string, string>)[String(value)] || String(value);
  if (key === 'banned') return Number(value) === 1 ? '封禁' : '正常';
  if (key === 'expired_at') return Number(value) <= 0 ? '永久有效' : new Date(Number(value) * 1000).toLocaleString('zh-CN', { hour12: false });
  if (key === 'transfer_enable') return `${Number(value) / 1073741824} GiB（${String(value)} 字节）`;
  if (key === 'balance' || key === 'commission_balance') return `${(Number(value) / 100).toFixed(2)}（${String(value)} 分）`;
  if (key === 'discount' || key === 'commission_rate') return `${String(value)}%`;
  if (key === 'speed_limit') return Number(value) === 0 ? '不限速' : `${String(value)} Mbps`;
  if (key === 'device_limit') return Number(value) === 0 ? '不限' : `${String(value)} 台`;
  return typeof value === 'object' ? JSON.stringify(value) : String(value);
}

export default function AIOpsActionSummary({ action }: { action: AIAction }) {
  const p = action.payload || {};
  if (action.kind === 'entry_probe_run') {
    type Target = { kind: string; id: number; host: string; port: number; timeout_ms: number; probes: { id: number; name: string }[] };
    const targets = (Array.isArray(p.targets) ? p.targets : []) as Target[];
    return <>
      <div className="ai-ops-probe-list">
        {targets.map(t => <div key={t.kind + '-' + t.id} className="ai-ops-probe-target">
          <strong>{t.kind === 'pool' ? '备用池' : '入口'} #{t.id}</strong>
          <span className="ai-ops-wrap">{t.host}</span>
          <span>主端口 {t.port} · 超时 {t.timeout_ms} ms</span>
          <span className="ai-ops-wrap">探针 {t.probes.map(p => '#' + p.id + ' ' + p.name).join('、')}</span>
        </div>)}
      </div>
      <Table<Target> className="ai-ops-probe-table" size="small" rowKey={item => item.kind + '-' + item.id} pagination={false} scroll={{ x: 490, y: 310 }} dataSource={targets} columns={[
        { title: '目标', width: 104, render: (_, t) => (t.kind === 'pool' ? '备用池' : '入口') + ' #' + t.id },
        { title: '地址', render: (_, t) => <span className="ai-ops-wrap">{t.host}</span> },
        { title: '主端口', dataIndex: 'port', width: 75 },
        { title: '超时', width: 80, render: (_, t) => t.timeout_ms + ' ms' },
        { title: '探针', render: (_, t) => <span className="ai-ops-wrap">{t.probes.map(probe => '#' + probe.id + ' ' + probe.name).join('、')}</span> },
      ]} />
      <Typography.Text type="secondary">按批次号查询结果，最多等待 5 分钟。缺报会单独列出。</Typography.Text>
    </>;
  }
  if (action.kind === 'panel_operation') return <Descriptions size="small" column={1}>
    <Descriptions.Item label="后台操作">{action.server_label || String(p.operation || '—')}</Descriptions.Item>
    <Descriptions.Item label="操作名称"><Typography.Text code>{String(p.operation || '—')}</Typography.Text></Descriptions.Item>
  </Descriptions>;
  if (action.kind === 'server_register') return <Descriptions size="small" column={1}>
    <Descriptions.Item label="服务器名称"><span className="ai-ops-wrap">{String(p.name || '—')}</span></Descriptions.Item>
    <Descriptions.Item label="连接身份"><Typography.Text className="ai-ops-wrap" code>{aiServerConnection({ username: String(p.username || ''), host: String(p.host || ''), port: Number(p.port || 22) })}</Typography.Text></Descriptions.Item>
    <Descriptions.Item label="凭据">{[p.has_password && `密码${action.status === 'succeeded' ? '已加密保存' : '已安全暂存'}`, p.has_private_key && `私钥${action.status === 'succeeded' ? '已加密保存' : '已安全暂存'}`].filter(Boolean).join('；') || '未提供'}</Descriptions.Item>
    <Descriptions.Item label="主机指纹"><Typography.Text code>{String(p.host_key_sha256 || '—')}</Typography.Text></Descriptions.Item>
    <Descriptions.Item label="指纹来源">{p.trust_source === 'first_use' ? '首次连接记录的指纹，未经独立验证；后续连接必须匹配。' : '使用提供的固定指纹；后续连接必须匹配。'}</Descriptions.Item>
  </Descriptions>;
  if (action.kind === 'server_group_set') return <Descriptions size="small" column={1}>
    <Descriptions.Item label="服务器">{action.server_label || '已登记服务器'} · #{String(p.server_id || action.target_id)}</Descriptions.Item>
    <Descriptions.Item label="原分组">{String(p.before_group || '未分组')}</Descriptions.Item>
    <Descriptions.Item label="目标分组">{String(p.group || '未分组（移出分组）')}</Descriptions.Item>
    <Descriptions.Item label="范围">仅修改分组标签；不连接服务器，不更改 SSH 凭据或连接配置。</Descriptions.Item>
  </Descriptions>;
  if (action.kind === 'ssh_command') return <Descriptions size="small" column={1}>
    <Descriptions.Item label="最长执行时间">{Number(p.timeout_seconds || 120)} 秒</Descriptions.Item>
    <Descriptions.Item label="执行方式">非交互 SSH；运行中可展开操作详情查看实时输出。</Descriptions.Item>
  </Descriptions>;
  if (action.kind === 'node_update' || action.kind === 'node_change') {
    const before = (p.before || {}) as Record<string, unknown>;
    const after = (p.after || p.effective_changes || p.changes || {}) as Record<string, unknown>;
    return <>
      <Table size="small" rowKey="key" pagination={false} scroll={{ x: 460 }} dataSource={Object.entries(after).filter(([key, value]) => JSON.stringify(before[key]) !== JSON.stringify(value)).map(([key, value]) => ({ key, name: fieldNames[key] || key, before: valueText(key, before[key]), after: valueText(key, value) }))} columns={[
      { title: '字段', dataIndex: 'name', width: 120 },
      { title: '修改前', dataIndex: 'before', render: (value) => <span style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{value}</span> },
      { title: '修改后', dataIndex: 'after', render: (value) => <span style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{value}</span> },
      ]} />
    </>;
  }
  if (action.kind === 'user_update') {
    const before = (p.before || {}) as Record<string, unknown>;
    const changes = (p.effective_changes || p.changes || {}) as Record<string, unknown>;
    return <>
      <Typography.Text strong>用户 #{String(p.user_id)} · {String(before.email || action.server_label || '')}</Typography.Text>
      <Table size="small" rowKey="key" pagination={false} scroll={{ x: 460 }} dataSource={Object.entries(changes).map(([key, value]) => ({ key, name: fieldNames[key] || key, before: valueText(key, before[key]), after: valueText(key, value) }))} columns={[
        { title: '字段', dataIndex: 'name', width: 120 }, { title: '修改前', dataIndex: 'before' }, { title: '修改后', dataIndex: 'after' },
      ]} />
      {p.before_remarks_truncated === true && <Typography.Text type="secondary">原备注较长，此处仅显示摘要；未修改备注时完整原文会保留。</Typography.Text>}
      {p.reset_usage === true && <Alert type="warning" showIcon message="同时将该用户已用上传和下载流量清零" />}
    </>;
  }
  if (action.kind === 'ticket_settings') return <Descriptions size="small" column={1}>
    <Descriptions.Item label="作用范围">全站用户提交工单</Descriptions.Item>
    <Descriptions.Item label="修改前">{modeNames[String(p.before_mode)] || String(p.before_mode)}</Descriptions.Item>
    <Descriptions.Item label="修改后">{modeNames[String(p.mode)] || String(p.mode)}</Descriptions.Item>
  </Descriptions>;
  if (action.kind === 'ticket_update') {
    const before = (p.before || {}) as Record<string, unknown>;
    return <>
      <Descriptions size="small" column={1}>
        <Descriptions.Item label="工单">#{String(p.ticket_id)} · {String(before.subject || '')}</Descriptions.Item>
        <Descriptions.Item label="动作">{{ close: '关闭工单', reopen: '重新开启工单', reply: '回复工单并标记已回复' }[String(p.operation)] || String(p.operation)}</Descriptions.Item>
      </Descriptions>
      {p.operation === 'reply' && <><Typography.Text strong>将发送给用户的完整回复</Typography.Text><pre className="ai-ops-pre ai-ops-command">{String(p.message || '')}</pre></>}
    </>;
  }
  return null;
}
