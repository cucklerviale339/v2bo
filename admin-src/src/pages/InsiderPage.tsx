import React, { useEffect, useRef, useState } from 'react';
import { Alert, Button, Card, Form, Input, Modal, Popconfirm, Segmented, Select, Space, Switch, Table, Tag, message } from 'antd';
import { PlusOutlined } from '@ant-design/icons';
import { apiGet, apiPost } from '../lib/api';
import { UserEmailSelect } from './NodeAddressPage';
import { useInsiderPlan, type InsiderPlan } from './route-plan/InsiderRules';
import { useRouting } from './route-plan/data';

const split = (value: any) => (Array.isArray(value) ? value : String(value || '').split(/[\n,]+/)).map((item: any) => String(item).trim()).filter(Boolean);
const lines = (value: any) => (Array.isArray(value) ? value : String(value || '').split(/\r?\n/)).map((item: any) => String(item).trim()).filter(Boolean);

type PageProps = { plan?: InsiderPlan };

function Editor({ row, plan, onDone, children }: PageProps & {
  row?: any; onDone: () => void; children: React.ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const [saving, setSaving] = useState(false);
  const [form] = Form.useForm();
  const show = () => {
    form.resetFields();
    form.setFieldsValue({
      ...row,
      match_user_ids: split(row?.match_user_ids),
      match_user_id_ranges: split(row?.match_user_id_ranges),
      extra_nodes: lines(row?.extra_nodes).join('\n'),
      extra_nodes_position: row?.extra_nodes_position === 'before' ? 'before' : 'replace',
      enabled: row?.enabled === undefined ? true : !!Number(row.enabled),
      ...(plan ? { exclude_independent: row?.exclude_independent === true } : {}),
    });
    setOpen(true);
  };
  const done = () => {
    setOpen(false);
    onDone();
  };
  const save = async () => {
    setSaving(true);
    try {
      const value = await form.validateFields();
      const fields = {
        ...value,
        match_user_ids: split(value.match_user_ids),
        match_user_id_ranges: split(value.match_user_id_ranges),
        extra_nodes: lines(value.extra_nodes),
        enabled: value.enabled ? 1 : 0,
      };
      if (plan) {
        plan.save({ ...fields, id: row?.id }, done);
        return;
      }
      await apiPost('/server/insider/save', { ...row, ...fields, members: [], sort: null });
      message.success('保存成功');
      done();
    } catch (error: any) {
      if (!error?.errorFields) message.error(error.message || '保存失败');
    } finally {
      setSaving(false);
    }
  };
  return <><span onClick={show}>{children}</span><Modal title={row?.id ? '编辑内鬼规则' : '新建内鬼规则'}
    open={open} onCancel={() => setOpen(false)} onOk={save} confirmLoading={saving}
    okText={plan ? '预览影响' : undefined} width={860} destroyOnHidden><Form form={form} layout="vertical">
    <div className="form-grid"><div className="form-col-21"><Form.Item name="name" label="规则名称" rules={[{ required: true }]}><Input placeholder="例如：指定用户独立入口" /></Form.Item></div><div className="form-col-3"><Form.Item name="enabled" label="启用" valuePropName="checked"><Switch /></Form.Item></div></div>
    <Form.Item name="match_user_ids" label="指定用户" extra="可按邮箱搜索或直接输入用户 ID；与 ID 范围任一命中即生效。"><UserEmailSelect /></Form.Item>
    <Form.Item name="match_user_id_ranges" label="用户 ID 范围"><Select mode="tags" tokenSeparators={[',']} placeholder="例如 100-200" /></Form.Item>
    <Form.Item name="host" label="节点下发地址" extra={plan ? "优先于全站反馈、范围分组和节点默认地址，默认适用于所有有权节点。" : "默认对全部节点生效，并优先覆盖节点地址组和节点原地址。"}><Input placeholder="域名或 IP；使用额外节点覆盖时可留空" /></Form.Item>
    {plan && <Form.Item name="exclude_independent" label="命中时隐藏独立节点" valuePropName="checked"
      extra="为兼容旧规则保留。打开后，命中的用户看不到独立节点。新规则默认关闭。"><Switch /></Form.Item>}
    <Form.Item name="extra_nodes" label="额外下发节点" extra="一行一个完整节点 URI。"><Input.TextArea rows={5} /></Form.Item>
    <Form.Item name="extra_nodes_position" label="额外节点方式"><Segmented block options={[{ label: '覆盖原节点', value: 'replace' }, { label: '置于原节点之前', value: 'before' }]} /></Form.Item>
  </Form></Modal></>;
}

export default function InsiderPage({ path = '' }: { path?: string }) {
  return useRouting() ? <RoutedInsiderPage key={path} path={path} /> : <LegacyInsiderPage />;
}

function RoutedInsiderPage({ path }: { path: string }) {
  const plan = useInsiderPlan(path);
  return <><LegacyInsiderPage plan={plan} />{plan.dialog}</>;
}

function LegacyInsiderPage({ plan }: PageProps) {
  const [rows, setRows] = useState<any[]>([]);
  const [loading, setLoading] = useState(!!plan);
  const [error, setError] = useState('');
  const [rule, setRule] = useState(plan?.rule || 0);
  const request = useRef<AbortController>();
  const load = async () => {
    request.current?.abort();
    const controller = new AbortController();
    request.current = controller;
    setLoading(true);
    setError('');
    try {
      const result = await apiGet('/server/insider/fetch', {}, { cache: 'no-store', signal: controller.signal });
      if (controller.signal.aborted) return;
      if (!Array.isArray(result?.data)) throw new Error('内鬼规则列表加载失败');
      setRows(result.data);
    } catch (err: any) {
      if (controller.signal.aborted) return;
      if (plan) {
        setRows([]);
        setError(err.message || '加载失败');
      } else {
        message.error(err.message || '加载失败');
      }
    } finally {
      if (!controller.signal.aborted) setLoading(false);
    }
  };
  useEffect(() => {
    void load();
    return () => request.current?.abort();
  }, []);
  const reloadAll = () => {
    setRule(0);
    void load();
  };
  const drop = async (row: any) => {
    if (plan) {
      plan.drop(row, reloadAll);
      return;
    }
    await apiPost('/server/insider/drop', { id: row.id }, { form: true });
    message.success('已删除');
    reloadAll();
  };
  const visible = rule ? rows.filter(row => Number(row.id) === rule) : rows;
  const columns: any[] = [
    { title: '规则名称', dataIndex: 'name', width: 190 },
    { title: '匹配用户', width: 260, render: (_: any, r: any) => <Space wrap>{split(r.match_user_ids).map((v: string) => <Tag key={`u${v}`}>ID {v}</Tag>)}{split(r.match_user_id_ranges).map((v: string) => <Tag color="blue" key={`r${v}`}>{v}</Tag>)}</Space> },
    { title: '生效范围', width: 100, render: (_: any, r: any) => plan && r?.exclude_independent ? '隐藏独立节点' : '全部节点' }, { title: '节点地址', dataIndex: 'host', ellipsis: true, render: (v: any) => v || '-' },
    { title: '额外节点', dataIndex: 'extra_nodes', width: 150, render: (v: any[], r: any) => v?.length ? `${v.length} 个（${r.extra_nodes_position === 'before' ? '前置' : '覆盖'}）` : '-' },
    { title: '状态', dataIndex: 'enabled', width: 80, render: (v: any) => Number(v) ? <Tag color="green">启用</Tag> : <Tag>停用</Tag> },
    { title: '操作', width: 130, align: 'right', render: (_: any, r: any) => <Space>
      <Editor row={r} plan={plan} onDone={load}><a>编辑</a></Editor>
      <Popconfirm title="确认删除？" onConfirm={() => drop(r)}><a>删除</a></Popconfirm>
    </Space> },
  ];
  return <div className="legacy-page">
    <div className="content-heading">内鬼管理</div>
    <Card className="block-card" styles={{ body: { padding: 0 } }}>
      <div className="forest-table-action">
        <Space>
          <Editor plan={plan} onDone={reloadAll}><Button type="primary" icon={<PlusOutlined />}>新建规则</Button></Editor>
          <span className="text-muted">{plan ? '内鬼规则全站优先。旧规则若设置隐藏独立节点，会在生效范围列标明。' : '规则对全部节点生效，并优先于节点地址组和节点原地址。'}</span>
        </Space>
      </div>
      {!!rule && !error && <Alert type="info" message={(!loading && !visible.length ? '未找到规则 #' : '当前查看规则 #') + rule}
        action={<Button size="small" href="#/server/insider">查看全部规则</Button>} />}
      {error ? <Alert type="error" showIcon message={error} action={<Button onClick={load}>重试</Button>} /> :
        <Table loading={loading} rowKey="id" columns={columns} dataSource={visible} pagination={false} scroll={{ x: 1050 }} />}
    </Card>
  </div>;
}
