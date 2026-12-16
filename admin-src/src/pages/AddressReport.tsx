import React, { useEffect, useState } from 'react';
import { AllocationDrawer, IncidentPanel } from './EntryOperations';
import { Alert, Button, Drawer, Spin, Table, Tabs, Tooltip } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { fmt, useReport, type Group, type Rule, type Report } from './AddressShared';
import { Members, type Scope } from './AddressMembers';
import { Review, RuleEditor, VersionHistory, type Action } from './AddressChange';
import { ProbeDrawer } from './AddressOverview';
import { EntryList, RuleList, useLists } from './AddressLists';
import { EntryDetail, RuleDetail, Summary } from './AddressDetails';
import { hostFacts, ruleFacts, nfmt, type View, type HostFact } from './AddressModel';

type Props = {
  initialGroup?: number;
  initialHost?: string;
  group: Group;
  changed: () => void;
  refresh: number;
  preview: boolean;
  toggle: (v: boolean) => void;
  batch: () => void;
  lookup: (q: string) => void;
};

function Compare({
  d,
  inspect,
  show,
}: {
  d: Report;
  inspect: (s: Scope) => void;
  show: (host: string) => void;
}) {
  const destinations = (s: string) =>
    !s
      ? '无入口'
      : s.split(', ').map((h, i) => (
          <div key={i}>
            {h.includes(' → ') ? (
              h
            ) : (
              <button className="ar-link" onClick={() => show(h)}>
                {h}
              </button>
            )}
          </div>
        ));
  return (
    <div className="ar-preview">
      <div className="ar-between">
        <strong>
          只读预览 · {d.Enabled ? '停用' : '启用'}后有 {nfmt(d.Affected)} 人的入口变化
        </strong>
        <Button disabled={!d.Affected} onClick={() => inspect({ filter: '变化' })}>
          查看变化用户
        </Button>
      </div>
      <Table
        size="small"
        rowKey={(r) => JSON.stringify(r)}
        dataSource={d.Changes || []}
        pagination={{ pageSize: 5, hideOnSinglePage: true, showSizeChanger: false }}
        columns={[
          { title: '切换前', render: (_, r) => destinations(r.Before) },
          { title: '切换后', render: (_, r) => destinations(r.After) },
          { title: '人数', width: 86, dataIndex: 'Count' },
        ]}
      />
      <span className="ar-muted">以下入口和规则按地址组启用时计算，当前配置未改变。</span>
    </div>
  );
}

export default function AddressReport({
  group,
  changed,
  refresh,
  preview,
  toggle,
  batch,
  lookup,
  initialGroup = 0,
  initialHost = '',
}: Props) {
  const [allocation, openAllocation] = useState(initialGroup);
  const [focusEvent, setFocusEvent] = useState(0);
  useEffect(() => {
    const open = (e: Event) => {
      if (!preview) openAllocation(Number((e as CustomEvent<number>).detail));
    };
    window.addEventListener('entry-open', open);
    return () => window.removeEventListener('entry-open', open);
  }, [preview]);
  const lists = useLists();
  const [view, setView] = useState<View>(initialHost ? 'issues' : group.enabled ? 'entries' : 'rules');
  const [retry, reload] = useState(0);
  const [scope, inspect] = useState<Scope>(),
    [probe, show] = useState('');
  const [audit, logs] = useState<number>(),
    [editing, edit] = useState<Rule | null>(),
    [action, review] = useState<Action>();
  const [detail, info] = useState<Rule>(),
    [entry, select] = useState<HostFact>(),
    [summary, stats] = useState(false);
  const {
    data: d,
    busy,
    error,
  } = useReport<Report>({ id: group.id, preview: +preview, revision: group.revision }, refresh + retry);
  const dismiss = () => {
    inspect(undefined);
    info(undefined);
    edit(undefined);
    review(undefined);
    select(undefined);
    stats(false);
    show('');
    logs(undefined);
  };
  const after = () => {
    dismiss();
    changed();
  };
  const handle = (r: Rule, op: string) => {
    if (op === 'history') {
      logs(r.id);
      return;
    }
    review({ group: group.id, rule: r.id, revision: group.revision, operation: op });
  };
  if (busy || (d && d.Preview !== preview))
    return (
      <div className="ar-loading">
        <Spin />
        正在核对入口和有效订阅…
      </div>
    );
  if (!d || error)
    return (
      <Alert
        type="error"
        message={error || '未取得统计'}
        action={<Button onClick={() => reload((v) => v + 1)}>重试</Button>}
      />
    );
  if (group.revision && d.Revision !== group.revision)
    return (
      <Alert
        type="warning"
        showIcon
        message="配置已变化，请重新载入地址组。"
        action={<Button onClick={after}>重新加载配置</Button>}
      />
    );
  const hosts = hostFacts(d);
  const rows = ruleFacts(group, d);
  const calculated = !!(d.Enabled || preview);
  const confirmProps = { changed: after, canPreview: d.CanPreview && d.Enabled };
  const active = !preview && view === 'issues' ? view : calculated && view !== 'issues' ? view : 'rules';
  const label = (title: string, total: number) => (
    <span>
      {title}
      <span className="ar-tab-count">{total}</span>
    </span>
  );
  return (
    <div className="ar-report">
      {preview && <Compare d={d} inspect={inspect} show={show} />}
      <div className="ar-nav">
        <Tabs
          activeKey={active}
          onChange={(v) => {
            setFocusEvent(0);
            setView(v as View);
          }}
          items={[
            { key: 'entries', label: label('下发入口', hosts.length), disabled: !calculated },
            {
              key: 'rules',
              label:
                d.Scope && calculated
                  ? label('直发规则', d.Scope.DirectRules)
                  : label('基础规则', rows.filter((x) => !x.r.archived_at).length),
            },
            ...(!preview ? [{ key: 'issues', label: '故障处理' }] : []),
          ]}
        />
        <div className="ar-subtools">
          <Tooltip
            title={
              d.Snapshot
                ? '订阅有效期和监控状态以 ' + fmt(d.Snapshot) + ' 的数据为准'
                : '上次统计 ' + fmt(d.Generated)
            }
          >
            <span className="ar-asof">
              {d.Snapshot
                ? '数据截至 ' + fmt(d.Snapshot).slice(5, 16)
                : '预计下发 · ' + fmt(d.Generated).split(' ').pop()}
            </span>
          </Tooltip>
          {!preview && d.CanPreview && (
            <Button
              type="text"
              size="small"
              onClick={() => {
                dismiss();
                setView('entries');
                toggle(true);
              }}
            >
              {d.Enabled ? '预览停用影响' : '预览启用影响'}
            </Button>
          )}
          <Tooltip title="刷新配置和统计">
            <Button
              type="text"
              aria-label="刷新配置和统计"
              size="small"
              icon={<ReloadOutlined />}
              onClick={() => (preview ? reload((v) => v + 1) : after())}
            />
          </Tooltip>
        </div>
      </div>
      {active === 'issues' || (active === 'rules' && calculated && d.Scope) ? null : !calculated ? (
        <div className="ar-notice">地址组已停用，规则保留，当前不计算下发人数。</div>
      ) : (
        <div
          className={'ar-problems' + (!d.Risk && !d.Partial && !d.Hidden && d.Unknown ? ' ar-missing' : '')}
        >
          {d.Risk > 0 && (
            <button onClick={() => inspect({ filter: '异常' })}>全部探针失败的入口关联 {d.Risk} 人</button>
          )}
          {d.Partial > 0 && (
            <button onClick={() => inspect({ filter: '局部异常' })}>部分探针失败，关联 {d.Partial} 人</button>
          )}
          {d.Unknown > 0 && (
            <button onClick={() => inspect({ filter: '监控不全' })}>
              健康未知 {nfmt(d.Unknown)} 人 · 查看证据缺口
            </button>
          )}
          {d.Hidden > 0 && (
            <button onClick={() => inspect({ filter: '无可见节点' })}>{d.Hidden} 人没有可见节点</button>
          )}
        </div>
      )}
      {active === 'issues' ? (
        <IncidentPanel
          key={focusEvent}
          initialEvent={focusEvent}
          address={group.id}
          initialHost={initialHost}
          open={openAllocation}
          changed={after}
          inspect={inspect}
          report={d}
        />
      ) : active === 'entries' ? (
        <EntryList
          manage={openAllocation}
          list={lists.entries}
          rule={(id) => {
            const x = rows.find((x) => x.r.id === id);
            if (x) info(x.r);
          }}
          d={d}
          rows={hosts}
          inspect={inspect}
          select={select}
          show={show}
          lookup={lookup}
          stats={() => stats(true)}
          preview={preview}
        />
      ) : (
        <RuleList
          report={d}
          state={lists.rules}
          rows={rows}
          inspect={inspect}
          detail={info}
          edit={edit}
          handle={handle}
          preview={preview}
          batch={batch}
        />
      )}
      {allocation > 0 && !preview && (
        <AllocationDrawer
          key={allocation}
          group={allocation}
          address={group.id}
          changed={() => {
            openAllocation(0);
            after();
          }}
          close={() => openAllocation(0)}
          incidents={(id) => {
            openAllocation(0);
            dismiss();
            setFocusEvent(id);
            setView('issues');
          }}
        />
      )}
      {summary && <Summary group={group} d={d} close={() => stats(false)} inspect={inspect} />}
      {entry && (
        <EntryDetail
          manage={preview ? undefined : openAllocation}
          d={d}
          row={entry}
          rows={rows}
          close={() => select(undefined)}
          inspect={inspect}
          show={show}
          detail={info}
          lookup={(q) => {
            select(undefined);
            lookup(q);
          }}
        />
      )}
      {detail && (
        <RuleDetail
          group={group}
          r={detail}
          d={d}
          close={() => info(undefined)}
          inspect={inspect}
          show={show}
          edit={edit}
          handle={handle}
        />
      )}
      {scope && (
        <Drawer
          open
          width="min(1120px,100vw)"
          title={(preview ? '只读预览 · ' : '') + group.name + ' · 用户明细'}
          onClose={() => inspect(undefined)}
        >
          <Members key={JSON.stringify(scope)} group={group} scope={scope} report={d} preview={preview} />
        </Drawer>
      )}
      {probe && <ProbeDrawer host={probe} report={d} id={group.id} close={() => show('')} />}
      {audit !== undefined && (
        <VersionHistory group={group.id} rule={audit} close={() => logs(undefined)} {...confirmProps} />
      )}
      {editing !== undefined && (
        <RuleEditor
          group={group}
          rule={editing || undefined}
          close={() => edit(undefined)}
          {...confirmProps}
        />
      )}
      {action && <Review action={action} close={() => review(undefined)} {...confirmProps} />}
    </div>
  );
}
