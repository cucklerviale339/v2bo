import React, { useState, useEffect } from 'react';
import {
  Alert,
  Button,
  Drawer,
  Form,
  Input,
  InputNumber,
  Modal,
  Segmented,
  Select,
  Space,
  Spin,
  Switch,
  Table,
  Tag,
  Typography,
  message,
} from 'antd';
import { apiPost } from '../lib/api';
import { fmt, link, useReport, type Rule, type Group, type Conflict } from './AddressShared';
import { UserEmailSelect, splitLines, splitList } from './AddressPicker';

type Difference = { Rule: number; Field: string; Before: string; After: string };
type Ref = {
  Rule: number;
  Group: number;
  Root: number;
  Origin: string;
  Users: number;
  Lost: number;
  Ordinary: boolean;
};
type Totals = {
  Valid: number;
  Direct: number;
  Covered: number;
  Unmatched: number;
  Hidden: number;
  Abnormal: number;
  Unknown: number;
};
type Impact = {
  Before: Totals;
  After: Totals;
  Affected: number;
  Ownership: number;
  SourceOnly: number;
  Changed: number;
  Page: number;
  Rows: { ID: number; FromRule: number; ToRule: number; Before: string; After: string; Reason: string }[];
};
type Plan = {
  CanPreview: boolean;
  Changes: Difference[];
  Historical?: Difference[];
  Revision: string;
  References?: Ref[];
  Blocked?: string[];
  Warnings?: string[];
  Operation: string;
  Conflicts: Conflict[];
  Impact?: Impact;
};
export type Action = {
  group: number;
  operation: string;
  revision?: string;
  rule?: number;
  version?: number;
  value?: Partial<Rule>;
  config?: Group;
};
type Props = { close: () => void; changed: () => void; canPreview?: boolean };
type Version = {
  ID: number;
  Group: number;
  Rule: number;
  Name: string;
  Action: string;
  Count: number;
  Actor: number;
  At: number;
  Deleted: boolean;
};
const endpoint = '/server/address/manage';
function ruleID(id: number) {
  return id < 0 ? '新规则' : id ? '#' + id : '—';
}
function Diff({ rows, title }: { rows: Difference[]; title: string }) {
  return (
    <section>
      <h4>
        {title} · {rows.length} 项
      </h4>
      <Table
        size="small"
        rowKey={(r) => JSON.stringify([r.Rule, r.Field])}
        dataSource={rows}
        pagination={{ pageSize: 6, hideOnSinglePage: true }}
        scroll={{ x: 620 }}
        columns={[
          { title: '范围', width: 98, render: (_, r) => (r.Rule ? ruleID(r.Rule) : '组设置') },
          { title: '项目', width: 115, dataIndex: 'Field' },
          { title: '变更前', render: (_, r) => <div className="ar-wrap">{r.Before || '空'}</div> },
          { title: '变更后', render: (_, r) => <div className="ar-wrap">{r.After || '空'}</div> },
        ]}
      />
    </section>
  );
}
export function Overlaps({ rows }: { rows: Conflict[] }) {
  if (!rows.length) return null;
  return (
    <section>
      <h4>优先级重叠 · {rows.length} 段</h4>
      <div className="ar-muted">精确 ID 优先，同类按排序及编号取首条。没有账号的范围也会显示。</div>
      <Table
        size="small"
        rowKey={(r) => r.Rule + '-' + r.Range + '-' + r.Winner}
        dataSource={rows}
        scroll={{ x: 520 }}
        pagination={{ pageSize: 5, hideOnSinglePage: true }}
        columns={[
          { title: '被覆盖', render: (_, r) => ruleID(r.Rule) },
          { title: '优先命中', render: (_, r) => ruleID(r.Winner) },
          { title: '冲突用户 ID', dataIndex: 'Range' },
          { title: '账号数', dataIndex: 'Accounts' },
          { title: '有效人数', dataIndex: 'Valid' },
        ]}
      />
    </section>
  );
}
const metrics: [keyof Totals, string][] = [
  ['Valid', '有效订阅'],
  ['Direct', '直发'],
  ['Covered', '分组覆盖'],
  ['Unmatched', '未命中'],
  ['Hidden', '无可见节点'],
  ['Abnormal', '异常影响'],
  ['Unknown', '监控不全'],
];
function ImpactPanel({ impact, page }: { impact: Impact; page: (p: number) => void }) {
  return (
    <section>
      <Alert
        type="info"
        showIcon
        message={
          '只读预览 · 共涉及 ' +
          impact.Changed +
          ' 人，其中入口或节点配置变化 ' +
          impact.Affected +
          ' 人，地址不变但分配来源变化 ' +
          impact.SourceOnly +
          ' 人，规则归属变化 ' +
          impact.Ownership +
          ' 人'
        }
        description="规则归属变化可能与前两项重叠。相同地址在不同节点间互换也算变化。"
      />
      <div className="ar-impact">
        {metrics.map(([k, label]) => (
          <div key={k}>
            <span>{label}</span>
            <b>
              {impact.Before[k]} → {impact.After[k]}
            </b>
          </div>
        ))}
      </div>
      {impact.Changed > 0 && (
        <Table
          rowKey="ID"
          size="small"
          dataSource={impact.Rows || []}
          pagination={{
            current: impact.Page,
            pageSize: 20,
            onChange: page,
            total: impact.Changed,
            showSizeChanger: false,
          }}
          scroll={{ x: 640, y: 320 }}
          columns={[
            {
              title: '用户 / 变化',
              width: 155,
              render: (_, r) => (
                <>
                  #{r.ID}
                  <div>{r.Reason}</div>
                </>
              ),
            },
            {
              title: '变更前',
              render: (_, r) => (
                <div className="ar-wrap">
                  {ruleID(r.FromRule)} · {r.Before || '无入口'}
                </div>
              ),
            },
            {
              title: '变更后',
              render: (_, r) => (
                <div className="ar-wrap">
                  {ruleID(r.ToRule)} · {r.After || '无入口'}
                </div>
              ),
            },
          ]}
        />
      )}
    </section>
  );
}
export function Review({ action, close, changed, canPreview }: { action: Action } & Props) {
  const [data, set] = useState<Plan>();
  const [error, fail] = useState('');
  const [busy, wait] = useState(true);
  const version = React.useRef(action.revision);
  const [page, setPage] = useState(0);
  const [submitting, start] = useState(false);
  const key = JSON.stringify(action);
  useEffect(() => {
    let alive = true;
    wait(true);
    fail('');
    apiPost(endpoint, { ...JSON.parse(key), revision: version.current, mode: page ? 'preview' : 'inspect', page })
      .then((r) => {
        if (alive) {
          version.current = r.data.Revision;
          set(r.data);
        }
      })
      .catch((e) => {
        if (alive) fail(e.message || '核对失败');
      })
      .finally(() => {
        if (alive) wait(false);
      });
    return () => {
      alive = false;
    };
  }, [page, key]);
  const restore = action.operation.startsWith('restore');
  const apply = async () => {
    if (!data?.Changes?.length || busy || submitting || error || data.Blocked?.length) return;
    start(true);
    fail('');
    try {
      if (action.operation === 'batch')
        await apiPost('/server/address/save', { ...action.config, revision: data.Revision });
      else await apiPost(endpoint, { ...action, mode: 'apply', revision: data.Revision });
      message.success(restore ? '已恢复，原配置已备份' : '已保存变更');
      changed();
    } catch (e: any) {
      fail(e.message || '保存失败');
    } finally {
      start(false);
    }
  };
  const conflicts = (data?.Conflicts || []).filter(
    (c) =>
      action.operation === 'batch' ||
      (restore && !action.rule) ||
      c.Rule === (action.rule || -1) ||
      c.Winner === (action.rule || -1),
  );
  return (
    <Modal
      width={910}
      open
      centered
      title={'变更核对 · ' + (data?.Operation || '读取中')}
      onCancel={close}
      maskClosable={false}
      closable={!submitting}
      keyboard={!submitting}
      footer={
        <Space wrap>
          <Button onClick={close} disabled={submitting}>
            取消
          </Button>
          {canPreview !== false && data?.CanPreview && (
            <Button
              onClick={() => setPage(page ? 0 : 1)}
              disabled={busy || submitting || (!page && (!data || !!error))}
            >
              {page ? '返回差异' : '预览下发影响'}
            </Button>
          )}
          <Button
            type="primary"
            danger={restore || ['delete', 'disable', 'archive'].includes(action.operation)}
            onClick={apply}
            disabled={!data?.Changes?.length || busy || !!data.Blocked?.length || !!error}
            loading={submitting}
          >
            {restore ? '确认恢复' : '确认保存'}
          </Button>
        </Space>
      }
    >
      <div className="ar-review">
        {error && <Alert type="error" showIcon message={error} />}
        {busy && <Spin />}
        {data && (
          <>
            {!!data.Blocked?.length && (
              <Alert type="error" showIcon message="存在依赖，无法保存" description={data.Blocked.join('。')} />
            )}
            {data.Warnings?.map((w) => <Alert key={w} type="warning" showIcon message={w} />)}
            {data.Impact && <ImpactPanel impact={data.Impact} page={setPage} />}
            {data.Changes?.length ? (
              <Diff rows={data.Changes} title={restore ? '当前配置 → 选中备份' : '本次变更'} />
            ) : (
              <Alert type="info" message="当前配置与目标相同，无需保存。" />
            )}
            {!!data.References?.length && (
              <section>
                <h4>关联分组 · {data.References.length} 项</h4>
                <div className="ar-muted">
                  恢复关系按分组保存的全部成员核查，包含过期或停用的账号。下发预览只统计有效订阅，两项人数可能不同。
                </div>
                <Table
                  size="small"
                  rowKey={(r) => JSON.stringify([r.Group, r.Rule, r.Root, r.Origin])}
                  dataSource={data.References}
                  pagination={{ pageSize: 5, hideOnSinglePage: true }}
                  columns={[
                    { title: '原入口', render: (_, r) => (r.Ordinary ? '普通节点绑定' : r.Origin) },
                    {
                      title: '原组 → 当前组',
                      render: (_, r) => (
                        <>
                          {r.Root > 0 && r.Root !== r.Group && <>#{r.Root} → </>}
                          {link(r.Group)}
                        </>
                      ),
                    },
                    { title: '规则', render: (_, r) => ruleID(r.Rule) },
                    { title: '成员', dataIndex: 'Users' },
                    {
                      title: '将失去恢复关系',
                      render: (_, r) => (r.Lost ? <Tag color="red">{r.Lost}</Tag> : '—'),
                    },
                  ]}
                />
              </section>
            )}
            <Overlaps rows={conflicts} />
            {!!data.Historical?.length && (
              <details>
                <summary>查看该版本当时的变更</summary>
                <Diff rows={data.Historical} title="历史操作前后" />
              </details>
            )}
            <Typography.Text type="secondary">
              {data.Blocked?.length
                ? '当前操作已被拦截，预览不会修改配置。'
                : '确认后立即生效。系统会保留变更前的配置，版本冲突时需刷新后重新核对。'}
            </Typography.Text>
          </>
        )}
      </div>
    </Modal>
  );
}
export function VersionHistory({
  group = 0,
  rule = 0,
  canPreview,
  changed,
  close,
}: { group?: number; rule?: number } & Props) {
  const [page, go] = useState(1),
    [action, review] = useState<Action>();
  const { data, busy, error } = useReport<{ Rows: Version[]; Total: number }>({
    mode: 'versions',
    id: group,
    rule,
    page,
  });
  return (
    <Drawer
      open
      width={900}
      onClose={close}
      title={
        rule
          ? '规则 #' + rule + ' · 相关版本'
          : group
            ? '地址组 #' + group + ' · 版本记录'
            : '全部地址组 · 版本记录'
      }
    >
      <Alert
        type="info"
        showIcon
        message="每次保存记录变更前的配置。创建操作记录初始值。先查看差异，确认后才恢复。节点绑定不会被覆盖。"
      />
      {error && <Alert type="error" message={error} />}
      <Table
        rowKey="ID"
        size="small"
        loading={busy}
        dataSource={data?.Rows || []}
        scroll={{ x: 720 }}
        pagination={{ pageSize: 20, showSizeChanger: false, total: data?.Total, current: page, onChange: go }}
        columns={[
          {
            title: '版本 / 时间',
            render: (_, v) => (
              <>
                #{v.ID}
                <div className="ar-muted">{fmt(v.At)}</div>
              </>
            ),
          },
          {
            title: '地址组',
            render: (_, v) => (
              <>
                {v.Name} · #{v.Group}
                {v.Deleted && <Tag>已删除</Tag>}
              </>
            ),
          },
          {
            title: '操作 / 管理员',
            render: (_, v) => (
              <>
                {v.Action} {v.Rule > 0 && <>#{v.Rule}</>}
                <div className="ar-muted">{v.Actor ? '管理员 #' + v.Actor : '系统'}</div>
              </>
            ),
          },
          { title: '规则数', dataIndex: 'Count' },
          {
            title: '操作',
            render: (_, v) => (
              <Button
                size="small"
                type="link"
                onClick={() =>
                  review({ group: v.Group, operation: rule ? 'restoreRule' : 'restore', version: v.ID, rule })
                }
              >
                比较与恢复
              </Button>
            ),
          },
        ]}
      />
      {action && (
        <Review action={action} changed={changed} close={() => review(undefined)} canPreview={canPreview} />
      )}
    </Drawer>
  );
}
export function RuleEditor({ group, rule, close, changed, canPreview }: { group: Group; rule?: Rule } & Props) {
  const [form] = Form.useForm(),
    [action, review] = useState<Action>();
  const suggest = async () => {
    const v = await form.validateFields();
    const value = {
      ...v,
      enabled: v.enabled ? 1 : 0,
      host: (v.host || '').trim(),
      name: (v.name || '').trim(),
      match_user_ids: splitList(v.match_user_ids),
      match_user_id_ranges: splitList(v.match_user_id_ranges),
      extra_nodes: splitLines(v.extra_nodes),
    };
    if (!value.match_user_ids.length && !value.match_user_id_ranges.length) {
      message.warning('请选择用户或填写 ID 范围');
      return;
    }
    if (!value.host && !value.extra_nodes.length) {
      message.warning('请填写下发地址或额外节点');
      return;
    }
    review({ group: group.id, revision: group.revision, operation: 'save', rule: rule?.id || 0, value });
  };
  const defaults = {
    ...rule,
    enabled: rule ? !!rule.enabled : true,
    sort: rule ? rule.sort : Math.max(-1, ...(group.rules || []).map((x) => x.sort ?? 0)) + 1,
    extra_nodes: rule?.extra_nodes?.join('\n') || '',
    extra_nodes_position: rule?.extra_nodes_position || 'replace',
  };
  return (
    <Drawer
      open
      width={570}
      maskClosable={false}
      title={group.name + ' · ' + (rule ? '编辑规则 #' + rule.id : '新增规则')}
      onClose={close}
      extra={
        <Button
          type="primary"
          disabled={!!action}
          onClick={() =>
            suggest().catch((e) => {
              if (!e?.errorFields) message.error(e.message);
            })
          }
        >
          核对变更
        </Button>
      }
    >
      <Form form={form} layout="vertical" initialValues={defaults}>
        <Form.Item label="规则名称" name="name">
          <Input maxLength={255} placeholder="可选" />
        </Form.Item>
        <Form.Item label="下发入口" name="host">
          <Input maxLength={255} placeholder="域名或 IP" />
        </Form.Item>
        <Space size={32}>
          <Form.Item label="排序" name="sort">
            <InputNumber min={0} max={2147483647} precision={0} />
          </Form.Item>
          <Form.Item label="启用" name="enabled" valuePropName="checked">
            <Switch />
          </Form.Item>
        </Space>
        <Form.Item label="明确用户" name="match_user_ids" extra="按邮箱检索，也可以直接输入用户 ID。">
          <UserEmailSelect entryOnly />
        </Form.Item>
        <Form.Item
          label="用户 ID 范围"
          name="match_user_id_ranges"
          extra="精确 ID 优先。同类条件按排序及编号取首条。"
        >
          <Select mode="tags" tokenSeparators={[',', '，']} placeholder="输入 100-200 后回车" />
        </Form.Item>
        <details open={!!rule?.extra_nodes?.length}>
          <summary>额外节点设置</summary>
          <Form.Item name="extra_nodes" label="额外节点" extra="每行一条完整节点链接。">
            <Input.TextArea rows={4} autoComplete="off" />
          </Form.Item>
          <Form.Item name="extra_nodes_position" label="下发方式">
            <Segmented
              options={[
                { value: 'replace', label: '覆盖原节点' },
                { value: 'before', label: '置于原节点之前' },
              ]}
            />
          </Form.Item>
        </details>
      </Form>
      {action && (
        <Review action={action} close={() => review(undefined)} changed={changed} canPreview={canPreview} />
      )}
    </Drawer>
  );
}
