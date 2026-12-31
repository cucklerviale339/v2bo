import React, { useEffect, useRef, useState } from 'react';
import {
  Alert,
  Button,
  Dropdown,
  Empty,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Segmented,
  Select,
  Space,
  Spin,
  Switch,
  message,
} from 'antd';
import { DeleteOutlined, PlusOutlined, DownOutlined, LeftOutlined, RightOutlined } from '@ant-design/icons';
import { apiGet, apiPost } from '../lib/api';
import AddressReport from './AddressReport';
import { GlobalSearch } from './AddressMembers';
import { confirmChange, type Group } from './AddressShared';
import { addressTarget, chooseGroup } from './AddressModel';
import { Overview } from './AddressOverview';
import { VersionHistory, Review, type Action } from './AddressChange';
import { UserEmailSelect, splitList, splitLines } from './AddressPicker';
export { UserEmailSelect } from './AddressPicker';
import './AddressReport.css';

function normalizeRule(rule: any = {}, index = 0) {
  return {
    ...rule,
    match_user_ids: splitList(rule.match_user_ids),
    match_user_id_ranges: splitList(rule.match_user_id_ranges),
    extra_nodes: splitLines(rule.extra_nodes).join('\n'),
    extra_nodes_position: rule.extra_nodes_position === 'before' ? 'before' : 'replace',
    enabled: rule.enabled === undefined ? true : !!Number(rule.enabled),
    sort: rule.id ? rule.sort : (rule.sort ?? index),
  };
}

function normalizeGroup(row: any = {}) {
  return {
    ...row,
    enabled: row.enabled === undefined ? true : !!Number(row.enabled),
    fixed_host: row.fixed_host || '',
    rules: Array.isArray(row.rules) ? row.rules.map(normalizeRule) : [],
  };
}

function savePayload(values: any) {
  return {
    ...values,
    enabled: values.enabled ? 1 : 0,
    rules: (Array.isArray(values.rules) ? values.rules : []).map((rule: any, index: number) => ({
      ...rule,
      match_user_ids: splitList(rule.match_user_ids),
      match_user_id_ranges: splitList(rule.match_user_id_ranges),
      extra_nodes: splitLines(rule.extra_nodes),
      extra_nodes_position: rule.extra_nodes_position === 'before' ? 'before' : 'replace',
      enabled: rule.enabled ? 1 : 0,
      sort: rule.id ? rule.sort : (rule.sort ?? index),
    })),
  };
}

type EditMode = 'batch' | 'settings' | 'create';
function ruleProblem(rule: any) {
  const ids = splitList(rule.match_user_ids);
  const ranges = splitList(rule.match_user_id_ranges);
  if (!ids.length && !ranges.length) return '请选择用户或填写用户 ID 范围';
  if (ids.some((id) => !/^[1-9]\d*$/.test(id))) return '用户 ID 必须为正整数';
  if (
    ranges.some(
      (s) => !/^([1-9]\d*)\s*-\s*([1-9]\d*)$/.test(s) || Number(s.split('-')[0]) > Number(s.split('-')[1]),
    )
  )
    return '请填写从小到大的 ID 范围，例如 1-100';
  if (!String(rule.host || '').trim() && !splitLines(rule.extra_nodes).length) return '请填写下发地址或额外节点';
}
function RuleList({ form, current, select }: { form: any; current: number; select: (n: number) => void }) {
  const rules = Form.useWatch('rules', { form, preserve: true }) || form.getFieldValue('rules') || [];
  return (
    <Form.List name="rules">
      {(fields, { add, remove }) => {
        const field = fields[current];
        return (
          <>
            <div className="ar-batch-picker">
              <Select
                showSearch
                optionFilterProp="label"
                aria-label="选择要修改的规则"
                placeholder="尚无规则"
                style={{ flex: 1, minWidth: 150 }}
                value={field?.name}
                onChange={select}
                options={fields.map((f) => {
                  const item = rules[f.name] || {};
                  const title = [
                    item.id ? '#' + item.id : '新规则 ' + (f.name + 1),
                    item.name,
                    item.host || '额外节点',
                  ]
                    .filter(Boolean)
                    .join('  ·  ');
                  return { label: title, value: f.name };
                })}
              />
              <Space.Compact>
                <Button
                  aria-label="上一条规则"
                  icon={<LeftOutlined />}
                  disabled={!current}
                  onClick={() => select(current - 1)}
                />
                <Button
                  aria-label="下一条规则"
                  icon={<RightOutlined />}
                  disabled={current >= fields.length - 1}
                  onClick={() => select(current + 1)}
                />
              </Space.Compact>
              <Button
                icon={<PlusOutlined />}
                onClick={() => {
                  select(fields.length);
                  add(
                    normalizeRule({
                      name: '',
                      host: '',
                      enabled: 1,
                      sort: Math.max(-1, ...rules.map((r: any) => r?.sort ?? 0)) + 1,
                    }),
                  );
                }}
              >
                添加规则
              </Button>
            </div>
            {field && (
              <div className="ar-batch-current" key={field.key}>
                <div className="ar-between">
                  <span className="ar-muted">
                    第 {current + 1} / {fields.length} 条 · 切换规则保留本次编辑，核对后统一保存
                  </span>
                  <Popconfirm
                    title="从本次配置中移除这条规则？"
                    okText="移除"
                    cancelText="取消"
                    onConfirm={() => {
                      remove(field.name);
                      select(Math.max(0, current - 1));
                    }}
                  >
                    <Button type="text" danger size="small" icon={<DeleteOutlined />}>
                      移除
                    </Button>
                  </Popconfirm>
                </div>
                <div className="form-grid">
                  <div className="form-col-8">
                    <Form.Item name={[field.name, 'name']} label="规则名称">
                      <Input maxLength={255} />
                    </Form.Item>
                  </div>
                  <div className="form-col-10">
                    <Form.Item name={[field.name, 'host']} label="下发地址">
                      <Input maxLength={255} placeholder="域名或 IP" />
                    </Form.Item>
                  </div>
                  <div className="form-col-3">
                    <Form.Item name={[field.name, 'sort']} label="排序">
                      <InputNumber style={{ width: '100%' }} min={0} max={2147483647} precision={0} />
                    </Form.Item>
                  </div>
                  <div className="form-col-3">
                    <Form.Item name={[field.name, 'enabled']} label="启用" valuePropName="checked">
                      <Switch />
                    </Form.Item>
                  </div>
                  <div className="form-col-12">
                    <Form.Item name={[field.name, 'match_user_ids']} label="明确用户">
                      <UserEmailSelect entryOnly />
                    </Form.Item>
                  </div>
                  <div className="form-col-12">
                    <Form.Item name={[field.name, 'match_user_id_ranges']} label="用户 ID 范围">
                      <Select mode="tags" tokenSeparators={[',', '，']} placeholder="例如 1-100，回车确认" />
                    </Form.Item>
                  </div>
                  <details className="form-col-24" open={!!rules[current]?.extra_nodes}>
                    <summary>额外节点设置</summary>
                    <Form.Item name={[field.name, 'extra_nodes']} label="额外节点" extra="每行一条完整节点链接。">
                      <Input.TextArea rows={3} autoComplete="off" />
                    </Form.Item>
                    <Form.Item name={[field.name, 'extra_nodes_position']} label="下发方式">
                      <Segmented
                        options={[
                          { label: '覆盖原节点', value: 'replace' },
                          { label: '置于原节点之前', value: 'before' },
                        ]}
                      />
                    </Form.Item>
                  </details>
                </div>
              </div>
            )}
          </>
        );
      }}
    </Form.List>
  );
}

export default function NodeAddressPage({path=''}:{path?:string}) {
  const [target, setTarget] = useState(() => addressTarget(path));
  const clearTarget = (id?: number) => {
    setTarget({ address: 0, host: '', allocation: 0, invalid: false });
    // Keep browser refresh on the selected group without replaying an
    // allocation, incident or host from the link that opened this page.
    const next = '#/server/address' + (id ? '?address=' + id : '');
    window.history.replaceState(null, '', next);
  };
  const [rows, setRows] = useState<Group[]>([]);
  const [selected, selectGroup] = useState<number | undefined>(() => target.address || undefined);
  const [loading, setLoading] = useState(true);
  const [error, fail] = useState('');
  const [saving, setSaving] = useState(false);
  const [togglingID, setTogglingID] = useState<number>();
  const [edit, setEdit] = useState<any>(null);
  const [mode, setMode] = useState<EditMode>('settings');
  const [current, selectRule] = useState(0);
  const [form] = Form.useForm();
  const [overview, openOverview] = useState<{ view: string; q?: string }>();
  const [versions, openVersions] = useState<number>();
  const [batch, review] = useState<Action>();
  const [canPreview, allow] = useState(false);
  const [epoch, renew] = useState(0);
  const [preview, togglePreview] = useState(false);
  const sequence = useRef(0);
  const group = chooseGroup(rows, selected);
  const missing = target.invalid || (target.address > 0 && !rows.some((g) => g.id === target.address));

  const load = async (created?: string) => {
    const ticket = ++sequence.current;
    setLoading(true);
    fail('');
    try {
      const res = await apiGet('/server/address/fetch', {}, { cache: 'no-store' });
      if (sequence.current !== ticket) return;
      if (!Array.isArray(res.data)) throw new Error('地址组数据不完整，请重试');
      const list: Group[] = res.data;
      setRows(list);
      const added = created && list.find((g) => g.name === created && !rows.some((r) => r.id === g.id));
      if (added) clearTarget(added.id);
      selectGroup((prev) => (added ? added.id : chooseGroup(list, prev)?.id));
      renew((v) => v + 1);
    } catch (e: any) {
      if (sequence.current === ticket) fail(e.message || '读取失败');
    } finally {
      if (sequence.current === ticket) setLoading(false);
    }
  };
  const changed = () => {
    if (target.host || target.allocation) clearTarget(group?.id);
    review(undefined);
    openVersions(undefined);
    setEdit(null);
    togglePreview(false);
    void load();
  };
  useEffect(() => {
    void load();
    return () => {
      sequence.current++;
    };
  }, []);
  const openEditor = (nextMode: EditMode) => {
    const next = normalizeGroup(nextMode === 'create' ? { name: '', description: '', enabled: true } : group);
    next.rules = next.rules.filter((r: any) => !r.archived_at);
    setMode(nextMode);
    selectRule(0);
    setEdit(next);
  };
  const save = async () => {
    if (saving) return;
    setSaving(true);
    try {
      await form.validateFields();
      // Only one rule is mounted at a time. Include untouched and previously
      // visited rows, along with their original IDs, in the reviewed draft.
      const values = form.getFieldsValue(true);
      const draft = { ...edit, ...values, rules: mode === 'settings' ? edit.rules : (values.rules ?? edit.rules) };
      if (mode !== 'settings') {
        for (const [i, r] of draft.rules.entries()) {
          const problem = ruleProblem(r);
          if (problem) {
            selectRule(i);
            message.warning('第 ' + (i + 1) + ' 条规则，' + problem);
            return;
          }
        }
      }
      if (edit.id) {
        allow(!!edit.enabled);
        review({ group: edit.id, operation: 'batch', revision: edit.revision, config: savePayload(draft) });
        return;
      }
      await apiPost('/server/address/save', savePayload(draft));
      message.success('已创建地址组');
      setEdit(null);
      void load(draft.name);
    } catch (e: any) {
      if (!e?.errorFields) message.error(e.message || '保存失败');
    } finally {
      setSaving(false);
    }
  };
  const drop = async (row: any) => {
    await apiPost('/server/address/drop', { id: row.id, revision: row.revision }, { form: true });
    message.success('已删除');
    clearTarget();
    void load();
  };

  const toggleEnabled = async (row: any, enabled: boolean) => {
    setTogglingID(row.id);
    try {
      if (!(await confirmChange(row, enabled ? '启用' : '停用'))) return;
      await apiPost('/server/address/save', {
        id: row.id,
        enabled: enabled ? 1 : 0,
        toggle_only: 1,
        revision: row.revision,
      });
      message.success('保存成功');
      load();
    } catch (e: any) {
      message.error(e.message || '保存失败');
      load();
    } finally {
      setTogglingID(undefined);
    }
  };

  const remove = async () => {
    if (!group || togglingID) return;
    setTogglingID(group.id);
    try {
      if (await confirmChange(group, '删除')) await drop(group);
    } catch (e: any) {
      message.error(e.message || '删除失败');
      void load();
    } finally {
      setTogglingID(undefined);
    }
  };
  const actions: Record<string, () => void> = {
    history: () => openVersions(group.id),
    settings: () => openEditor('settings'),
    create: () => openEditor('create'),
    versions: () => openVersions(0),
    toggle: () => void toggleEnabled(group, !Number(group.enabled)),
    remove,
    hosts: () => openOverview({ view: 'hosts' }),
    issues: () => openOverview({ view: 'issues' }),
  };
  if (missing && !loading && !error) {
    return (
      <Alert
        type="warning"
        showIcon
        message={target.invalid ? '入口链接中的编号或地址无效' : '地址组 #' + target.address + ' 已删除或不存在'}
        action={<Button onClick={() => clearTarget()}>返回入口列表</Button>}
      />
    );
  }
  return (
    <div className="legacy-page node-address-page">
      <div className="content-heading ar-heading">
        <div className="ar-title">
          <h1>入口管理</h1>
          {group && (
            <>
              <span className="ar-separator" />
              {rows.length > 1 ? (
                <Select
                  className="ar-group-select"
                  aria-label="切换地址组"
                  showSearch
                  optionFilterProp="label"
                  value={group.id}
                  disabled={loading || !!togglingID}
                  onChange={(v) => {
                    clearTarget(v);
                    selectGroup(v);
                    togglePreview(false);
                  }}
                  options={rows.map((g) => ({
                    value: g.id,
                    label: g.name + '  ·  #' + g.id + (!g.enabled ? '（停用）' : g.fixed_host ? '（统一入口）' : ''),
                  }))}
                />
              ) : (
                <strong className="ar-group-name" title={group.name}>
                  {group.name}
                </strong>
              )}
              <span className={'ar-status ' + (group.enabled ? 'is-on' : '')}>
                {group.enabled ? '已启用' : '已停用'}
              </span>
              <span className="ar-binding-count">{group.bindings?.length || 0} 个节点</span>
            </>
          )}
        </div>
        <div className="ar-head-actions">
          {group && !preview && <GlobalSearch key={group.id} groups={rows} current={group} />}
          {group && !preview && (
            <Dropdown
              trigger={['click']}
              placement="bottomRight"
              menu={{
                onClick: ({ key }) => actions[key]?.(),
                items: [
                  { key: 'settings', label: '地址组设置' },
                  { key: 'history', label: '本组版本' },
                  { key: 'create', label: '新建地址组' },
                  { key: 'versions', label: '全部版本' },
                  { type: 'divider' },
                  { key: 'hosts', label: '跨组入口关联' },
                  { key: 'issues', label: '跨组检查' },
                  { type: 'divider' },
                  { key: 'toggle', label: (group.enabled ? '停用' : '启用') + '当前组', danger: !!group.enabled },
                  { key: 'remove', label: '删除当前组', danger: true },
                ],
              }}
            >
              <Button loading={togglingID === group.id} disabled={loading || !!error}>
                组管理 <DownOutlined />
              </Button>
            </Dropdown>
          )}
          {preview && <Button onClick={() => togglePreview(false)}>退出预览</Button>}
        </div>
      </div>
      <Spin spinning={loading}>
        {error ? (
          <Alert type="error" message={error} action={<Button onClick={() => void load()}>重试</Button>} />
        ) : group && !missing ? (
          <AddressReport
            key={[group.id, group.enabled, +preview].join(':')}
            initialAddress={target.address}
            initialGroup={preview ? 0 : target.allocation}
            initialHost={preview ? '' : target.host}
            clearTarget={() => clearTarget(group.id)}
            group={group}
            changed={changed}
            refresh={epoch}
            preview={preview}
            toggle={togglePreview}
            batch={() => openEditor('batch')}
            lookup={(q) => openOverview({ view: 'hosts', q })}
          />
        ) : (
          !loading && (
            <Empty className="ar-no-group" description="还没有地址组">
              <Space>
                <Button onClick={() => openVersions(0)}>全部版本</Button>
                <Button type="primary" icon={<PlusOutlined />} onClick={() => openEditor('create')}>
                  新建地址组
                </Button>
              </Space>
            </Empty>
          )
        )}
      </Spin>
      {overview && (
        <Overview
          groups={rows}
          initial={overview.view}
          initialQuery={overview.q}
          close={() => openOverview(undefined)}
        />
      )}
      {versions !== undefined && (
        <VersionHistory group={versions} changed={changed} close={() => openVersions(undefined)} />
      )}
      {edit && (
        <Modal
          open
          title={
            mode === 'batch'
              ? '批量编辑规则 · ' + edit.name
              : mode === 'create'
                ? '新建地址组'
                : '地址组设置 · #' + edit.id
          }
          onCancel={() => !saving && setEdit(null)}
          closable={!saving}
          keyboard={!saving}
          cancelButtonProps={{ disabled: saving }}
          onOk={save}
          okText={edit.id ? '核对变更' : '创建'}
          cancelText="取消"
          confirmLoading={saving}
          width={mode === 'settings' ? 530 : 860}
          destroyOnHidden
          maskClosable={false}
        >
          <Form
            form={form}
            initialValues={edit}
            clearOnDestroy
            layout="vertical"
            className="legacy-node-address-form"
          >
            {mode !== 'batch' && (
              <>
                <Form.Item
                  name="name"
                  label="地址组名称"
                  rules={[{ required: true, whitespace: true, message: '请输入地址组名称' }]}
                >
                  <Input maxLength={255} />
                </Form.Item>
                <Form.Item name="description" label="说明">
                  <Input placeholder="可选" />
                </Form.Item>
                <Form.Item name="fixed_host" label="统一入口" extra="设置后优先使用该地址，留空按规则下发。">
                  <Input maxLength={253} placeholder="可选" />
                </Form.Item>
              </>
            )}
            {mode === 'settings' && (
              <details>
                <summary>已绑定节点 · {edit.bindings?.length || 0}</summary>
                <div className="ar-wrap">
                  {(edit.bindings || []).map((b: any) => b.server_type + ' #' + b.server_id).join('、') ||
                    '暂无绑定'}
                </div>
              </details>
            )}
            {mode !== 'settings' && <RuleList form={form} current={current} select={selectRule} />}
          </Form>
        </Modal>
      )}
      {batch && (
        <Review action={batch} close={() => review(undefined)} canPreview={canPreview} changed={changed} />
      )}
    </div>
  );
}
