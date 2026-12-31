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
import { hostFacts, ruleFacts, ruleNavigation, nfmt, type View, type HostFact } from './AddressModel';

type Props = {
  initialGroup?: number;
  initialAddress?: number;
  initialHost?: string;
  clearTarget: () => void;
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
  initialAddress = 0,
  initialHost = '',
  clearTarget,
}: Props) {
  const [allocation, setAllocation] = useState({ id: initialGroup, address: initialAddress });
  const openAllocation = (id: number, address = group.id) => {
    setAllocation({ id, address });
    if (initialGroup || initialHost) clearTarget();
  };
  const [focusEvent, setFocusEvent] = useState<number>();
  useEffect(() => {
    const open = (e: Event) => {
      if (preview) return;
      const target = (e as CustomEvent<{ group: number; address?: number }>).detail;
      if (!Number.isSafeInteger(target?.group) || target.group <= 0) return;
      openAllocation(target.group, target.address);
    };
    window.addEventListener('entry-open', open);
    return () => window.removeEventListener('entry-open', open);
  }, [preview, group.id, initialGroup, initialHost]);
  const lists = useLists();
  const [view, setView] = useState<View>(initialHost ? 'issues' : group.enabled || preview ? 'entries' : 'rules');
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
    setAllocation({ id: 0, address: group.id });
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
  const nav = ruleNavigation(group, d, rows);
  const policy = group.fixed_host
    ? '统一入口'
    : d.Scope
      ? (d.Conditional ? '成员归属与节点条件' : '按成员下发')
      : d.Conditional ? '按节点条件下发' : !rows.length ? '节点默认与分组' : '按地址匹配';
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
            setFocusEvent(undefined);
            if (initialHost) clearTarget();
            setView(v as View);
          }}
          items={[
            { key: 'entries', label: label('下发入口', hosts.length), disabled: !calculated },
            ...(nav.primary || active === 'rules'
              ? [{ key: 'rules', label: label(nav.label, nav.count) }]
              : []),
            ...(!preview ? [{ key: 'issues', label: '故障处理' }] : []),
          ]}
        />
        <div className="ar-subtools">
          {calculated && <span className="ar-policy">{policy}</span>}
          {!nav.primary && active !== 'rules' && (
            <Button type="text" size="small" onClick={() => setView('rules')}>
              {nav.label}
            </Button>
          )}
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
                : '统计于 ' + fmt(d.Generated).split(' ').pop()}
            </span>
          </Tooltip>
          {!preview && d.CanPreview && (
            <Button
              type="text"
              size="small"
              onClick={() => {
                dismiss();
                setView('entries');
                if (initialHost || initialGroup) clearTarget();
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
      {active === 'rules' && calculated && (
        <div className="ar-policy-note">
          {group.fixed_host
            ? <>本组统一使用 <b>{group.fixed_host}</b>。下列普通地址规则保留，取消统一入口后才可能生效。</>
            : d.Scope
              ? '成员跟随原分组转组、细分和切换。这里仅管理未绑定成员的指定地址及剩余范围。'
              : '规则命中后仍可能由分组接管。请按最终去向核对，零直发的规则可能仍有分组依赖。'}
        </div>
      )}
      {active === 'issues' || (active === 'rules' && calculated) ? null : !calculated ? (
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
          key={focusEvent === undefined ? 'queue' : 'events-' + focusEvent}
          initialEvent={focusEvent ?? 0}
          startWithEvents={focusEvent !== undefined}
          address={group.id}
          initialHost={initialHost}
          open={openAllocation}
          changed={after}
          inspect={inspect}
          report={d}
        />
      ) : active === 'entries' ? (
        <EntryList
          manage={(id) => openAllocation(id)}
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
      {allocation.id > 0 && !preview && (
        <AllocationDrawer
          key={allocation.address + '/' + allocation.id}
          group={allocation.id}
          address={allocation.address}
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
          manage={preview ? undefined : (id) => openAllocation(id)}
          address={group.id}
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
      {!preview && audit !== undefined && (
        <VersionHistory group={group.id} rule={audit} close={() => logs(undefined)} {...confirmProps} />
      )}
      {!preview && editing !== undefined && (
        <RuleEditor
          group={group}
          rule={editing || undefined}
          close={() => edit(undefined)}
          {...confirmProps}
        />
      )}
      {!preview && action && <Review action={action} close={() => review(undefined)} {...confirmProps} />}
    </div>
  );
}
